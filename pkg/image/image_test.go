package image

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const good = `name: live-minimal
description: A console live medium that installs Sunlight
type: iso
version: "2026.12.0"
arch: x86_64
repos:
  - https://repo-default.ionutnechita.ro/current
  - https://repo-default.voidlinux.org/current
packages: [sunlight-base, slinstaller, dracut]
services: [sshd]
hostname: sunlight-live
users:
  - name: live
    groups: [wheel, audio]
    password: empty
iso:
  label: SUNLIGHT
  cmdline: fbcon=nodefer
  entries:
    - title: Install Sunlight Linux  [VGA console]
      console: vga
      args: sldist.installer=tty1
    - title: Install Sunlight Linux  [serial console]
      console: serial
      args: sldist.installer=ttyS0
`

func TestParseGood(t *testing.T) {
	img, err := Parse(strings.NewReader(good))
	if err != nil {
		t.Fatal(err)
	}
	if img.Version != "2026.12.0" || len(img.ISO.Entries) != 2 || img.ISO.Entries[1].Console != "serial" {
		t.Fatalf("decoded wrong: %+v", img)
	}
	if got := img.FileStem(); got != "live-minimal-2026.12.0-x86_64" {
		t.Fatalf("FileStem = %q", got)
	}
}

func TestParseRefuses(t *testing.T) {
	cases := []struct {
		name, old, new, want string
	}{
		{"unknown key", "hostname: sunlight-live", "hostnam: sunlight-live", "field hostnam not found"},
		{"bad name", "name: live-minimal", "name: Live_Minimal", "name"},
		{"no description", "description: A console live medium that installs Sunlight", "description: \"  \"", "description is empty"},
		{"float version", `version: "2026.12.0"`, "version: 2026.12", ""}, // a bare 2026.12 is still the string "2026.12"
		{"bad arch", "arch: x86_64", "arch: aarch64", "only x86_64"},
		{"relative repo", "  - https://repo-default.voidlinux.org/current", "  - repo/current", "absolute path"},
		{"bad package", "packages: [sunlight-base, slinstaller, dracut]", "packages: [sunlight-base, \"rm -rf\"]", "not a package name"},
		{"no packages", "packages: [sunlight-base, slinstaller, dracut]", "packages: []", "packages is empty"},
		{"duplicate user", "    password: empty\n", "    password: empty\n  - name: live\n    password: locked\n", "appears twice"},
		{"bad service", "services: [sshd]", "services: [../sshd]", "not a service name"},
		{"absolute overlay", "hostname: sunlight-live", "hostname: sunlight-live\noverlays: [/etc]", "relative to the image"},
		{"old overlay key", "hostname: sunlight-live", "hostname: sunlight-live\noverlay: x", "field overlay not found"},
		{"root user", "  - name: live", "  - name: root", "other than root"},
		{"bad user", "  - name: live", "  - name: Live", "other than root"},
		{"bad group", "groups: [wheel, audio]", "groups: [wheel, \"a b\"]", "not a group name"},
		{"password hash", "password: empty", "password: $6$x$y", "empty or locked"},
		{"no password", "    password: empty\n", "", "empty or locked"},
		{"relative shell", "password: empty", "password: empty\n    shell: bash", "an absolute path"},
		{"colon in fullname", "password: empty", "password: empty\n    fullname: \"a:b\"", "fullname"},
		{"bad type", "type: iso", "type: qcow2", "iso, oci or wsl"},
		{"oci section in an iso", "iso:\n", "oci: {repository: x, cmd: [sh]}\niso:\n", "an oci section is for type oci"},
		{"bad label", "label: SUNLIGHT", "label: sunlight live", "iso.label"},
		{"bad console", "console: vga", "console: hdmi", "vga or serial"},
		{"quote in title", "title: Install Sunlight Linux  [VGA console]", "title: 'say \"hi\"'", "no quotes"},
		{"semicolon in args", "args: sldist.installer=tty1", "args: \"a; reboot\"", "no newlines or ';'"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(good, c.old) {
				t.Fatalf("test is stale: %q not in the good file", c.old)
			}
			_, err := Parse(strings.NewReader(strings.Replace(good, c.old, c.new, 1)))
			if c.want == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want one containing %q", err, c.want)
			}
		})
	}
}

func TestParseTwoDocuments(t *testing.T) {
	if _, err := Parse(strings.NewReader(good + "---\nname: x\n")); err == nil {
		t.Fatal("a second document was accepted")
	}
	if _, err := Parse(strings.NewReader("")); err == nil {
		t.Fatal("an empty file was accepted")
	}
}

