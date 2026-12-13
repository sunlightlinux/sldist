// Package build turns an image definition into an image.
//
// An ISO is built in four steps, all under the work directory:
//
//  1. the root: xbps-install puts the image's packages into an empty
//     directory, from the image's repositories alone; then the overlay,
//     the services, the hostname, an empty machine-id and a locked root
//     password;
//  2. the live initramfs: dracut with dmsquash-live, run in the root so
//     that it matches the image's kernel;
//  3. the tools root: squashfs-tools, xorriso, mtools, dosfstools and
//     GRUB, installed the same way into a directory of their own, so the
//     build host needs xbps and nothing else;
//  4. the ISO: in the tools root, a squashfs of the root, a standalone
//     GRUB for UEFI on a small FAT image, and xorriso.
//
// A container image ("oci") has no kernel and no boot: its root, built the
// same way, is packed as the one layer of an OCI image, written as an OCI
// archive that podman, skopeo and docker load.
//
// A WSL distribution ("wsl") is a root of the same kind, with WSL's
// /etc/wsl-distribution.conf and /etc/wsl.conf, packed as the gzip'd tar
// that `wsl --install --from-file` takes.
//
// The output is <name>-<version>-<arch>.iso (or .oci.tar, or .wsl), a .sha256
// beside it, and a .manifest.json listing the kernel (for an ISO) and
// every package in the image.
package build

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/sunlightlinux/sldist/pkg/image"
)

// Options say where a build works and what it may use.
type Options struct {
	// Work holds the build's roots; a build of the same image starts by
	// deleting what the last one left there. The package cache in it is
	// kept between builds.
	Work string
	// Out receives the image and the files beside it.
	Out string
	// Repos are searched ahead of the image's own: a closer mirror of the
	// same packages, say. xbps takes a package from the first repository
	// that has it.
	Repos []string
	// Keys is the directory of xbps signing keys the build trusts;
	// /var/db/xbps/keys when empty.
	Keys string
	// Log receives every command and its output.
	Log io.Writer
}

// Manifest is written beside the image.
type Manifest struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Arch    string `json:"arch"`
	Type    string `json:"type"`
	Kernel  string `json:"kernel,omitempty"`
	// Ref is a container image's name, <repository>:<version>.
	Ref   string    `json:"ref,omitempty"`
	Built time.Time `json:"built"`
	Repos []string  `json:"repos"`
	// NoExtract are the files of the packages left out of the image.
	NoExtract []string  `json:"noextract,omitempty"`
	Packages  []Package `json:"packages"`
}

// Build builds img and returns the image's path.
func Build(img *image.Image, o Options) (string, error) {
	if img.Type != "iso" && img.Type != "oci" && img.Type != "wsl" {
		return "", fmt.Errorf("type %s: iso, oci or wsl", img.Type)
	}
	if os.Geteuid() != 0 {
		return "", errors.New("the build must run as root: it installs packages into a root and uses chroot and bind mounts")
	}
	for _, tool := range []string{"xbps-install", "xbps-query", "chroot"} {
		if _, err := exec.LookPath(tool); err != nil {
			return "", fmt.Errorf("%s is not installed: the build host must be a Sunlight (or Void) machine", tool)
		}
	}
	if o.Keys == "" {
		o.Keys = "/var/db/xbps/keys"
	}
	if o.Log == nil {
		o.Log = os.Stderr
	}
	work, err := filepath.Abs(filepath.Join(o.Work, img.Name))
	if err != nil {
		return "", err
	}
	cache, err := filepath.Abs(filepath.Join(o.Work, "cache"))
	if err != nil {
		return "", err
	}
	root := filepath.Join(work, "rootfs")
	tools := filepath.Join(work, "tools")
	r := &runner{log: o.Log, env: []string{"XBPS_ARCH=" + img.Arch}}
	repos := append(append([]string{}, o.Repos...), img.Repos...)

	for _, d := range []string{root, tools} {
		if err := removeAll(d); err != nil {
			return "", err
		}
	}
	for _, d := range []string{root, tools, cache, o.Out} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return "", err
		}
	}

	if err := writeNoExtract(root, img.NoExtract); err != nil {
		return "", err
	}
	r.logf("root: %d packages from %d repositories", len(img.Packages), len(repos))
	if err := r.installRoot(root, cache, o.Keys, repos, img.Packages); err != nil {
		return "", err
	}
	if err := r.configure(img, root); err != nil {
		return "", err
	}
	out, err := r.output("xbps-query", "-r", root, "-l")
	if err != nil {
		return "", err
	}
	pkgs, err := parsePackages(bytes.NewReader(out))
	if err != nil {
		return "", err
	}
	m := Manifest{
		Name: img.Name, Version: img.Version, Arch: img.Arch, Type: img.Type,
		Built: time.Now().UTC().Truncate(time.Second),
		Repos: img.Repos, NoExtract: img.NoExtract, Packages: pkgs,
	}
	stem := filepath.Join(o.Out, img.FileStem())
	var result string
	switch img.Type {
	case "oci":
		m.Ref = img.Ref()
		result = stem + ".oci.tar"
		if err := r.buildOCI(img, root, work, m.Built, result); err != nil {
			return "", err
		}
	case "wsl":
		result = stem + ".wsl"
		if err := r.buildWSL(img, root, work, result); err != nil {
			return "", err
		}
	default:
		result = stem + ".iso"
		if m.Kernel, err = r.buildISO(img, root, tools, work, cache, o.Keys, repos, result); err != nil {
			return "", err
		}
	}
	if err := writeManifest(stem, m); err != nil {
		return "", err
	}
	if err := writeSum(result); err != nil {
		return "", err
	}
	r.logf("done: %s", result)
	return result, nil
}

