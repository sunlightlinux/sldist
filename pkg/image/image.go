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
	// Type is the output format: "iso" (a UEFI live medium), "oci" (a
	// container image, as an OCI archive) or "wsl" (a distribution for the
	// Windows Subsystem for Linux, as a .wsl file).
	Type    string `yaml:"type"`
	Version string `yaml:"version"`
	Arch    string `yaml:"arch"`

	// Repos are the xbps repositories the image is built from, in order:
	// xbps takes each package from the first one that has it.
	Repos []string `yaml:"repos"`
	// Packages are installed with their dependencies.
	Packages []string `yaml:"packages"`
	// NoExtract are xbps noextract patterns: files of the packages that
	// are not unpacked into the image (manuals, translations). A pattern
	// is an absolute path with shell wildcards; one starting with '!'
	// brings back what an earlier one left out. They are written to the
	// image's /etc/xbps.d, so that the packages installed in it later
	// leave out the same files.
	NoExtract []string `yaml:"noextract,omitempty"`
	// Services are slinit services to enable, as `slinitctl enable` would.
	// Not for a container, which runs no init.
	Services []string `yaml:"services,omitempty"`
	// Hostname is written to /etc/hostname; empty leaves the package's.
	// Not for a container: its runtime names it.
	Hostname string `yaml:"hostname,omitempty"`
	// Overlays are directories, relative to the image's, copied over the
	// root in order after the packages are installed: a later one wins.
	Overlays []string `yaml:"overlays,omitempty"`
	// Users are accounts created in the image, after the overlays (so that
	// an overlay's /etc/skel is what their homes start from).
	Users []User `yaml:"users,omitempty"`

	// Plasma sets up a KDE Plasma image's defaults.
	Plasma *Plasma `yaml:"plasma,omitempty"`

	ISO *ISO `yaml:"iso,omitempty"`
	OCI *OCI `yaml:"oci,omitempty"`
	WSL *WSL `yaml:"wsl,omitempty"`

	// Dir is the directory the definition was read from. Not in the file.
	Dir string `yaml:"-"`
}

// User is an account of the image: a live medium's desktop user.
type User struct {
	Name string `yaml:"name"`
	// FullName is the comment (GECOS) field.
	FullName string `yaml:"fullname,omitempty"`
	// Groups are supplementary groups; each must exist in the image.
	Groups []string `yaml:"groups,omitempty"`
	// Shell is the login shell; /bin/bash when empty.
	Shell string `yaml:"shell,omitempty"`
	// Password is "empty" (no password: anyone at the console logs in)
	// or "locked" (no password login at all). A live medium has no
	// secret to put here, so a hash is not accepted.
	Password string `yaml:"password"`
}

// Plasma is the defaults of a KDE Plasma image.
type Plasma struct {
	// Dark makes Breeze Dark the default look, for KDE and GTK programs,
	// as slinstaller does on an installed Minimal KDE system.
	Dark bool `yaml:"dark,omitempty"`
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

// OCI is the part of an "oci" image that says how its containers run.
// The image's version is its tag.
type OCI struct {
	// Repository is the image's name without a registry or tag:
	// sunlightlinux/container-base. A runtime that loads the archive
	// knows the image as <repository>:<version>.
	Repository string `yaml:"repository"`
	// Entrypoint and Cmd are what a container runs, as in a Dockerfile's
	// exec form: Cmd is the default arguments, replaced by those given to
	// `podman run`. At least one of them is set.
	Entrypoint []string `yaml:"entrypoint,omitempty"`
	Cmd        []string `yaml:"cmd,omitempty"`
	// Env is NAME=value pairs. PATH is set to the usual one when Env
	// does not set it.
	Env []string `yaml:"env,omitempty"`
	// WorkDir is the directory a container starts in; / when empty.
	WorkDir string `yaml:"workdir,omitempty"`
	// User is the account a container runs as (name or uid[:gid]); root
	// when empty.
	User string `yaml:"user,omitempty"`
	// Labels are added to the image's own (org.opencontainers.image.*:
	// title, description, version, created), and win over them.
	Labels map[string]string `yaml:"labels,omitempty"`
}

// WSL is the part of a "wsl" image that says how WSL installs and starts
// it. sldist writes /etc/wsl-distribution.conf and /etc/wsl.conf from it.
type WSL struct {
	// Name is the distribution's default name in WSL (oobe.defaultName):
	// what `wsl -d` takes and the Start menu shows.
	Name string `yaml:"name"`
	// OOBE is the program WSL runs the first time a shell is opened, as
	// root (oobe.command): it creates the user. When it is set, WSL
	// starts the distribution as uid 1000, the user it is to create.
	OOBE string `yaml:"oobe,omitempty"`
	// Boot is the command WSL runs as root each time the distribution
	// starts ([boot] command in /etc/wsl.conf).
	Boot string `yaml:"boot,omitempty"`
}

var (
	repoRE   = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$`)
	tagRE    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	envRE    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	ociUser  = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$|^[0-9]+(?::[0-9]+)?$`)
	labelKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)
	wslName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

