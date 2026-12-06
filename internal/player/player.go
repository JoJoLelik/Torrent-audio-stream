// Package player finds a desktop audio player and hands it a playlist file.
//
// A playlist is given as a local .m3u file, not as a URL: AIMP plays a
// playlist URL as one radio stream, the first track only, and expands the
// same playlist into tracks when it is a file.
package player

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type Kind string

const (
	Foobar2000 Kind = "foobar2000"
	AIMP       Kind = "aimp"
	VLC        Kind = "vlc"
	Other      Kind = "other" // any program that opens a playlist given as its argument
)

// Preference order when several are installed: players with a DSP chain
// first, VLC last.
var kinds = []Kind{Foobar2000, AIMP, VLC}

type Player struct {
	Kind Kind   `json:"kind"`
	Path string `json:"path"`
}

var ErrNotFound = errors.New("no player found")

// Resolve turns the -player setting into a player: "auto" (or empty) picks
// the first installed of foobar2000, AIMP, VLC; a kind picks that one; a path
// to an executable is used as is. "none" means no player, ErrNotFound.
func Resolve(spec string) (Player, error) {
	return resolve(spec, Detect())
}

func resolve(spec string, found []Player) (Player, error) {
	switch s := strings.ToLower(strings.TrimSpace(spec)); s {
	case "none", "off":
		return Player{}, ErrNotFound
	case "", "auto":
		if len(found) == 0 {
			return Player{}, ErrNotFound
		}
		return found[0], nil
	case string(Foobar2000), string(AIMP), string(VLC):
		for _, p := range found {
			if p.Kind == Kind(s) {
				return p, nil
			}
		}
		return Player{}, fmt.Errorf("%w: %s is not installed where it is looked for; give the path to its .exe", ErrNotFound, s)
	}
	if _, err := os.Stat(spec); err != nil {
		return Player{}, fmt.Errorf("player %q: %w", spec, err)
	}
	return Player{Kind: KindOf(spec), Path: spec}, nil
}

// KindOf tells the player by its executable's name.
func KindOf(path string) Kind {
	name := strings.ToLower(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
	switch {
	case name == "foobar2000":
		return Foobar2000
	case name == "aimp" || strings.HasPrefix(name, "aimp") && strings.Trim(name[4:], "0123456789") == "":
		return AIMP
	case name == "vlc":
		return VLC
	}
	return Other
}

// Args are the command-line arguments that make the player play the
// playlist file.
//
//   - foobar2000: the file alone; foobar2000 then does its default action
//     for opened files (Preferences → Shell Integration), play by default;
//   - AIMP: /ADD_PLAY adds the playlist's tracks and plays the first;
//   - VLC and others: the file alone.
func (p Player) Args(playlist string) []string {
	if p.Kind == AIMP {
		return []string{"/ADD_PLAY", playlist}
	}
	return []string{playlist}
}

// Open starts the player on the playlist file and does not wait for it. A
// running AIMP or foobar2000 passes the request to its open window and exits.
func (p Player) Open(playlist string) error {
	cmd, err := p.command(playlist)
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", p.Path, err)
	}
	go func() { _ = cmd.Wait() }() // only to reap it
	return nil
}

// command is the player's command line for the playlist. The path is made
// absolute: the player runs in its own folder, and a running AIMP resolves a
// relative path against its own, "The system cannot find the path specified".
func (p Player) command(playlist string) (*exec.Cmd, error) {
	abs, err := filepath.Abs(playlist)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(p.Path, p.Args(abs)...) //nolint:gosec,noctx // the player the user chose; it outlives the request
	cmd.Dir = filepath.Dir(p.Path)
	return cmd, nil
}

// Detect returns the installed players in preference order, at most one of
// each kind.
func Detect() []Player {
	return detect(append(registryPaths(), standardPaths(os.Getenv)...), fileExists)
}

func detect(paths []string, exists func(string) bool) []Player {
	byKind := map[Kind]string{}
	for _, p := range paths {
		k := KindOf(p)
		if k == Other || byKind[k] != "" || !exists(p) {
			continue
		}
		byKind[k] = p
	}
	var out []Player
	for _, k := range kinds {
		if p := byKind[k]; p != "" {
			out = append(out, Player{Kind: k, Path: p})
		}
	}
	return out
}

// standardPaths are where the installers put the players by default.
func standardPaths(getenv func(string) string) []string {
	var roots []string
	for _, v := range []string{"ProgramFiles", "ProgramW6432", "ProgramFiles(x86)"} {
		if d := getenv(v); d != "" {
			roots = append(roots, d)
		}
	}
	if d := getenv("LOCALAPPDATA"); d != "" {
		roots = append(roots, filepath.Join(d, "Programs"))
	}
	// macOS: the executable inside the application bundle.
	out := []string{"/Applications/VLC.app/Contents/MacOS/VLC"}
	for _, r := range roots {
		out = append(out,
			filepath.Join(r, "foobar2000", "foobar2000.exe"),
			filepath.Join(r, "AIMP", "AIMP.exe"),
			filepath.Join(r, "AIMP5", "AIMP.exe"),
			filepath.Join(r, "AIMP4", "AIMP.exe"),
			filepath.Join(r, "VideoLAN", "VLC", "vlc.exe"),
		)
	}
	return out
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
