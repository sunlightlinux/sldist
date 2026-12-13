package build

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/sunlightlinux/sldist/pkg/image"
)

// The media types of an OCI image (image-spec 1.1).
const (
	mediaIndex    = "application/vnd.oci.image.index.v1+json"
	mediaManifest = "application/vnd.oci.image.manifest.v1+json"
	mediaConfig   = "application/vnd.oci.image.config.v1+json"
	mediaLayer    = "application/vnd.oci.image.layer.v1.tar+gzip"
)

// defaultPath is a container's PATH when the image does not set one.
const defaultPath = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// descriptor points at a blob.
type descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// layer is the root packed as one gzip'd tar.
type layer struct {
	path   string // the compressed blob, on disk
	digest string // sha256:<hex> of the blob
	diffID string // sha256:<hex> of the tar before compression
	size   int64
}

// writeLayer packs root into a gzip'd tar at path. Entries are in lexical
// order and named relative to root ("etc/passwd"); owners are numeric (the
// image's, not the build host's names); hard links stay links; extended
// attributes (file capabilities: ping's cap_net_raw) are kept as
// SCHILY.xattr PAX records, as podman and docker read them. A socket left
// in the root is skipped: a container cannot use it.
func writeLayer(root, path string, log func(string, ...any)) (*layer, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	blob := sha256.New()
	counted := &counter{}
	gz, err := gzip.NewWriterLevel(io.MultiWriter(f, blob, counted), gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	diff := sha256.New()
	tw := tar.NewWriter(io.MultiWriter(gz, diff))

	links := map[[2]uint64]string{} // (dev, inode) -> first name
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSocket != 0 {
			log("layer: skipping the socket /%s", rel)
			return nil
		}
		target := ""
		if info.Mode()&fs.ModeSymlink != 0 {
			if target, err = os.Readlink(p); err != nil {
				return err
			}
		}
		hdr, err := tar.FileInfoHeader(info, target)
		if err != nil {
			return fmt.Errorf("layer: /%s: %w", rel, err)
		}
		hdr.Name = filepath.ToSlash(rel)
		if info.IsDir() {
			hdr.Name += "/"
		}
		hdr.Uname, hdr.Gname = "", ""
		hdr.AccessTime, hdr.ChangeTime = time.Time{}, time.Time{}
		hdr.Format = tar.FormatPAX
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("layer: /%s: no stat", rel)
		}
		hdr.Uid, hdr.Gid = int(st.Uid), int(st.Gid)
		if info.Mode().IsRegular() && st.Nlink > 1 {
			key := [2]uint64{uint64(st.Dev), st.Ino}
			if first, seen := links[key]; seen {
				hdr.Typeflag = tar.TypeLink
				hdr.Linkname = first
				hdr.Size = 0
			} else {
				links[key] = hdr.Name
			}
		}
		if info.Mode().IsRegular() || info.IsDir() {
			xattrs, err := readXattrs(p)
			if err != nil {
				return fmt.Errorf("layer: /%s: %w", rel, err)
			}
			for k, v := range xattrs {
				if hdr.PAXRecords == nil {
					hdr.PAXRecords = map[string]string{}
				}
				hdr.PAXRecords["SCHILY.xattr."+k] = v
			}
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg || hdr.Size == 0 {
			return nil
		}
		src, err := os.Open(p)
		if err != nil {
			return err
		}
		defer src.Close()
		if n, err := io.Copy(tw, src); err != nil {
			return err
		} else if n != hdr.Size {
			return fmt.Errorf("layer: /%s changed while it was read", rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return &layer{path: path, digest: digestOf(blob), diffID: digestOf(diff), size: counted.n}, nil
}

// readXattrs returns the extended attributes of path, but for the build
// host's SELinux label (security.selinux) and integrity data
// (security.ima, security.evm), which say nothing about the image: a
// container's runtime labels its files itself, and WSL refuses them. A
// file system that has none to give (ENOTSUP) is not an error.
func readXattrs(path string) (map[string]string, error) {
	size, err := syscall.Listxattr(path, nil)
	if errors.Is(err, syscall.ENOTSUP) || size == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	buf := make([]byte, size)
	if size, err = syscall.Listxattr(path, buf); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, name := range strings.Split(strings.TrimRight(string(buf[:size]), "\x00"), "\x00") {
		if name == "" || hostXattr[name] {
			continue
		}
		n, err := syscall.Getxattr(path, name, nil)
		if errors.Is(err, syscall.ENODATA) {
			continue
		}
		if err != nil {
			return nil, err
		}
		val := make([]byte, n)
		if n, err = syscall.Getxattr(path, name, val); err != nil {
			return nil, err
		}
		out[name] = string(val[:n])
	}
	return out, nil
}

// hostXattr are the extended attributes readXattrs leaves out.
var hostXattr = map[string]bool{"security.selinux": true, "security.ima": true, "security.evm": true}

// ociConfig is the image configuration (image-spec config.md).
type ociConfig struct {
	Created      time.Time    `json:"created"`
	Architecture string       `json:"architecture"`
	OS           string       `json:"os"`
	Config       ociRunConfig `json:"config"`
	RootFS       ociRootFS    `json:"rootfs"`
	History      []ociHistory `json:"history"`
}

type ociRunConfig struct {
	User       string            `json:"User,omitempty"`
	Env        []string          `json:"Env,omitempty"`
	Entrypoint []string          `json:"Entrypoint,omitempty"`
	Cmd        []string          `json:"Cmd,omitempty"`
	WorkingDir string            `json:"WorkingDir,omitempty"`
	Labels     map[string]string `json:"Labels,omitempty"`
}

type ociRootFS struct {
	Type    string   `json:"type"`
	DiffIDs []string `json:"diff_ids"`
}

type ociHistory struct {
	Created   time.Time `json:"created"`
	CreatedBy string    `json:"created_by"`
}

// goArch is the OCI (Go) name of an xbps architecture.
func goArch(arch string) (string, error) {
	switch arch {
	case "x86_64":
		return "amd64", nil
	case "aarch64":
		return "arm64", nil
	}
	return "", fmt.Errorf("no OCI architecture for %s", arch)
}

// imageConfig is the configuration of img, whose one layer is l.
func imageConfig(img *image.Image, l *layer, created time.Time) (ociConfig, error) {
	arch, err := goArch(img.Arch)
	if err != nil {
		return ociConfig{}, err
	}
	o := img.OCI
	env := append([]string{}, o.Env...)
	hasPath := false
	for _, e := range env {
		hasPath = hasPath || strings.HasPrefix(e, "PATH=")
	}
	if !hasPath {
		env = append([]string{defaultPath}, env...)
	}
	labels := map[string]string{
		"org.opencontainers.image.title":       img.Name,
		"org.opencontainers.image.description": img.Description,
		"org.opencontainers.image.version":     img.Version,
		"org.opencontainers.image.created":     created.Format(time.RFC3339),
	}
	for k, v := range o.Labels {
		labels[k] = v
	}
	return ociConfig{
		Created: created, Architecture: arch, OS: "linux",
		Config: ociRunConfig{
			User: o.User, Env: env, Entrypoint: o.Entrypoint, Cmd: o.Cmd,
			WorkingDir: o.WorkDir, Labels: labels,
		},
		RootFS:  ociRootFS{Type: "layers", DiffIDs: []string{l.diffID}},
		History: []ociHistory{{Created: created, CreatedBy: "sldist build " + img.Name}},
	}, nil
}

// writeOCIArchive writes out, an OCI image layout in a tar (what
// `podman save --format oci-archive` makes): oci-layout, index.json and
// the blobs (the layer, the config, the manifest). index.json names the
// image <repository>:<version>. A docker-style manifest.json beside them
// lets `docker load` read the same file.
func writeOCIArchive(img *image.Image, l *layer, created time.Time, out string) error {
	cfg, err := imageConfig(img, l, created)
	if err != nil {
		return err
	}
	cfgJSON, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	cfgDesc := descriptor{MediaType: mediaConfig, Digest: digestBytes(cfgJSON), Size: int64(len(cfgJSON))}
	manifest := struct {
		SchemaVersion int               `json:"schemaVersion"`
		MediaType     string            `json:"mediaType"`
		Config        descriptor        `json:"config"`
		Layers        []descriptor      `json:"layers"`
		Annotations   map[string]string `json:"annotations,omitempty"`
	}{
		SchemaVersion: 2, MediaType: mediaManifest, Config: cfgDesc,
		Layers:      []descriptor{{MediaType: mediaLayer, Digest: l.digest, Size: l.size}},
		Annotations: map[string]string{"org.opencontainers.image.created": created.Format(time.RFC3339)},
	}
	manJSON, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	ref := img.Ref()
	index := struct {
		SchemaVersion int          `json:"schemaVersion"`
		MediaType     string       `json:"mediaType"`
		Manifests     []descriptor `json:"manifests"`
	}{
		SchemaVersion: 2, MediaType: mediaIndex,
		Manifests: []descriptor{{
			MediaType: mediaManifest, Digest: digestBytes(manJSON), Size: int64(len(manJSON)),
			Annotations: map[string]string{
				// podman and skopeo take the name from here; containerd
				// (docker 25 and later) from io.containerd.image.name.
				"org.opencontainers.image.ref.name": ref,
				"io.containerd.image.name":          "docker.io/" + ref,
			},
		}},
	}
	indexJSON, err := json.Marshal(index)
	if err != nil {
		return err
	}
	docker := []struct {
		Config   string
		RepoTags []string
		Layers   []string
	}{{
		Config:   blobPath(cfgDesc.Digest),
		RepoTags: []string{ref},
		Layers:   []string{blobPath(l.digest)},
	}}
	dockerJSON, err := json.Marshal(docker)
	if err != nil {
		return err
	}

	tmp := out + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	defer f.Close()
	tw := tar.NewWriter(f)
	add := func(name string, data []byte) error {
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: created, Typeflag: tar.TypeReg, Format: tar.FormatPAX}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	dirs := []string{"blobs/", "blobs/sha256/"}
	for _, d := range dirs {
		if err := tw.WriteHeader(&tar.Header{Name: d, Mode: 0o755, ModTime: created, Typeflag: tar.TypeDir, Format: tar.FormatPAX}); err != nil {
			return err
		}
	}
	blobs := []struct {
		digest string
		data   []byte
	}{{cfgDesc.Digest, cfgJSON}, {digestBytes(manJSON), manJSON}}
	sort.Slice(blobs, func(i, j int) bool { return blobs[i].digest < blobs[j].digest })
	for _, b := range blobs {
		if err := add(blobPath(b.digest), b.data); err != nil {
			return err
		}
	}
	lf, err := os.Open(l.path)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := tw.WriteHeader(&tar.Header{Name: blobPath(l.digest), Mode: 0o644, Size: l.size, ModTime: created, Typeflag: tar.TypeReg, Format: tar.FormatPAX}); err != nil {
		return err
	}
	if n, err := io.Copy(tw, lf); err != nil {
		return err
	} else if n != l.size {
		return fmt.Errorf("layer blob: %d bytes, expected %d", n, l.size)
	}
	for _, e := range []struct {
		name string
		data []byte
	}{
		{"oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)},
		{"index.json", indexJSON},
		{"manifest.json", dockerJSON},
	} {
		if err := add(e.name, e.data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, out)
}

func blobPath(digest string) string {
	return "blobs/sha256/" + strings.TrimPrefix(digest, "sha256:")
}

func digestOf(h hash.Hash) string { return "sha256:" + hex.EncodeToString(h.Sum(nil)) }

func digestBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// counter counts the bytes written through it.
type counter struct{ n int64 }

func (c *counter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}
