package build

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/sunlightlinux/sldist/pkg/image"
)

// The two files that make a root a WSL distribution (WSL 2.4.4 and later).
const (
	wslDistConf = "etc/wsl-distribution.conf"
	wslConf     = "etc/wsl.conf"
)

// wslDefaultUID is the uid WSL starts the distribution as when an OOBE
// program creates the user: Microsoft's, and that of the first user
// useradd makes.
const wslDefaultUID = 1000

// wslConfigs returns /etc/wsl-distribution.conf, and /etc/wsl.conf (nil
// when the image sets nothing in it).
func wslConfigs(w *image.WSL) (dist, conf []byte) {
	var b strings.Builder
	b.WriteString("# Written by sldist: how WSL installs this distribution.\n[oobe]\n")
	if w.OOBE != "" {
		fmt.Fprintf(&b, "command = %s\ndefaultUid = %d\n", w.OOBE, wslDefaultUID)
	}
	fmt.Fprintf(&b, "defaultName = %s\n\n[shortcut]\nenabled = true\n", w.Name)
	dist = []byte(b.String())
	if w.Boot != "" {
		conf = []byte("# Written by sldist: how WSL starts this distribution.\n[boot]\ncommand = " + w.Boot + "\n")
	}
	return dist, conf
}

// prepareWSL turns the configured root into a WSL distribution's: it
// writes WSL's two files, takes out what WSL makes itself, and checks
// what WSL will need from the root.
func prepareWSL(root string, w *image.WSL, logf func(string, ...any)) error {
	dist, conf := wslConfigs(w)
	files := []struct {
		rel  string
		data []byte
	}{{wslDistConf, dist}, {wslConf, conf}}
	for _, f := range files {
		// They are the image definition's to write: one that a package
		// or an overlay brought would be lost without a word.
		if _, err := os.Lstat(filepath.Join(root, f.rel)); err == nil {
			return fmt.Errorf("/%s is already in the root: sldist writes it from the wsl section", f.rel)
		}
		if f.data == nil {
			continue
		}
		if err := os.WriteFile(filepath.Join(root, f.rel), f.data, 0o644); err != nil {
			return err
		}
	}
	// WSL writes its own, for the Windows host's DNS, and Microsoft asks
	// that the root not have one.
	p := filepath.Join(root, "etc/resolv.conf")
	if _, err := os.Lstat(p); err == nil {
		logf("wsl: removing /etc/resolv.conf: WSL writes its own")
		if err := os.Remove(p); err != nil {
			return err
		}
	}
	return checkWSLRoot(root, w)
}

// checkWSLRoot refuses a root WSL could not use, or one with what WSL
// brings itself: a kernel and its initramfs.
func checkWSLRoot(root string, w *image.WSL) error {
	var errs []error
	for _, pat := range []string{"boot/vmlinuz-*", "boot/initramfs-*", "usr/lib/modules/*"} {
		if m, _ := filepath.Glob(filepath.Join(root, pat)); len(m) > 0 {
			errs = append(errs, fmt.Errorf("/%s: WSL boots its own kernel; leave the kernel packages out", strings.TrimPrefix(m[0], root+"/")))
		}
	}
	if err := executable(root, "/bin/sh"); err != nil {
		errs = append(errs, err)
	}
	if w.OOBE != "" {
		if err := executable(root, w.OOBE); err != nil {
			errs = append(errs, fmt.Errorf("wsl.oobe: %w", err))
		}
	}
	// The boot command is run by a shell; its first word, when a path,
	// is a program the root must have.
	if f := strings.Fields(w.Boot); len(f) > 0 && strings.HasPrefix(f[0], "/") {
		if err := executable(root, f[0]); err != nil {
			errs = append(errs, fmt.Errorf("wsl.boot: %w", err))
		}
	}
	return errors.Join(errs...)
}

// executable checks that path, in root, is a program: a regular file (at
// the end of its links, which are read inside root) with an execute bit.
func executable(root, path string) error {
	p, err := resolveIn(root, path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s is not in the root", path)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		return fmt.Errorf("%s is not in the root", path)
	}
	if !fi.Mode().IsRegular() || fi.Mode()&0o111 == 0 {
		return fmt.Errorf("%s is not an executable file", path)
	}
	return nil
}

// resolveIn follows the symlinks of path as they would resolve with root
// as /, and returns the result as a host path.
func resolveIn(root, path string) (string, error) {
	cur := "/"
	rest := strings.Split(strings.Trim(path, "/"), "/")
	for hops := 0; len(rest) > 0; {
		name := rest[0]
		rest = rest[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, name)
		fi, err := os.Lstat(filepath.Join(root, next))
		if err != nil {
			return "", fs.ErrNotExist
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			cur = next
			continue
		}
		if hops++; hops > 40 {
			return "", errors.New("too many levels of symbolic links")
		}
		target, err := os.Readlink(filepath.Join(root, next))
		if err != nil {
			return "", err
		}
		if strings.HasPrefix(target, "/") {
			cur = "/"
		}
		rest = append(strings.Split(strings.Trim(target, "/"), "/"), rest...)
	}
	return filepath.Join(root, cur), nil
}

// buildWSL packs root as a .wsl file at out: the gzip'd tar of the root
// that `wsl --install --from-file` takes.
func (r *runner) buildWSL(img *image.Image, root, work, out string) error {
	if err := prepareWSL(root, img.WSL, r.logf); err != nil {
		return err
	}
	if err := noMounts(root); err != nil {
		return err
	}
	r.logf("wsl: packing the root")
	l, err := writeLayer(root, filepath.Join(work, "rootfs.tar.gz"), r.logf)
	if err != nil {
		return err
	}
	r.logf("wsl: %d bytes", l.size)
	return moveFile(l.path, out)
}
