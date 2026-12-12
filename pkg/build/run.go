package build

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// runner runs the build's commands, printing each before it starts.
type runner struct {
	log io.Writer
	env []string // added to the environment of every command
}

func (r *runner) logf(format string, a ...any) {
	fmt.Fprintf(r.log, "sldist: "+format+"\n", a...)
}

// run runs a command with its output on the log.
func (r *runner) run(name string, args ...string) error {
	fmt.Fprintf(r.log, "+ %s %s\n", name, strings.Join(args, " "))
	cmd := exec.Command(name, args...)
	cmd.Stdout = r.log
	cmd.Stderr = r.log
	cmd.Env = append(os.Environ(), r.env...)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// output runs a command and returns what it printed on stdout.
func (r *runner) output(name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Stderr = r.log
	cmd.Env = append(os.Environ(), r.env...)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return out, nil
}
