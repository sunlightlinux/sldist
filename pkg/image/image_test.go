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
		{"bad type", "type: iso", "type: oci", "only iso"},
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
