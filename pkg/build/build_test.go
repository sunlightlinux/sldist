package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/sldist/pkg/image"
)

func testImage() *image.Image {
	return &image.Image{
		Name: "live-minimal", Version: "2026.12.0", Arch: "x86_64", Type: "iso",
		ISO: &image.ISO{
			Label:   "SUNLIGHT",
			Cmdline: "fbcon=nodefer",
			Entries: []image.Entry{
				{Title: "Install [VGA]", Console: "vga", Args: "sldist.installer=tty1"},
				{Title: "Shell [serial]", Console: "serial"},
			},
		},
	}
}

func TestGrubConfig(t *testing.T) {
	cfg := grubConfig(testImage())
	for _, want := range []string{
		"set default=0",
		`menuentry "Install [VGA]" {`,
		// The entry's console is last: it becomes /dev/console.
		"linux /boot/vmlinuz root=live:CDLABEL=SUNLIGHT rd.live.image rd.live.dir=LiveOS rd.live.squashimg=squashfs.img rd.overlay=1 console=ttyS0,115200 console=tty0 fbcon=nodefer sldist.installer=tty1\n",
		"console=tty0 console=ttyS0,115200 fbcon=nodefer\n",
		"initrd /boot/initramfs-live.img",
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("grub.cfg lacks %q:\n%s", want, cfg)
		}
	}
	if n := strings.Count(cfg, "menuentry "); n != 2 {
		t.Errorf("%d entries, want 2", n)
	}
	if strings.Contains(earlyConfig("SUNLIGHT"), "--label SUNLIGHT") == false {
		t.Error("early.cfg does not search the label")
	}
}

