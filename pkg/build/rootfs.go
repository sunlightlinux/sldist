package build

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/sunlightlinux/sldist/pkg/image"
)

// installRoot installs pkgs and their dependencies into root with
// xbps-install. The host's configured repositories are ignored (-i): the
// image is built from the ones it names, and nothing else. The signing
// keys are copied from keysDir first, so xbps trusts them without asking.
func (r *runner) installRoot(root, cache, keysDir string, repos, pkgs []string) error {
	if err := copyKeys(keysDir, filepath.Join(root, "var/db/xbps/keys")); err != nil {
		return err
	}
	args := []string{"-S", "-y", "-i", "-r", root, "-c", cache}
	for _, repo := range repos {
		args = append(args, "-R", repo)
	}
	args = append(args, pkgs...)
	return r.run("xbps-install", args...)
}

// noExtractConf is the file of the image's noextract patterns, in its
// /etc/xbps.d.
const noExtractConf = "etc/xbps.d/20-sldist-noextract.conf"

// writeNoExtract writes the image's noextract patterns into root's
// /etc/xbps.d before anything is installed there: xbps-install -r reads
// its configuration from the root it installs into, so it leaves the
// files out of the build, and of every later install in the image.
func writeNoExtract(root string, patterns []string) error {
	if len(patterns) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString("# Written by sldist from the image's noextract: files of the packages\n" +
		"# that are not unpacked (xbps.d(5)). Delete this file to have them,\n" +
		"# then reinstall a package (xbps-install -f) to get its files back.\n")
	for _, p := range patterns {
		b.WriteString("noextract=" + p + "\n")
	}
	p := filepath.Join(root, noExtractConf)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(b.String()), 0o644)
}

// copyKeys copies the xbps signing keys (*.plist) of src into dst.
func copyKeys(src, dst string) error {
	keys, err := filepath.Glob(filepath.Join(src, "*.plist"))
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return fmt.Errorf("no xbps keys in %s", src)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, k := range keys {
		data, err := os.ReadFile(k)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dst, filepath.Base(k)), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// enableService links name into root's /etc/slinit.d/boot.d, which is what
// `slinitctl enable` does on a running system. The service must exist, in
// /etc/slinit.d (the administrator's) or /usr/lib/slinit.d (the
// packages'), so a typo is an error and not a dangling link.
func enableService(root, name string) error {
	target := ""
	for _, dir := range []string{"/etc/slinit.d", "/usr/lib/slinit.d"} {
		if _, err := os.Stat(filepath.Join(root, dir, name)); err == nil {
			target = filepath.Join(dir, name)
			break
		}
	}
	if target == "" {
		return fmt.Errorf("enable %s: no such service in /etc/slinit.d or /usr/lib/slinit.d", name)
	}
	dir := filepath.Join(root, "etc/slinit.d/boot.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	link := filepath.Join(dir, name)
	_ = os.Remove(link)
	return os.Symlink(target, link)
}

// copyOverlay copies the tree src over root, keeping each file's mode
// and giving everything to root:root (the checkout belongs to whoever
// cloned it). A symlink is copied as a symlink.
func copyOverlay(src, root string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		dst := filepath.Join(root, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
				return err
			}
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(dst)
			if err := os.Symlink(target, dst); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			_ = os.Remove(dst)
			if err := os.WriteFile(dst, data, info.Mode().Perm()); err != nil {
				return err
			}
			// WriteFile's mode goes through the umask.
			if err := os.Chmod(dst, info.Mode().Perm()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("overlay: %s is not a file, directory or symlink", path)
		}
		return os.Lchown(dst, 0, 0)
	})
}

// kernelVersion picks the newest kernel in root: a directory of
// /usr/lib/modules with a /boot/vmlinuz-<version> beside it.
func kernelVersion(root string) (string, error) {
	entries, err := os.ReadDir(filepath.Join(root, "usr/lib/modules"))
	if err != nil {
		return "", fmt.Errorf("no kernel in the image: %w", err)
	}
	var found []string
	for _, e := range entries {
		if _, err := os.Stat(filepath.Join(root, "boot", "vmlinuz-"+e.Name())); err == nil {
			found = append(found, e.Name())
		}
	}
	if len(found) == 0 {
		return "", fmt.Errorf("no kernel in the image: no /boot/vmlinuz-* beside /usr/lib/modules")
	}
	sort.Slice(found, func(i, j int) bool { return versionLess(found[i], found[j]) })
	return found[len(found)-1], nil
}

