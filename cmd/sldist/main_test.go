package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestRunCommands(t *testing.T) {
	for _, c := range []struct {
		args       []string
		rc         int
		out, error string
	}{
		{nil, 2, "", "usage:"},
		{[]string{"nosuch"}, 2, "", `unknown command "nosuch"`},
		{[]string{"version"}, 0, "sldist dev", ""},
		{[]string{"help"}, 0, "usage:", ""},
		{[]string{"check", "../../images/live-minimal"}, 0, "ok ../../images/live-minimal: iso live-minimal-", ""},
		{[]string{"check", "/nonexistent"}, 1, "", "image.yaml"},
		{[]string{"build"}, 2, "", "usage:"},
		{[]string{"build", "-repo", "relative/repo", "../../images/live-minimal"}, 2, "", "an http(s) URL or an absolute path"},
	} {
		var out, errb bytes.Buffer
		rc := run(c.args, &out, &errb)
		if rc != c.rc || !strings.Contains(out.String(), c.out) || !strings.Contains(errb.String(), c.error) {
			t.Errorf("%q: rc %d, out %q, err %q", c.args, rc, out.String(), errb.String())
		}
	}
}

func TestCheckDefaultDir(t *testing.T) {
	wd, _ := os.Getwd()
	t.Cleanup(func() { os.Chdir(wd) })
	if err := os.Chdir("../.."); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if rc := run([]string{"check"}, &out, &errb); rc != 0 || !strings.Contains(out.String(), "ok images/live-minimal") {
		t.Fatalf("rc %d, out %q, err %q", rc, out.String(), errb.String())
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"check"}, &out, &errb); rc != 1 {
		t.Fatalf("no images: rc %d", rc)
	}
}
