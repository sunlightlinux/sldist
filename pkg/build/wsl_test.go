package build

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/sldist/pkg/image"
)

func TestWSLConfigs(t *testing.T) {
	dist, conf := wslConfigs(&image.WSL{Name: "SunlightLinux", OOBE: "/usr/libexec/wsl/oobe", Boot: "/usr/libexec/sldist/wsl-boot"})
	for _, want := range []string{"[oobe]\n", "command = /usr/libexec/wsl/oobe\n", "defaultUid = 1000\n", "defaultName = SunlightLinux\n", "[shortcut]\nenabled = true\n"} {
		if !strings.Contains(string(dist), want) {
			t.Errorf("wsl-distribution.conf lacks %q:\n%s", want, dist)
		}
	}
	if !strings.Contains(string(conf), "[boot]\ncommand = /usr/libexec/sldist/wsl-boot\n") {
		t.Errorf("wsl.conf:\n%s", conf)
	}

	// Without an OOBE program WSL starts as root: no defaultUid.
	dist, conf = wslConfigs(&image.WSL{Name: "x"})
	if strings.Contains(string(dist), "command") || strings.Contains(string(dist), "defaultUid") {
		t.Errorf("no oobe, yet:\n%s", dist)
	}
	if conf != nil {
		t.Errorf("no boot command, yet wsl.conf:\n%s", conf)
	}
}

// wslRoot makes a root with what prepareWSL needs: /bin/sh (a symlink to
// dash, as in the image), the two programs, and a resolv.conf to remove.
func wslRoot(t *testing.T) string {
	root := t.TempDir()
	mkfile(t, filepath.Join(root, "usr/bin/dash"), "#!")
	mkfile(t, filepath.Join(root, "usr/libexec/wsl/oobe"), "#!")
	mkfile(t, filepath.Join(root, "usr/libexec/sldist/wsl-boot"), "#!")
	for _, p := range []string{"usr/bin/dash", "usr/libexec/wsl/oobe", "usr/libexec/sldist/wsl-boot"} {
		if err := os.Chmod(filepath.Join(root, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// /bin -> usr/bin and /usr/bin/sh -> /usr/bin/dash: an absolute link,
	// which must be read inside the root, not on the build host.
	if err := os.Symlink("usr/bin", filepath.Join(root, "bin")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/bin/dash", filepath.Join(root, "usr/bin/sh")); err != nil {
		t.Fatal(err)
	}
	mkfile(t, filepath.Join(root, "etc/resolv.conf"), "nameserver 192.0.2.1\n")
	return root
}

var testWSL = &image.WSL{Name: "SunlightLinux", OOBE: "/usr/libexec/wsl/oobe", Boot: "/usr/libexec/sldist/wsl-boot --x"}

func TestPrepareWSL(t *testing.T) {
	root := wslRoot(t)
	if err := prepareWSL(root, testWSL, t.Logf); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{wslDistConf, wslConf} {
		fi, err := os.Stat(filepath.Join(root, f))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o644 {
			t.Errorf("%s mode %o, want 644", f, fi.Mode().Perm())
		}
	}
	if _, err := os.Lstat(filepath.Join(root, "etc/resolv.conf")); !os.IsNotExist(err) {
		t.Errorf("resolv.conf is still there: %v", err)
	}
	// A second run finds the files it wrote: they came from elsewhere.
	if err := prepareWSL(root, testWSL, t.Logf); err == nil || !strings.Contains(err.Error(), "already in the root") {
		t.Fatalf("second run: %v", err)
	}
}

func TestPrepareWSLRefuses(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, root string)
		want  string
	}{
		{"wsl.conf from an overlay", func(t *testing.T, root string) {
			mkfile(t, filepath.Join(root, wslConf), "[boot]\n")
		}, "/etc/wsl.conf is already in the root"},
		{"a kernel", func(t *testing.T, root string) {
			mkfile(t, filepath.Join(root, "boot/vmlinuz-7.3.0"), "")
		}, "WSL boots its own kernel"},
		{"modules", func(t *testing.T, root string) {
			mkfile(t, filepath.Join(root, "usr/lib/modules/7.3.0/modules.dep"), "")
		}, "WSL boots its own kernel"},
		{"no /bin/sh", func(t *testing.T, root string) {
			os.Remove(filepath.Join(root, "usr/bin/dash"))
		}, "/bin/sh is not in the root"},
		{"oobe not executable", func(t *testing.T, root string) {
			os.Chmod(filepath.Join(root, "usr/libexec/wsl/oobe"), 0o644)
		}, "wsl.oobe: /usr/libexec/wsl/oobe is not an executable file"},
		{"no boot program", func(t *testing.T, root string) {
			os.Remove(filepath.Join(root, "usr/libexec/sldist/wsl-boot"))
		}, "wsl.boot: /usr/libexec/sldist/wsl-boot is not in the root"},
		{"sh leaves the root", func(t *testing.T, root string) {
			// ../ from / stays at /: the build host's env, which every
			// host has, does not count.
			os.Remove(filepath.Join(root, "usr/bin/sh"))
			os.Symlink("../../../../../../../../usr/bin/env", filepath.Join(root, "usr/bin/sh"))
		}, "/bin/sh is not in the root"},
		{"sh points at the host", func(t *testing.T, root string) {
			os.Remove(filepath.Join(root, "usr/bin/sh"))
			os.Symlink("/usr/bin/env", filepath.Join(root, "usr/bin/sh"))
		}, "/bin/sh is not in the root"},
		{"a link loop", func(t *testing.T, root string) {
			os.Remove(filepath.Join(root, "usr/bin/sh"))
			os.Symlink("sh", filepath.Join(root, "usr/bin/sh"))
		}, "too many levels"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := wslRoot(t)
			c.setup(t, root)
			err := prepareWSL(root, testWSL, t.Logf)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want one containing %q", err, c.want)
			}
		})
	}
}

// The .wsl file is a gzip'd tar of the root, named from the root down
// ("etc/wsl.conf"), with the WSL files root's and 0644.
func TestBuildWSLArchive(t *testing.T) {
	root := wslRoot(t)
	work := t.TempDir()
	out := filepath.Join(t.TempDir(), "x.wsl")
	r := &runner{log: os.Stderr}
	if err := r.buildWSL(&image.Image{WSL: testWSL}, root, work, out); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	seen := map[string]*tar.Header{}
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		seen[h.Name] = h
	}
	for _, n := range []string{"etc/wsl-distribution.conf", "etc/wsl.conf", "bin", "usr/bin/sh", "usr/libexec/wsl/oobe"} {
		if seen[n] == nil {
			t.Errorf("%s is not in the archive", n)
		}
	}
	if h := seen["etc/wsl.conf"]; h != nil && (h.Mode&0o7777 != 0o644 || h.Uname != "" || h.Gname != "") {
		t.Errorf("etc/wsl.conf: mode %o, owner %q:%q", h.Mode, h.Uname, h.Gname)
	}
	if seen["etc/resolv.conf"] != nil {
		t.Error("etc/resolv.conf is in the archive")
	}
	for n := range seen {
		if strings.HasPrefix(n, "/") || strings.HasPrefix(n, "./") {
			t.Errorf("entry %q is not named from the root down", n)
		}
	}
	if _, err := os.Stat(filepath.Join(work, "rootfs.tar.gz")); !os.IsNotExist(err) {
		t.Errorf("the work copy is left behind: %v", err)
	}
}