// buildOCI packs root as the one layer of an OCI image, at out.
func (r *runner) buildOCI(img *image.Image, root, work string, created time.Time, out string) error {
	// A mount left in the root would be packed with it.
	if err := noMounts(root); err != nil {
		return err
	}
	r.logf("layer: packing the root")
	l, err := writeLayer(root, filepath.Join(work, "layer.tar.gz"), r.logf)
	if err != nil {
		return err
	}
	defer os.Remove(l.path)
	r.logf("layer: %s, %d bytes", l.digest, l.size)
	return writeOCIArchive(img, l, created, out)
}

// buildISO makes the live initramfs and the tools root, and assembles the
// ISO at iso. It returns the kernel's version.
func (r *runner) buildISO(img *image.Image, root, tools, work, cache, keys string, repos []string, iso string) (string, error) {
	kver, err := kernelVersion(root)
	if err != nil {
		return "", err
	}

	r.logf("live initramfs for %s", kver)
	initramfs := filepath.Join(work, "initramfs-live.img")
	if err := r.liveInitramfs(root, kver, initramfs); err != nil {
		return "", err
	}
	// The package's own initramfs is of no use on a live medium, which
	// boots the one above: leave it out of the squashfs.
	if old, _ := filepath.Glob(filepath.Join(root, "boot/initramfs-*.img")); len(old) > 0 {
		for _, f := range old {
			if err := os.Remove(f); err != nil {
				return "", err
			}
		}
	}

	r.logf("tools root")
	if err := r.installRoot(tools, cache, keys, repos, toolPackages); err != nil {
		return "", err
	}
	if err := r.assembleISO(img, root, tools, kver, initramfs, iso); err != nil {
		return "", err
	}
	return kver, nil
}

// configure applies what the definition says on top of the packages.
func (r *runner) configure(img *image.Image, root string) error {
	for _, dir := range img.OverlayDirs() {
		if err := copyOverlay(dir, root); err != nil {
			return fmt.Errorf("overlay: %w", err)
		}
	}
	for _, dir := range img.OverlayDirs() {
		if err := checkLinks(dir, root); err != nil {
			return err
		}
	}
	// sudo ignores a drop-in that others can write; git keeps no 0440.
	if err := chmodAll(filepath.Join(root, "etc/sudoers.d"), 0o440); err != nil {
		return err
	}
	if img.Plasma != nil && img.Plasma.Dark {
		if err := plasmaDark(root); err != nil {
			return err
		}
	}
	for _, u := range img.Users {
		if err := r.addUser(root, u); err != nil {
			return err
		}
	}
	for _, s := range img.Services {
		if err := enableService(root, s); err != nil {
			return err
		}
	}
	if img.Hostname != "" {
		if err := os.WriteFile(filepath.Join(root, "etc/hostname"), []byte(img.Hostname+"\n"), 0o644); err != nil {
			return err
		}
	}
	// Empty, so that every boot of the medium (and every system installed
	// by copying it) makes its own.
	if err := os.WriteFile(filepath.Join(root, "etc/machine-id"), nil, 0o444); err != nil {
		return err
	}
	if err := lockRoot(root); err != nil {
		return err
	}
	return removeAll(filepath.Join(root, "var/cache/xbps"))
}

// writeManifest writes <stem>.manifest.json.
func writeManifest(stem string, m Manifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(stem+".manifest.json", append(data, '\n'), 0o644)
}

// writeSum writes <iso>.sha256 in sha256sum's format.
func writeSum(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	line := hex.EncodeToString(h.Sum(nil)) + "  " + filepath.Base(path) + "\n"
	return os.WriteFile(path+".sha256", []byte(line), 0o644)
}
