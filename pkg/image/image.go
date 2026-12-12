// Package image reads and checks an image definition: images/<name>/image.yaml.
//
// The file is decoded strictly: a key this package does not know is an
// error, not something ignored, so a typo cannot silently drop a setting.
// Every field has a fixed Go type, so "version: 2026.10" stays the string
// it was written as instead of becoming a float.
package image

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// FileName is the definition's name inside an image's directory.
const FileName = "image.yaml"

// Image is one image.yaml.
type Image struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	// Type is the output format. Only "iso" exists so far.
	Type    string `yaml:"type"`
	Version string `yaml:"version"`
	Arch    string `yaml:"arch"`

	// Repos are the xbps repositories the image is built from, in order:
	// xbps takes each package from the first one that has it.
	Repos []string `yaml:"repos"`
	// Packages are installed with their dependencies.
	Packages []string `yaml:"packages"`
	// Services are slinit services to enable, as `slinitctl enable` would.
	Services []string `yaml:"services,omitempty"`
	// Hostname is written to /etc/hostname; empty leaves the package's.
	Hostname string `yaml:"hostname,omitempty"`
	// Overlay is a directory, relative to the image's, copied over the
	// root after the packages are installed. Empty means none.
	Overlay string `yaml:"overlay,omitempty"`

	ISO *ISO `yaml:"iso,omitempty"`

	// Dir is the directory the definition was read from. Not in the file.
	Dir string `yaml:"-"`
}

// ISO is the part of an "iso" image that says how it boots.
type ISO struct {
	// Label is the ISO 9660 volume label; the live initramfs finds its
	// root by it.
	Label string `yaml:"label"`
	// Cmdline is added to every boot entry's kernel command line.
	Cmdline string  `yaml:"cmdline,omitempty"`
	Entries []Entry `yaml:"entries"`
}

// Entry is one GRUB menu entry. The first is the default.
type Entry struct {
	Title string `yaml:"title"`
	// Console is "vga" or "serial": the one /dev/console becomes.
	Console string `yaml:"console"`
	// Args are added to this entry's kernel command line.
	Args string `yaml:"args,omitempty"`
}

var (
	nameRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	versionRE = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]*$`)
	labelRE   = regexp.MustCompile(`^[A-Z0-9_]{1,32}$`)
	pkgRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
	serviceRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]*$`)
)

// Load reads dir/image.yaml and checks it.
func Load(dir string) (*Image, error) {
	f, err := os.Open(filepath.Join(dir, FileName))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := Parse(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, FileName), err)
	}
	img.Dir = dir
	if err := img.checkDir(); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, FileName), err)
	}
	return img, nil
}

// Parse decodes and checks one definition. It does not look at the disk.
func Parse(r io.Reader) (*Image, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var img Image
	if err := dec.Decode(&img); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("empty file")
		}
		return nil, err
	}
	// A second document in the same file would be ignored: refuse it.
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("more than one YAML document")
	}
	if err := img.Validate(); err != nil {
		return nil, err
	}
	return &img, nil
}

// Validate checks the fields, and reports every problem it finds.
func (img *Image) Validate() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if !nameRE.MatchString(img.Name) {
		bad("name %q: lower-case letters, digits and '-' only", img.Name)
	}
	if strings.TrimSpace(img.Description) == "" {
		bad("description is empty")
	}
	if !versionRE.MatchString(img.Version) {
		bad("version %q: letters, digits and . _ + - only", img.Version)
	}
	if img.Arch != "x86_64" {
		bad("arch %q: only x86_64 is built", img.Arch)
	}
	if len(img.Repos) == 0 {
		bad("repos is empty")
	}
	for _, r := range img.Repos {
		if !strings.HasPrefix(r, "https://") && !strings.HasPrefix(r, "http://") && !filepath.IsAbs(r) {
			bad("repo %q: an http(s) URL or an absolute path", r)
		}
	}
	if len(img.Packages) == 0 {
		bad("packages is empty")
	}
	for _, p := range img.Packages {
		if !pkgRE.MatchString(p) {
			bad("package %q is not a package name", p)
		}
	}
	for _, s := range img.Services {
		if !serviceRE.MatchString(s) {
			bad("service %q is not a service name", s)
		}
	}
	if img.Hostname != "" && !nameRE.MatchString(img.Hostname) {
		bad("hostname %q: lower-case letters, digits and '-' only", img.Hostname)
	}
	if img.Overlay != "" && (filepath.IsAbs(img.Overlay) || strings.HasPrefix(filepath.Clean(img.Overlay), "..")) {
		bad("overlay %q: a directory inside the image's", img.Overlay)
	}

	switch img.Type {
	case "iso":
		if img.ISO == nil {
			bad("type iso needs an iso section")
			break
		}
		if !labelRE.MatchString(img.ISO.Label) {
			bad("iso.label %q: 1 to 32 of A-Z, 0-9 and _", img.ISO.Label)
		}
		if len(img.ISO.Entries) == 0 {
			bad("iso.entries is empty")
		}
		for i, e := range img.ISO.Entries {
			if strings.TrimSpace(e.Title) == "" || strings.ContainsAny(e.Title, "\"\n\\$") {
				bad("iso.entries[%d].title %q: not empty, no quotes, backslashes, $ or newlines", i, e.Title)
			}
			if e.Console != "vga" && e.Console != "serial" {
				bad("iso.entries[%d].console %q: vga or serial", i, e.Console)
			}
			if strings.ContainsAny(e.Args, "\n;") {
				bad("iso.entries[%d].args: no newlines or ';'", i)
			}
		}
		if strings.ContainsAny(img.ISO.Cmdline, "\n;") {
			bad("iso.cmdline: no newlines or ';'")
		}
	default:
		bad("type %q: only iso is built so far", img.Type)
	}
	return errors.Join(errs...)
}

// checkDir checks what the definition names inside its directory.
func (img *Image) checkDir() error {
	if img.Overlay == "" {
		return nil
	}
	fi, err := os.Stat(img.OverlayDir())
	if err != nil {
		return fmt.Errorf("overlay: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("overlay %s is not a directory", img.OverlayDir())
	}
	return nil
}

// OverlayDir is the overlay's path, or "" when the image has none.
func (img *Image) OverlayDir() string {
	if img.Overlay == "" {
		return ""
	}
	return filepath.Join(img.Dir, img.Overlay)
}

// FileStem is the output's name without its extension:
// <name>-<version>-<arch>.
func (img *Image) FileStem() string {
	return img.Name + "-" + img.Version + "-" + img.Arch
}