const goodOCI = `name: container-base
description: A minimal Sunlight container
type: oci
version: "2026.12.0"
arch: x86_64
repos:
  - https://repo-default.ionutnechita.ro/current
packages: [base-files, coreutils, bash, xbps]
overlays: [../../overlays/container]
users:
  - name: app
    password: locked
oci:
  repository: sunlightlinux/container-base
  cmd: [/bin/bash]
  env: [LANG=C.UTF-8]
  workdir: /root
  labels:
    org.opencontainers.image.source: https://github.com/sunlightlinux/sldist
`

func TestParseOCI(t *testing.T) {
	img, err := Parse(strings.NewReader(goodOCI))
	if err != nil {
		t.Fatal(err)
	}
	if img.Ref() != "sunlightlinux/container-base:2026.12.0" {
		t.Fatalf("ref = %q", img.Ref())
	}
	if img.FileStem() != "container-base-2026.12.0-x86_64" {
		t.Fatalf("stem = %q", img.FileStem())
	}
}

func TestParseOCIRefuses(t *testing.T) {
	cases := []struct {
		name, old, new, want string
	}{
		{"no oci section", "oci:\n  repository: sunlightlinux/container-base\n  cmd: [/bin/bash]\n  env: [LANG=C.UTF-8]\n  workdir: /root\n  labels:\n    org.opencontainers.image.source: https://github.com/sunlightlinux/sldist\n", "", "needs an oci section"},
		{"services", "packages:", "services: [sshd]\npackages:", "runs no init"},
		{"hostname", "packages:", "hostname: box\npackages:", "runtime names it"},
		{"plasma", "packages:", "plasma: {dark: true}\npackages:", "not for a container"},
		{"iso section", "oci:", "iso: {label: X, entries: [{title: a, console: vga}]}\noci:", "an iso section is for type iso"},
		{"plus in the tag", `version: "2026.12.0"`, `version: "2026.12.0+1"`, "as a tag"},
		{"registry in repository", "repository: sunlightlinux/container-base", "repository: ghcr.io:443/sunlightlinux/x", "no registry or tag"},
		{"tag in repository", "repository: sunlightlinux/container-base", "repository: sunlightlinux/x:1", "no registry or tag"},
		{"upper case repository", "repository: sunlightlinux/container-base", "repository: Sunlight/x", "no registry or tag"},
		{"nothing to run", "  cmd: [/bin/bash]\n", "", "entrypoint or cmd"},
		{"empty program", "cmd: [/bin/bash]", "cmd: [\"\", x]", "program to run is empty"},
		{"bad env", "env: [LANG=C.UTF-8]", "env: [LANG]", "NAME=value"},
		{"relative workdir", "workdir: /root", "workdir: root", "absolute path"},
		{"bad user", "  workdir: /root", "  workdir: /root\n  user: \"a b\"", "uid[:gid]"},
		{"bad label", "org.opencontainers.image.source:", "\"a label\":", "not a label name"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(goodOCI, c.old) {
				t.Fatalf("test is stale: %q not in the good file", c.old)
			}
			_, err := Parse(strings.NewReader(strings.Replace(goodOCI, c.old, c.new, 1)))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want one containing %q", err, c.want)
			}
		})
	}
	// uid:gid is a user too.
	if _, err := Parse(strings.NewReader(strings.Replace(goodOCI, "  workdir: /root", "  workdir: /root\n  user: \"1000:1000\"", 1))); err != nil {
		t.Fatalf("user 1000:1000 refused: %v", err)
	}
}

func TestParseISOSectionMissing(t *testing.T) {
	cut := good[:strings.Index(good, "iso:")]
	if _, err := Parse(strings.NewReader(cut)); err == nil || !strings.Contains(err.Error(), "needs an iso section") {
		t.Fatalf("error = %v", err)
	}
}

func TestLoadOverlay(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) {
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(good + "overlays: [overlay, ../shared]\n")
	if _, err := Load(dir); err == nil {
		t.Fatal("a missing overlay was accepted")
	}
	if err := os.Mkdir(filepath.Join(dir, "overlay"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("a missing second overlay was accepted")
	}
	shared := filepath.Join(filepath.Dir(dir), "shared")
	if err := os.WriteFile(shared, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("an overlay that is a file: %v", err)
	}
	os.Remove(shared)
	if err := os.Mkdir(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(shared) })
	img, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if d := img.OverlayDirs(); len(d) != 2 || d[0] != filepath.Join(dir, "overlay") || d[1] != shared {
		t.Fatalf("OverlayDirs = %q", d)
	}
	write(good)
	img, err = Load(dir)
	if err != nil || len(img.OverlayDirs()) != 0 {
		t.Fatalf("no overlay: %v %q", err, img.OverlayDirs())
	}
}

// The images shipped in this repository must load.
func TestShippedImages(t *testing.T) {
	dirs, err := filepath.Glob("../../images/*")
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no images found: %v", err)
	}
	for _, d := range dirs {
		if _, err := Load(d); err != nil {
			t.Error(err)
		}
	}
}

