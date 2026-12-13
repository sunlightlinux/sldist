package build

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// mounts are the bind mounts made for one chroot, undone in reverse.
type mounts struct {
	points []string
}

// bind mounts src on dst (created if missing), read-only when ro.
func (m *mounts) bind(src, dst string, ro bool) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	if err := syscall.Mount(src, dst, "", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
		return fmt.Errorf("bind %s on %s: %w", src, dst, err)
	}
	m.points = append(m.points, dst)
	// A mount made here must not show up in the host's own copies of src.
	if err := syscall.Mount("", dst, "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make %s private: %w", dst, err)
	}
	if ro {
		if err := syscall.Mount("", dst, "", syscall.MS_BIND|syscall.MS_REMOUNT|syscall.MS_RDONLY, ""); err != nil {
			return fmt.Errorf("make %s read-only: %w", dst, err)
		}
	}
	return nil
}

// chrootFS binds /dev, /proc and /sys into root, which the tools a
// chroot runs expect to find.
func (m *mounts) chrootFS(root string) error {
	for _, d := range []string{"/dev", "/proc", "/sys"} {
		if err := m.bind(d, filepath.Join(root, d), false); err != nil {
			return err
		}
	}
	return nil
}

// release detaches every mount, last first. Detaching (MNT_DETACH) cannot
// be refused by a process still holding a file there.
func (m *mounts) release() error {
	var first error
	for i := len(m.points) - 1; i >= 0; i-- {
		if err := syscall.Unmount(m.points[i], syscall.MNT_DETACH); err != nil && first == nil {
			first = fmt.Errorf("unmount %s: %w", m.points[i], err)
		}
	}
	m.points = nil
	return first
}

// removeAll deletes dir, after making sure nothing is mounted under it: a
// bind mount of /dev left behind by a failed build would otherwise be
// emptied along with the work directory.
func removeAll(dir string) error {
	if err := noMounts(dir); err != nil {
		return fmt.Errorf("refusing to delete %s: %w", dir, err)
	}
	return os.RemoveAll(dir)
}

// noMounts fails when something is mounted on dir or under it.
func noMounts(dir string) error {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	points, err := mountPoints(f)
	f.Close()
	if err != nil {
		return err
	}
	if p := under(points, dir); p != "" {
		return fmt.Errorf("%s is mounted under %s", p, dir)
	}
	return nil
}

// mountPoints reads the mount points of a mountinfo file.
func mountPoints(r io.Reader) ([]string, error) {
	var points []string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 5 {
			continue
		}
		points = append(points, unescape(f[4]))
	}
	return points, sc.Err()
}

// unescape undoes mountinfo's octal escapes (\040 for a space).
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// under returns the first of points that is dir or inside it, or "".
func under(points []string, dir string) string {
	dir = filepath.Clean(dir)
	for _, p := range points {
		p = filepath.Clean(p)
		if p == dir || strings.HasPrefix(p, dir+"/") {
			return p
		}
	}
	return ""
}