var digitsRE = regexp.MustCompile(`[0-9]+|[^0-9]+`)

// versionLess compares two kernel versions: runs of digits as numbers,
// the rest as text, so 7.10.1_1 is newer than 7.3.0_7.
func versionLess(a, b string) bool {
	pa, pb := digitsRE.FindAllString(a, -1), digitsRE.FindAllString(b, -1)
	for i := 0; i < len(pa) && i < len(pb); i++ {
		if pa[i] == pb[i] {
			continue
		}
		na, ea := strconv.ParseUint(pa[i], 10, 64)
		nb, eb := strconv.ParseUint(pb[i], 10, 64)
		if ea == nil && eb == nil {
			return na < nb
		}
		return pa[i] < pb[i]
	}
	return len(pa) < len(pb)
}

// Package is one installed package, as the manifest lists it.
type Package struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// parsePackages reads `xbps-query -l`: "ii <pkgver> <description>".
func parsePackages(r io.Reader) ([]Package, error) {
	var pkgs []Package
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		pkgver := f[1]
		i := strings.LastIndexByte(pkgver, '-')
		if i <= 0 || i == len(pkgver)-1 {
			return nil, fmt.Errorf("xbps-query: %q is not <name>-<version>", pkgver)
		}
		pkgs = append(pkgs, Package{Name: pkgver[:i], Version: pkgver[i+1:]})
	}
	return pkgs, sc.Err()
}

// lockRoot locks root's password in /etc/shadow: a live medium logs root
// in on the console without one, and must not let anyone in over the
// network with an empty or well-known one.
func lockRoot(root string) error {
	path := filepath.Join(root, "etc/shadow")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := bytes.Split(data, []byte("\n"))
	found := false
	for i, l := range lines {
		f := bytes.SplitN(l, []byte(":"), 3)
		if len(f) < 3 || string(f[0]) != "root" {
			continue
		}
		found = true
		if !bytes.HasPrefix(f[1], []byte("!")) {
			f[1] = append([]byte("!"), f[1]...)
		}
		lines[i] = bytes.Join(f, []byte(":"))
	}
	if !found {
		return fmt.Errorf("lock root: no root in %s", path)
	}
	return os.WriteFile(path, bytes.Join(lines, []byte("\n")), 0o600)
}

// addUser creates an account in root with useradd, run in the root so
// that its own groups and /etc/skel are the ones used.
func (r *runner) addUser(root string, u image.User) error {
	shell := u.Shell
	if shell == "" {
		shell = "/bin/bash"
	}
	args := []string{root, "useradd", "-m", "-s", shell}
	if u.FullName != "" {
		args = append(args, "-c", u.FullName)
	}
	if len(u.Groups) > 0 {
		args = append(args, "-G", strings.Join(u.Groups, ","))
	}
	args = append(args, u.Name)
	if err := r.run("chroot", args...); err != nil {
		return fmt.Errorf("user %s: %w", u.Name, err)
	}
	// useradd leaves the password locked ("!"); empty lets the account
	// in without one.
	if u.Password == "empty" {
		if err := r.run("chroot", root, "passwd", "-d", u.Name); err != nil {
			return fmt.Errorf("user %s: %w", u.Name, err)
		}
	}
	return nil
}

// chmodAll sets the mode of every regular file directly in dir, if dir
// exists.
func chmodAll(dir string, mode os.FileMode) error {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Type().IsRegular() {
			if err := os.Chmod(filepath.Join(dir, e.Name()), mode); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkLinks makes sure that every absolute symlink of the overlay src
// leads to something in root: a link to a file the image's packages do
// not ship would be copied in silently and do nothing.
func checkLinks(src, root string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return err
		}
		target, err := os.Readlink(path)
		if err != nil {
			return err
		}
		if !filepath.IsAbs(target) {
			return nil
		}
		if _, err := os.Stat(filepath.Join(root, target)); err != nil {
			rel, _ := filepath.Rel(src, path)
			return fmt.Errorf("overlay %s: /%s -> %s: no such file in the image", src, rel, target)
		}
		return nil
	})
}