const goodWSL = `name: wsl-base
description: Sunlight Linux for WSL
type: wsl
version: "2026.12.0"
arch: x86_64
repos: [https://repo-default.voidlinux.org/current]
packages: [base-files, slinit]
services: [sshd]
wsl:
  name: SunlightLinux
  oobe: /usr/libexec/wsl/oobe
  boot: /usr/libexec/sldist/wsl-boot
`

func TestParseWSL(t *testing.T) {
	img, err := Parse(strings.NewReader(goodWSL))
	if err != nil {
		t.Fatal(err)
	}
	if img.WSL == nil || img.WSL.Name != "SunlightLinux" || img.WSL.OOBE != "/usr/libexec/wsl/oobe" || img.WSL.Boot != "/usr/libexec/sldist/wsl-boot" {
		t.Fatalf("wsl = %+v", img.WSL)
	}
	// Only the name is needed.
	bare := goodWSL[:strings.Index(goodWSL, "  oobe:")]
	if _, err := Parse(strings.NewReader(bare)); err != nil {
		t.Fatalf("a wsl section with a name only: %v", err)
	}
	if _, err := Parse(strings.NewReader(strings.Replace(goodWSL, "/usr/libexec/wsl/oobe", "/usr/lib/wsl/oobe", 1))); err != nil {
		t.Fatalf("oobe in /usr/lib/wsl: %v", err)
	}
}

func TestParseWSLRefuses(t *testing.T) {
	cases := []struct {
		name, old, new, want string
	}{
		{"no wsl section", "wsl:\n  name: SunlightLinux\n  oobe: /usr/libexec/wsl/oobe\n  boot: /usr/libexec/sldist/wsl-boot\n", "", "needs a wsl section"},
		{"no name", "  name: SunlightLinux\n", "", "wsl.name"},
		{"space in name", "name: SunlightLinux", "name: Sunlight Linux", "wsl.name"},
		{"hostname", "packages:", "hostname: box\npackages:", "Windows machine"},
		{"plasma", "packages:", "plasma: {dark: true}\npackages:", "not for WSL"},
		{"oci section", "wsl:", "oci: {repository: a/b, cmd: [x]}\nwsl:", "an oci section is for type oci"},
		{"iso section", "wsl:", "iso: {label: X, entries: [{title: a, console: vga}]}\nwsl:", "an iso section is for type iso"},
		{"oobe elsewhere", "oobe: /usr/libexec/wsl/oobe", "oobe: /usr/bin/oobe", "/usr/lib/wsl or /usr/libexec/wsl"},
		{"oobe with an argument", "oobe: /usr/libexec/wsl/oobe", "oobe: /usr/libexec/wsl/oobe --x", "without spaces"},
		{"two-line boot", "boot: /usr/libexec/sldist/wsl-boot", "boot: \"a\\nb\"", "one line"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(goodWSL, c.old) {
				t.Fatalf("test is stale: %q not in the good file", c.old)
			}
			_, err := Parse(strings.NewReader(strings.Replace(goodWSL, c.old, c.new, 1)))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want one containing %q", err, c.want)
			}
		})
	}
	// A wsl section on another type.
	if _, err := Parse(strings.NewReader(strings.Replace(goodOCI, "oci:", "wsl: {name: x}\noci:", 1))); err == nil || !strings.Contains(err.Error(), "a wsl section is for type wsl") {
		t.Fatalf("wsl section on oci: %v", err)
	}
	if _, err := Parse(strings.NewReader(strings.Replace(good, "iso:", "wsl: {name: x}\niso:", 1))); err == nil || !strings.Contains(err.Error(), "a wsl section is for type wsl") {
		t.Fatalf("wsl section on iso: %v", err)
	}
}

func TestParseNoExtract(t *testing.T) {
	ok := strings.Replace(goodOCI, "packages:", "noextract: [/usr/share/man/*, \"!/usr/share/man/man1/x.1\"]\npackages:", 1)
	img, err := Parse(strings.NewReader(ok))
	if err != nil {
		t.Fatal(err)
	}
	if len(img.NoExtract) != 2 || img.NoExtract[1] != "!/usr/share/man/man1/x.1" {
		t.Fatalf("noextract = %q", img.NoExtract)
	}
	for _, bad := range []string{"usr/share/man/*", "\"!usr/share\"", "\"/a\\nnoextract=/usr/bin/*\""} {
		y := strings.Replace(goodOCI, "packages:", "noextract: ["+bad+"]\npackages:", 1)
		if _, err := Parse(strings.NewReader(y)); err == nil || !strings.Contains(err.Error(), "noextract") {
			t.Errorf("noextract %s: %v", bad, err)
		}
	}
}
