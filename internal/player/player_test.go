package player

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
)

func TestKindOf(t *testing.T) {
	// Paths are joined with this system's separator, so that the test runs
	// on Linux too.
	for path, want := range map[string]Kind{
		filepath.Join("Program Files", "foobar2000", "foobar2000.exe"): Foobar2000,
		filepath.Join("Program Files", "AIMP", "AIMP.exe"):             AIMP,
		filepath.Join("portable", "AIMP5.exe"):                         AIMP,
		filepath.Join("Program Files", "VideoLAN", "VLC", "vlc.exe"):   VLC,
		filepath.Join("tools", "aimpac.exe"):                           Other,
		filepath.Join("tools", "mpv.exe"):                              Other,
	} {
		if got := KindOf(path); got != want {
			t.Errorf("KindOf(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestDetectPrefersFoobar(t *testing.T) {
	paths := standardPaths(func(k string) string {
		return map[string]string{"ProgramFiles": `C:\PF`, "ProgramFiles(x86)": `C:\PF86`, "LOCALAPPDATA": `C:\L`}[k]
	})
	installed := map[string]bool{
		filepath.Join(`C:\PF`, "VideoLAN", "VLC", "vlc.exe"):              true,
		filepath.Join(`C:\PF`, "AIMP", "AIMP.exe"):                        true,
		filepath.Join(`C:\L`, "Programs", "foobar2000", "foobar2000.exe"): true,
	}
	aimp := filepath.Join(`C:\PF`, "AIMP", "AIMP.exe")
	got := detect(append([]string{aimp}, paths...), func(p string) bool { return installed[p] })
	want := []Player{
		{Foobar2000, filepath.Join(`C:\L`, "Programs", "foobar2000", "foobar2000.exe")},
		{AIMP, aimp},
		{VLC, filepath.Join(`C:\PF`, "VideoLAN", "VLC", "vlc.exe")},
	}
	if !slices.Equal(got, want) {
		t.Errorf("detect = %v, want %v", got, want)
	}

	if p, err := resolve("vlc", got); err != nil || p != want[2] {
		t.Errorf("resolve vlc: %v %v", p, err)
	}
	if p, err := resolve("", got); err != nil || p != want[0] {
		t.Errorf("resolve auto: %v %v", p, err)
	}
	if _, err := resolve("auto", nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("resolve with nothing installed: %v", err)
	}
	if _, err := resolve("none", got); !errors.Is(err, ErrNotFound) {
		t.Errorf("resolve none: %v", err)
	}
	if _, err := resolve(`C:\no\such\player.exe`, got); err == nil {
		t.Errorf("resolve a missing path: no error")
	}
}

// A relative playlist path, as with -data ./downloads, reaches the player
// absolute: the player does not run in the daemon's folder.
func TestCommandAbsolutePath(t *testing.T) {
	cmd, err := Player{Kind: AIMP, Path: `C:\Program Files\AIMP\AIMP.exe`}.command(filepath.Join("downloads", "playlists", "queue.m3u"))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.Abs(filepath.Join("downloads", "playlists", "queue.m3u"))
	if got := cmd.Args[1:]; !slices.Equal(got, []string{"/ADD_PLAY", want}) || !filepath.IsAbs(want) {
		t.Errorf("args %q, want /ADD_PLAY %q", got, want)
	}
}

func TestArgs(t *testing.T) {
	if got := (Player{Kind: AIMP}).Args("q.m3u"); !slices.Equal(got, []string{"/ADD_PLAY", "q.m3u"}) {
		t.Errorf("aimp: %v", got)
	}
	if got := (Player{Kind: Foobar2000}).Args("q.m3u"); !slices.Equal(got, []string{"q.m3u"}) {
		t.Errorf("foobar2000: %v", got)
	}
}
