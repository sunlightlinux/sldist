package build

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// The dark default look, as slinstaller sets it on an installed Minimal
// KDE system (its pkg/controller/desktop.go), so that the live medium
// looks like what it installs.

// darkColors is the color scheme the dark default is made from, as the
// image's breeze package ships it.
const darkColors = "usr/share/color-schemes/BreezeDark.colors"

// darkHead is the part of the system kdeglobals that names the dark look:
// Breeze Dark's look-and-feel package, its color scheme and its icons.
const darkHead = `# Written by sldist: Plasma's default look is Breeze Dark. A user's own
# choice (System Settings > Colors & Themes) is written to
# ~/.config/kdeglobals and wins over this file.
[General]
ColorScheme=BreezeDark

[Icons]
Theme=breeze-dark

[KDE]
LookAndFeelPackage=org.kde.breezedark.desktop
`

// gtkDark asks GTK programs for their dark variant.
const gtkDark = `# Written by sldist: GTK programs follow Plasma's dark default.
[Settings]
gtk-application-prefer-dark-theme=true
`

// darkKdeglobals is the system kdeglobals for a dark default: darkHead,
// then every group of the color scheme but its [General] (its name, in
// every language), and its [KDE] keys moved under darkHead's [KDE]. The
// scheme's name alone is not enough: KDE programs read the colors from the
// [Colors:*] groups, and with none they draw their light built-in colors
// under a dark window frame.
func darkKdeglobals(scheme []byte) []byte {
	var kde, rest strings.Builder
	group := ""
	for _, line := range strings.Split(string(scheme), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, "[") {
			group = line
			if group != "[General]" && group != "[KDE]" {
				rest.WriteString("\n" + line + "\n")
			}
			continue
		}
		switch {
		case strings.TrimSpace(line) == "", group == "[General]", group == "":
		case group == "[KDE]":
			kde.WriteString(line + "\n")
		default:
			rest.WriteString(line + "\n")
		}
	}
	return []byte(darkHead + kde.String() + rest.String())
}

// plasmaDark writes the dark default into root: kdeglobals in /etc/xdg
// (the system layer of KDE's configuration) and GTK's settings.ini. A
// file already there, from an overlay, is kept. The color scheme must be
// in the image: an image asking for the dark look without breeze is a
// mistake, not something to skip.
func plasmaDark(root string) error {
	scheme, err := os.ReadFile(filepath.Join(root, darkColors))
	if err != nil {
		return fmt.Errorf("plasma dark: %w (is breeze in the packages?)", err)
	}
	files := []struct {
		rel  string
		data []byte
	}{
		{"etc/xdg/kdeglobals", darkKdeglobals(scheme)},
		{"etc/gtk-3.0/settings.ini", []byte(gtkDark)},
		{"etc/gtk-4.0/settings.ini", []byte(gtkDark)},
	}
	for _, f := range files {
		path := filepath.Join(root, f.rel)
		if _, err := os.Lstat(path); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("plasma dark: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, f.data, 0o644); err != nil {
			return err
		}
	}
	return nil
}
