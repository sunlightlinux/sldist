package build

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/sldist/pkg/image"
)

// ociTree makes a small root: a directory with its own mode, a file, an
// executable, a symlink, two hard links to one file, a fifo and a socket.
// It returns whether the file system took a user xattr on "etc/os-release".
func ociTree(t *testing.T, root string) bool {
	t.Helper()
	for _, d := range []string{"etc", "usr/bin", "root"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(root, "root"), 0o700); err != nil {
		t.Fatal(err)
	}
	mkfile(t, filepath.Join(root, "etc/os-release"), "NAME=Sunlight\n")
	mkfile(t, filepath.Join(root, "usr/bin/hello"), "#!/bin/sh\necho hi\n")
	if err := os.Chmod(filepath.Join(root, "usr/bin/hello"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("hello", filepath.Join(root, "usr/bin/hi")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(root, "usr/bin/hello"), filepath.Join(root, "usr/bin/hello2")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "root/fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", filepath.Join(root, "root/sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	err = syscall.Setxattr(filepath.Join(root, "etc/os-release"), "user.sldist", []byte("yes"), 0)
	return err == nil
}

type tarEntry struct {
	hdr  *tar.Header
	data []byte
}

func readTar(t *testing.T, r io.Reader) (map[string]tarEntry, []string) {
	t.Helper()
	tr := tar.NewReader(r)
	m := map[string]tarEntry{}
	var order []string
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return m, order
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		m[hdr.Name] = tarEntry{hdr, data}
		order = append(order, hdr.Name)
	}
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

func TestWriteLayer(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "rootfs")
	xattr := ociTree(t, root)
	var logged []string
	l, err := writeLayer(root, filepath.Join(dir, "layer.tar.gz"), func(f string, a ...any) {
		logged = append(logged, f)
	})
	if err != nil {
		t.Fatal(err)
	}
	blob, err := os.ReadFile(l.path)
	if err != nil {
		t.Fatal(err)
	}
	if sha(blob) != l.digest || int64(len(blob)) != l.size {
		t.Fatalf("digest/size of the blob: %s %d, file %s %d", l.digest, l.size, sha(blob), len(blob))
	}
	zr, err := gzip.NewReader(bytes.NewReader(blob))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if sha(plain) != l.diffID {
		t.Fatalf("diff_id %s, uncompressed tar %s", l.diffID, sha(plain))
	}
	m, order := readTar(t, bytes.NewReader(plain))
	want := []string{"etc/", "etc/os-release", "root/", "root/fifo", "usr/", "usr/bin/", "usr/bin/hello", "usr/bin/hello2", "usr/bin/hi"}
	if strings.Join(order, " ") != strings.Join(want, " ") {
		t.Fatalf("entries:\n got %v\nwant %v", order, want)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "socket") {
		t.Fatalf("the socket was not reported as skipped: %v", logged)
	}
	if e := m["root/"]; e.hdr.Mode&0o777 != 0o700 || e.hdr.Typeflag != tar.TypeDir {
		t.Fatalf("root/: mode %o type %c", e.hdr.Mode, e.hdr.Typeflag)
	}
	if e := m["usr/bin/hello"]; e.hdr.Mode&0o777 != 0o755 || string(e.data) != "#!/bin/sh\necho hi\n" {
		t.Fatalf("hello: mode %o data %q", e.hdr.Mode, e.data)
	}
	if e := m["usr/bin/hello2"]; e.hdr.Typeflag != tar.TypeLink || e.hdr.Linkname != "usr/bin/hello" || len(e.data) != 0 {
		t.Fatalf("hello2: type %c link %q, %d bytes", e.hdr.Typeflag, e.hdr.Linkname, len(e.data))
	}
	if e := m["usr/bin/hi"]; e.hdr.Typeflag != tar.TypeSymlink || e.hdr.Linkname != "hello" {
		t.Fatalf("hi: type %c link %q", e.hdr.Typeflag, e.hdr.Linkname)
	}
	if e := m["root/fifo"]; e.hdr.Typeflag != tar.TypeFifo {
		t.Fatalf("fifo: type %c", e.hdr.Typeflag)
	}
	e := m["etc/os-release"]
	if e.hdr.Uid != os.Getuid() || e.hdr.Uname != "" || e.hdr.Gname != "" {
		t.Fatalf("owner: uid %d uname %q gname %q", e.hdr.Uid, e.hdr.Uname, e.hdr.Gname)
	}
	if xattr && e.hdr.PAXRecords["SCHILY.xattr.user.sldist"] != "yes" {
		t.Fatalf("xattr not kept: %v", e.hdr.PAXRecords)
	}
	for k := range e.hdr.PAXRecords {
		if k == "SCHILY.xattr.security.selinux" {
			t.Fatalf("the host's SELinux label was packed: %v", e.hdr.PAXRecords)
		}
	}
	if !xattr {
		t.Log("the temporary file system takes no user xattrs: not checked")
	}
}

func TestWriteOCIArchive(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "rootfs")
	ociTree(t, root)
	l, err := writeLayer(root, filepath.Join(dir, "layer.tar.gz"), func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	img := &image.Image{
		Name: "container-base", Description: "test", Type: "oci", Version: "2026.12.0", Arch: "x86_64",
		OCI: &image.OCI{
			Repository: "sunlightlinux/container-base", Cmd: []string{"/bin/bash"},
			Env: []string{"LANG=C.UTF-8"}, WorkDir: "/root",
			Labels: map[string]string{"org.opencontainers.image.title": "mine", "x.y": "z"},
		},
	}
	created := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	out := filepath.Join(dir, "out.oci.tar")
	if err := writeOCIArchive(img, l, created, out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(out + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("the temporary file was left behind")
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m, _ := readTar(t, f)
	blob := func(digest string) []byte {
		t.Helper()
		e, ok := m[blobPath(digest)]
		if !ok {
			t.Fatalf("no blob %s", digest)
		}
		if sha(e.data) != digest {
			t.Fatalf("blob %s has digest %s", digest, sha(e.data))
		}
		return e.data
	}
	if string(m["oci-layout"].data) != `{"imageLayoutVersion":"1.0.0"}` {
		t.Fatalf("oci-layout = %q", m["oci-layout"].data)
	}
	var index struct {
		SchemaVersion int
		MediaType     string
		Manifests     []descriptor
	}
	if err := json.Unmarshal(m["index.json"].data, &index); err != nil {
		t.Fatal(err)
	}
	if index.SchemaVersion != 2 || index.MediaType != mediaIndex || len(index.Manifests) != 1 {
		t.Fatalf("index: %+v", index)
	}
	md := index.Manifests[0]
	if md.Annotations["org.opencontainers.image.ref.name"] != "sunlightlinux/container-base:2026.12.0" ||
		md.Annotations["io.containerd.image.name"] != "docker.io/sunlightlinux/container-base:2026.12.0" {
		t.Fatalf("index annotations: %v", md.Annotations)
	}
	manData := blob(md.Digest)
	if int64(len(manData)) != md.Size || md.MediaType != mediaManifest {
		t.Fatalf("manifest descriptor %+v, %d bytes", md, len(manData))
	}
	var man struct {
		SchemaVersion int
		MediaType     string
		Config        descriptor
		Layers        []descriptor
	}
	if err := json.Unmarshal(manData, &man); err != nil {
		t.Fatal(err)
	}
	if man.SchemaVersion != 2 || man.MediaType != mediaManifest || man.Config.MediaType != mediaConfig ||
		len(man.Layers) != 1 || man.Layers[0].MediaType != mediaLayer {
		t.Fatalf("manifest: %+v", man)
	}
	layerData := blob(man.Layers[0].Digest)
	if int64(len(layerData)) != man.Layers[0].Size || man.Layers[0].Digest != l.digest {
		t.Fatalf("layer descriptor %+v, %d bytes", man.Layers[0], len(layerData))
	}
	var cfg ociConfig
	if err := json.Unmarshal(blob(man.Config.Digest), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Architecture != "amd64" || cfg.OS != "linux" || !cfg.Created.Equal(created) {
		t.Fatalf("config: %s/%s %v", cfg.OS, cfg.Architecture, cfg.Created)
	}
	if len(cfg.RootFS.DiffIDs) != 1 || cfg.RootFS.DiffIDs[0] != l.diffID || cfg.RootFS.Type != "layers" {
		t.Fatalf("rootfs: %+v", cfg.RootFS)
	}
	c := cfg.Config
	if len(c.Env) != 2 || c.Env[0] != defaultPath || c.Env[1] != "LANG=C.UTF-8" {
		t.Fatalf("env: %v", c.Env)
	}
	if strings.Join(c.Cmd, " ") != "/bin/bash" || c.WorkingDir != "/root" || c.User != "" || c.Entrypoint != nil {
		t.Fatalf("run config: %+v", c)
	}
	if c.Labels["org.opencontainers.image.title"] != "mine" || c.Labels["x.y"] != "z" ||
		c.Labels["org.opencontainers.image.version"] != "2026.12.0" ||
		c.Labels["org.opencontainers.image.created"] != "2026-12-13T10:00:00Z" {
		t.Fatalf("labels: %v", c.Labels)
	}
	var docker []struct {
		Config   string
		RepoTags []string
		Layers   []string
	}
	if err := json.Unmarshal(m["manifest.json"].data, &docker); err != nil {
		t.Fatal(err)
	}
	if len(docker) != 1 || docker[0].Config != blobPath(man.Config.Digest) ||
		len(docker[0].Layers) != 1 || docker[0].Layers[0] != blobPath(l.digest) ||
		len(docker[0].RepoTags) != 1 || docker[0].RepoTags[0] != "sunlightlinux/container-base:2026.12.0" {
		t.Fatalf("docker manifest.json: %+v", docker)
	}
}

func TestImageConfigKeepsPath(t *testing.T) {
	img := &image.Image{Name: "x", Version: "1", Arch: "x86_64", OCI: &image.OCI{Cmd: []string{"sh"}, Env: []string{"PATH=/bin"}}}
	cfg, err := imageConfig(img, &layer{diffID: "sha256:0"}, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cfg.Config.Env, " ") != "PATH=/bin" {
		t.Fatalf("env: %v", cfg.Config.Env)
	}
	img.Arch = "riscv64"
	if _, err := imageConfig(img, &layer{}, time.Unix(0, 0)); err == nil {
		t.Fatal("an unknown architecture was accepted")
	}
}
