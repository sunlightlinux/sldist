// Command sldist builds Sunlight Linux images from their definitions.
//
//	sldist check [image-dir...]
//	sldist build [-work dir] [-out dir] [-keys dir] [-repo url]... image-dir
//
// An image directory holds image.yaml and what it names (an overlay).
// check reads and checks definitions; with no arguments, every directory
// under ./images. build builds one; it runs as root on a Sunlight machine.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/sunlightlinux/sldist/pkg/build"
	"github.com/sunlightlinux/sldist/pkg/image"
)

// version is stamped with -ldflags "-X main.version=...".
var version = "dev"

const usage = `usage:
  sldist check [image-dir...]
  sldist build [-work dir] [-out dir] [-keys dir] [-repo url]... image-dir
  sldist version
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "check":
		return check(args[1:], stdout, stderr)
	case "build":
		return buildCmd(args[1:], stdout, stderr)
	case "version", "--version":
		fmt.Fprintln(stdout, "sldist", version)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "sldist: unknown command %q\n%s", args[0], usage)
		return 2
	}
}

func check(dirs []string, stdout, stderr io.Writer) int {
	if len(dirs) == 0 {
		found, err := imageDirs("images")
		if err != nil {
			fmt.Fprintln(stderr, "sldist:", err)
			return 1
		}
		dirs = found
	}
	rc := 0
	for _, d := range dirs {
		img, err := image.Load(d)
		if err != nil {
			fmt.Fprintln(stderr, "sldist:", err)
			rc = 1
			continue
		}
		fmt.Fprintf(stdout, "ok %s: %s %s, %d packages\n", d, img.Type, img.FileStem(), len(img.Packages))
	}
	return rc
}

// imageDirs lists the directories under dir that hold an image.yaml.
func imageDirs(dir string) ([]string, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "*", image.FileName))
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("no %s under %s", image.FileName, dir)
	}
	var dirs []string
	for _, m := range matches {
		dirs = append(dirs, filepath.Dir(m))
	}
	return dirs, nil
}

// repoList is a repeatable -repo flag.
type repoList []string

func (l *repoList) String() string     { return strings.Join(*l, ",") }
func (l *repoList) Set(v string) error { *l = append(*l, v); return nil }

func buildCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o build.Options
	var repos repoList
	fs.StringVar(&o.Work, "work", "work", "work directory: roots and the package cache")
	fs.StringVar(&o.Out, "out", "out", "output directory")
	fs.StringVar(&o.Keys, "keys", "/var/db/xbps/keys", "xbps signing keys the build trusts")
	fs.Var(&repos, "repo", "repository searched ahead of the image's (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	for _, r := range repos {
		if !strings.HasPrefix(r, "https://") && !strings.HasPrefix(r, "http://") && !filepath.IsAbs(r) {
			fmt.Fprintf(stderr, "sldist: -repo %q: an http(s) URL or an absolute path\n", r)
			return 2
		}
	}
	o.Repos = repos
	o.Log = stderr
	img, err := image.Load(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(stderr, "sldist:", err)
		return 1
	}
	path, err := build.Build(img, o)
	if err != nil {
		fmt.Fprintln(stderr, "sldist: build failed:", err)
		if errors.Is(err, os.ErrPermission) {
			fmt.Fprintln(stderr, "sldist: (the build runs as root)")
		}
		return 1
	}
	fmt.Fprintln(stdout, path)
	return 0
}