func TestVersionLess(t *testing.T) {
	for _, c := range []struct {
		a, b string
		less bool
	}{
		{"7.3.0_7", "7.10.1_1", true},
		{"7.10.1_1", "7.3.0_7", false},
		{"6.18.39_1", "7.3.0_7", true},
		{"7.3.0_7", "7.3.0_7", false},
		{"7.3.0", "7.3.0_1", true},
		{"7.3.0-rc1", "7.3.0-rc2", true},
	} {
		if got := versionLess(c.a, c.b); got != c.less {
			t.Errorf("versionLess(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

func mkfile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestKernelVersion(t *testing.T) {
	root := t.TempDir()
	if _, err := kernelVersion(root); err == nil {
		t.Fatal("found a kernel in an empty root")
	}
	for _, v := range []string{"6.18.39_1", "7.10.1_1", "7.3.0_7"} {
		if err := os.MkdirAll(filepath.Join(root, "usr/lib/modules", v), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := kernelVersion(root); err == nil {
		t.Fatal("found a kernel without a vmlinuz")
	}
	// 7.10.1_1 has modules but no vmlinuz: a leftover, not a kernel.
	mkfile(t, filepath.Join(root, "boot/vmlinuz-6.18.39_1"), "")
	mkfile(t, filepath.Join(root, "boot/vmlinuz-7.3.0_7"), "")
	got, err := kernelVersion(root)
	if err != nil || got != "7.3.0_7" {
		t.Fatalf("kernelVersion = %q, %v", got, err)
	}
}

func TestEnableService(t *testing.T) {
	root := t.TempDir()
	mkfile(t, filepath.Join(root, "usr/lib/slinit.d/sshd"), "type = process\n")
	mkfile(t, filepath.Join(root, "etc/slinit.d/dhcpcd"), "type = internal\n")
	mkfile(t, filepath.Join(root, "usr/lib/slinit.d/dhcpcd"), "type = process\n")
	if err := enableService(root, "sshd"); err != nil {
		t.Fatal(err)
	}
	if err := enableService(root, "dhcpcd"); err != nil {
		t.Fatal(err)
	}
	// Twice is fine.
	if err := enableService(root, "sshd"); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"sshd": "/usr/lib/slinit.d/sshd", "dhcpcd": "/etc/slinit.d/dhcpcd"} {
		got, err := os.Readlink(filepath.Join(root, "etc/slinit.d/boot.d", name))
		if err != nil || got != want {
			t.Errorf("%s -> %q, %v; want %q", name, got, err, want)
		}
	}
	if err := enableService(root, "nosuch"); err == nil {
		t.Error("enabled a service that does not exist")
	}
}

func TestCopyOverlay(t *testing.T) {
	src, root := t.TempDir(), t.TempDir()
	mkfile(t, filepath.Join(src, "etc/slinit.d/getty"), "new\n")
	mkfile(t, filepath.Join(src, "usr/libexec/sldist/live-getty"), "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(src, "usr/libexec/sldist/live-getty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("getty", filepath.Join(src, "etc/slinit.d/link")); err != nil {
		t.Fatal(err)
	}
	mkfile(t, filepath.Join(root, "etc/slinit.d/getty"), "old\n")
	err := copyOverlay(src, root)
	if err != nil && os.Geteuid() == 0 {
		t.Fatal(err)
	}
	if err != nil && !os.IsPermission(err) {
		t.Fatal(err) // as a user, only the chown may fail
	}
	if os.Geteuid() != 0 {
		t.Skip("not root: the files are copied but cannot be given to root")
	}
	if b, _ := os.ReadFile(filepath.Join(root, "etc/slinit.d/getty")); string(b) != "new\n" {
		t.Errorf("getty = %q", b)
	}
	fi, err := os.Stat(filepath.Join(root, "usr/libexec/sldist/live-getty"))
	if err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("live-getty mode: %v %v", fi, err)
	}
	if l, _ := os.Readlink(filepath.Join(root, "etc/slinit.d/link")); l != "getty" {
		t.Errorf("link -> %q", l)
	}
}

func TestMountPointsAndUnder(t *testing.T) {
	info := `22 1 0:21 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
36 22 0:5 / /srv/work/live\040minimal/rootfs/dev rw shared:2 - devtmpfs dev rw
37 22 0:6 / /srv/work2 rw - tmpfs tmpfs rw
`
	points, err := mountPoints(strings.NewReader(info))
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 3 || points[1] != "/srv/work/live minimal/rootfs/dev" {
		t.Fatalf("points = %q", points)
	}
	if p := under(points, "/srv/work/live minimal"); p != "/srv/work/live minimal/rootfs/dev" {
		t.Errorf("under = %q", p)
	}
	// /srv/work2 is not under /srv/work.
	if p := under(points, "/srv/work/"); p != "/srv/work/live minimal/rootfs/dev" {
		t.Errorf("under with a trailing slash = %q", p)
	}
	if p := under(points, "/srv/other"); p != "" {
		t.Errorf("under = %q, want nothing", p)
	}
	if p := under([]string{"/srv/work2"}, "/srv/work"); p != "" {
		t.Errorf("a sibling with the same prefix counted: %q", p)
	}
}

func TestRemoveAllRefusesMounts(t *testing.T) {
	dir := t.TempDir()
	mkfile(t, filepath.Join(dir, "a/b"), "x")
	if err := removeAll(filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a")); !os.IsNotExist(err) {
		t.Fatal("not deleted")
	}
	if err := removeAll("/proc"); err == nil || !strings.Contains(err.Error(), "refusing to delete /proc: /proc is mounted under /proc") {
		t.Fatalf("removeAll(/proc) = %v", err)
	}
}

func TestParsePackages(t *testing.T) {
	pkgs, err := parsePackages(strings.NewReader("ii base-files-0.143_1 Void Linux base system files\nii linux-next-full-7.3.0_7 The Linux kernel\n"))
	if err != nil || len(pkgs) != 2 || pkgs[1] != (Package{"linux-next-full", "7.3.0_7"}) {
		t.Fatalf("%v %v", pkgs, err)
	}
	if _, err := parsePackages(strings.NewReader("ii nodash desc\n")); err == nil {
		t.Fatal("accepted a pkgver without a version")
	}
}

func TestLockRoot(t *testing.T) {
	root := t.TempDir()
	mkfile(t, filepath.Join(root, "etc/shadow"), "root:$6$x$y:19000:0:::::\nsluser::19000:0:99999:7:::\n")
	if err := lockRoot(root); err != nil {
		t.Fatal(err)
	}
	if err := lockRoot(root); err != nil { // twice adds no second '!'
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(root, "etc/shadow"))
	if string(b) != "root:!$6$x$y:19000:0:::::\nsluser::19000:0:99999:7:::\n" {
		t.Fatalf("shadow = %q", b)
	}
	mkfile(t, filepath.Join(root, "etc/shadow"), "sluser::1:::::\n")
	if err := lockRoot(root); err == nil {
		t.Fatal("no error without a root line")
	}
}

func TestWriteSumAndManifest(t *testing.T) {
	dir := t.TempDir()
	iso := filepath.Join(dir, "x-1-x86_64.iso")
	mkfile(t, iso, "abc")
	if err := writeSum(iso); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(iso + ".sha256")
	if string(b) != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad  x-1-x86_64.iso\n" {
		t.Fatalf("sum = %q", b)
	}
	if err := writeManifest(filepath.Join(dir, "x-1-x86_64"), Manifest{Name: "x", Kernel: "7.3.0_7"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "x-1-x86_64.manifest.json"))
	if err != nil || !strings.Contains(string(b), `"kernel": "7.3.0_7"`) {
		t.Fatalf("manifest = %s %v", b, err)
	}
}

func TestMakeAndMoveFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "efi.img")
	if err := makeFile(p, 3<<20); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Size() != 3<<20 {
		t.Fatalf("size: %v %v", fi, err)
	}
	if err := moveFile(p, filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("source left behind")
	}
}

func TestCheckLinks(t *testing.T) {
	src, root := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	mkfile(t, filepath.Join(root, "usr/share/x.conf"), "")
	if err := os.Symlink("/usr/share/x.conf", filepath.Join(src, "etc/x.conf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("relative", filepath.Join(src, "etc/rel")); err != nil {
		t.Fatal(err)
	}
	if err := checkLinks(src, root); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/share/missing.conf", filepath.Join(src, "etc/missing.conf")); err != nil {
		t.Fatal(err)
	}
	if err := checkLinks(src, root); err == nil || !strings.Contains(err.Error(), "/etc/missing.conf -> /usr/share/missing.conf") {
		t.Fatalf("checkLinks = %v", err)
	}
}

func TestChmodAll(t *testing.T) {
	dir := t.TempDir()
	if err := chmodAll(filepath.Join(dir, "none"), 0o440); err != nil {
		t.Fatal(err)
	}
	mkfile(t, filepath.Join(dir, "live"), "x")
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := chmodAll(dir, 0o440); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "live")); fi.Mode().Perm() != 0o440 {
		t.Errorf("live: %v", fi.Mode())
	}
	if fi, _ := os.Stat(filepath.Join(dir, "sub")); fi.Mode().Perm() != 0o755 {
		t.Errorf("a directory was changed: %v", fi.Mode())
	}
}