var (
	nameRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	versionRE = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]*$`)
	labelRE   = regexp.MustCompile(`^[A-Z0-9_]{1,32}$`)
	pkgRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
	serviceRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]*$`)
	userRE    = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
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
	for _, p := range img.NoExtract {
		if !strings.HasPrefix(strings.TrimPrefix(p, "!"), "/") || strings.ContainsAny(p, "\n\r") {
			bad("noextract %q: an absolute path pattern, or '!' and one", p)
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
	for _, o := range img.Overlays {
		if o == "" || filepath.IsAbs(o) {
			bad("overlay %q: a path relative to the image's directory", o)
		}
	}
	seen := map[string]bool{}
	for i, u := range img.Users {
		if !userRE.MatchString(u.Name) || u.Name == "root" {
			bad("users[%d].name %q: a login name other than root", i, u.Name)
		}
		if seen[u.Name] {
			bad("users[%d].name %q appears twice", i, u.Name)
		}
		seen[u.Name] = true
		for _, g := range u.Groups {
			if !userRE.MatchString(g) {
				bad("users[%d].groups: %q is not a group name", i, g)
			}
		}
		if strings.ContainsAny(u.FullName, ":\n,") {
			bad("users[%d].fullname: no ':', ',' or newlines", i)
		}
		if u.Shell != "" && !filepath.IsAbs(u.Shell) {
			bad("users[%d].shell %q: an absolute path", i, u.Shell)
		}
		if u.Password != "empty" && u.Password != "locked" {
			bad("users[%d].password %q: empty or locked", i, u.Password)
		}
	}

	switch img.Type {
	case "iso":
		if img.OCI != nil {
			bad("an oci section is for type oci")
		}
		if img.WSL != nil {
			bad("a wsl section is for type wsl")
		}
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
	case "oci":
		img.validateOCI(bad)
	case "wsl":
		img.validateWSL(bad)
	default:
		bad("type %q: iso, oci or wsl", img.Type)
	}
	return errors.Join(errs...)
}

// validateOCI checks an "oci" image: its oci section, and the fields that
// mean nothing in a container.
func (img *Image) validateOCI(bad func(string, ...any)) {
	if img.ISO != nil {
		bad("an iso section is for type iso")
	}
	if len(img.Services) > 0 {
		bad("services: a container runs no init to start them")
	}
	if img.Hostname != "" {
		bad("hostname: a container's runtime names it")
	}
	if img.Plasma != nil {
		bad("plasma: not for a container")
	}
	if img.WSL != nil {
		bad("a wsl section is for type wsl")
	}
	// The version is the tag, which has a narrower syntax.
	if !tagRE.MatchString(img.Version) {
		bad("version %q: as a tag, letters, digits and _ . - only", img.Version)
	}
	o := img.OCI
	if o == nil {
		bad("type oci needs an oci section")
		return
	}
	if !repoRE.MatchString(o.Repository) || len(o.Repository) > 255 {
		bad("oci.repository %q: lower-case path components (sunlightlinux/container-base), no registry or tag", o.Repository)
	}
	if len(o.Entrypoint) == 0 && len(o.Cmd) == 0 {
		bad("oci: entrypoint or cmd is needed")
	}
	if (len(o.Entrypoint) > 0 && o.Entrypoint[0] == "") || (len(o.Entrypoint) == 0 && len(o.Cmd) > 0 && o.Cmd[0] == "") {
		bad("oci: the program to run is empty")
	}
	for i, e := range o.Env {
		if !envRE.MatchString(e) || strings.ContainsAny(e, "\x00\n") {
			bad("oci.env[%d] %q: NAME=value", i, e)
		}
	}
	if o.WorkDir != "" && !filepath.IsAbs(o.WorkDir) {
		bad("oci.workdir %q: an absolute path", o.WorkDir)
	}
	if o.User != "" && !ociUser.MatchString(o.User) {
		bad("oci.user %q: a login name, or uid[:gid]", o.User)
	}
	for k, v := range o.Labels {
		if !labelKey.MatchString(k) {
			bad("oci.labels: %q is not a label name", k)
		}
		if strings.ContainsAny(v, "\x00") {
			bad("oci.labels[%s]: no NUL", k)
		}
	}
}

// validateWSL checks a "wsl" image: its wsl section, and the fields WSL
// itself takes care of.
func (img *Image) validateWSL(bad func(string, ...any)) {
	if img.ISO != nil {
		bad("an iso section is for type iso")
	}
	if img.OCI != nil {
		bad("an oci section is for type oci")
	}
	if img.Hostname != "" {
		bad("hostname: WSL names the distribution after the Windows machine")
	}
	if img.Plasma != nil {
		bad("plasma: not for WSL")
	}
	w := img.WSL
	if w == nil {
		bad("type wsl needs a wsl section")
		return
	}
	if !wslName.MatchString(w.Name) {
		bad("wsl.name %q: letters, digits and . _ - only, at most 64", w.Name)
	}
	// Microsoft's validator expects the program in one of these two.
	if w.OOBE != "" && !strings.HasPrefix(w.OOBE, "/usr/lib/wsl/") && !strings.HasPrefix(w.OOBE, "/usr/libexec/wsl/") {
		bad("wsl.oobe %q: a program in /usr/lib/wsl or /usr/libexec/wsl", w.OOBE)
	}
	if strings.ContainsAny(w.OOBE, " \t\n=") {
		bad("wsl.oobe %q: a path, without spaces or '='", w.OOBE)
	}
	if strings.ContainsAny(w.Boot, "\n\r") {
		bad("wsl.boot: one line")
	}
}

// Ref is the name a runtime gives an "oci" image it loads:
// <repository>:<version>.
func (img *Image) Ref() string {
	if img.OCI == nil {
		return ""
	}
	return img.OCI.Repository + ":" + img.Version
}

// checkDir checks what the definition names on the disk.
func (img *Image) checkDir() error {
	for _, d := range img.OverlayDirs() {
		fi, err := os.Stat(d)
		if err != nil {
			return fmt.Errorf("overlay: %w", err)
		}
		if !fi.IsDir() {
			return fmt.Errorf("overlay %s is not a directory", d)
		}
	}
	return nil
}

// OverlayDirs are the overlays' paths, in order.
func (img *Image) OverlayDirs() []string {
	var dirs []string
	for _, o := range img.Overlays {
		dirs = append(dirs, filepath.Join(img.Dir, o))
	}
	return dirs
}

// FileStem is the output's name without its extension:
// <name>-<version>-<arch>.
func (img *Image) FileStem() string {
	return img.Name + "-" + img.Version + "-" + img.Arch
}