func TestPlasmaDark(t *testing.T) {
	root := t.TempDir()
	if err := plasmaDark(root); err == nil || !strings.Contains(err.Error(), "breeze") {
		t.Fatalf("no color scheme: %v", err)
	}
	mkfile(t, filepath.Join(root, darkColors), "[ColorEffects:Disabled]\r\nColor=56,56,56\n\n[General]\nName=Breeze Dark\nName[ro]=Breeze întunecat\n\n[KDE]\ncontrast=4\n\n[Colors:Window]\nBackgroundNormal=32,35,38\n")
	mkfile(t, filepath.Join(root, "etc/gtk-4.0/settings.ini"), "mine\n")
	if err := plasmaDark(root); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(root, "etc/xdg/kdeglobals"))
	got := string(b)
	for _, want := range []string{
		"[General]\nColorScheme=BreezeDark\n",
		"LookAndFeelPackage=org.kde.breezedark.desktop\ncontrast=4\n",
		"\n[ColorEffects:Disabled]\nColor=56,56,56\n",
		"\n[Colors:Window]\nBackgroundNormal=32,35,38\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("kdeglobals lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Name=") || strings.Count(got, "[General]") != 1 || strings.Count(got, "[KDE]") != 1 {
		t.Errorf("the scheme's [General] or a second [KDE] came through:\n%s", got)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "etc/gtk-3.0/settings.ini")); string(b) != gtkDark {
		t.Errorf("gtk-3.0 = %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "etc/gtk-4.0/settings.ini")); string(b) != "mine\n" {
		t.Errorf("an overlay's settings.ini was replaced: %q", b)
	}
}

func TestWriteNoExtract(t *testing.T) {
	root := t.TempDir()
	if err := writeNoExtract(root, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, noExtractConf)); !os.IsNotExist(err) {
		t.Fatalf("a file without patterns: %v", err)
	}
	if err := writeNoExtract(root, []string{"/usr/share/man/*", "!/usr/share/man/man1/x.1"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, noExtractConf))
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, l := range strings.Split(string(data), "\n") {
		if l != "" && !strings.HasPrefix(l, "#") {
			keys = append(keys, l)
		}
	}
	if len(keys) != 2 || keys[0] != "noextract=/usr/share/man/*" || keys[1] != "noextract=!/usr/share/man/man1/x.1" {
		t.Fatalf("lines = %q", keys)
	}
}
