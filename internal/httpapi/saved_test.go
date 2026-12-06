package httpapi

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"torrent-audio-stream/internal/domain"
)

// fakeSaved is a backend with saved playlists.
type fakeSaved struct {
	*fakeBackend
	lists []domain.Playlist
}

func (f *fakeSaved) Playlists() []domain.Playlist           { return f.lists }
func (f *fakeSaved) PlaylistFile(string) (string, error)    { return "", nil }
func (f *fakeSaved) CreatePlaylist(string) error            { return nil }
func (f *fakeSaved) RenamePlaylist(string, string) error    { return nil }
func (f *fakeSaved) DeletePlaylist(string) error            { return nil }
func (f *fakeSaved) OrderPlaylist(string, []string) error   { return nil }
func (f *fakeSaved) PlaylistPlayed(string)                  {}
func (f *fakeSaved) RemoveTrack(string, string) error       { return nil }
func (f *fakeSaved) MoveTrack(string, string, string) error { return nil }
func (f *fakeSaved) FixPlaylist(string) error               { return nil }
func (f *fakeSaved) AddTrack(string, string, int, int) (domain.SavedTrack, error) {
	return domain.SavedTrack{}, nil
}

// A saved playlist plays from another device: its saved songs by links,
// each file served from the saved folder, nothing from outside it.
func TestSavedOverNetwork(t *testing.T) {
	dir := t.TempDir()
	saved := filepath.Join(dir, "saved")
	song := filepath.Join(saved, "Rock", "Grey Harbor", "2026 - Tides", "01 - Rain & Salt.flac")
	if err := os.MkdirAll(filepath.Dir(song), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(song, []byte("fLaC0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := &fakeSaved{fakeBackend: newFake(), lists: []domain.Playlist{{Name: "Road Trip", Tracks: []domain.SavedTrack{
		{Title: "Rain & Salt", Artist: "Grey Harbor", State: domain.TrackSaved, Path: "Rock/Grey Harbor/2026 - Tides/01 - Rain & Salt.flac"},
		{Title: "Not yet", State: domain.TrackSaving},
	}}}}
	h := New(Config{SavedDir: saved}, b)

	// .m3u, not .m3u8: players with HLS take an .m3u8 URL for one stream and
	// play only the first song. The BOM keeps non-Latin titles readable.
	rec := remote(t, h, "GET", "/p/s/Road%20Trip.m3u")
	link := "http://192.0.2.10:8080/s/Rock/Grey%20Harbor/2026%20-%20Tides/01%20-%20Rain%20&%20Salt.flac"
	if !strings.HasPrefix(rec.Body.String(), "\uFEFF#EXTM3U\n") {
		t.Errorf("no BOM: %q", rec.Body.String()[:min(10, rec.Body.Len())])
	}
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), link) || strings.Count(rec.Body.String(), "#EXTINF") != 1 ||
		!strings.Contains(rec.Body.String(), "#EXTINF:-1,Grey Harbor - Rain & Salt") {
		t.Fatalf("playlist: %d\n%s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "audio/x-mpegurl") {
		t.Errorf("playlist type %q", ct)
	}
	// With no length AIMP on Android plays the playlist as a radio stream.
	if cl := rec.Header().Get("Content-Length"); cl != strconv.Itoa(rec.Body.Len()) {
		t.Errorf("playlist length %q, body %d", cl, rec.Body.Len())
	}
	if rec := remote(t, h, "GET", "/p/s/Nowhere.m3u8"); rec.Code != 404 {
		t.Errorf("no such playlist: %d", rec.Code)
	}

	path := strings.TrimPrefix(link, "http://192.0.2.10:8080")
	if rec := remote(t, h, "GET", path); rec.Code != 200 || rec.Body.String() != "fLaC0123456789" || rec.Header().Get("Content-Type") != "audio/flac" {
		t.Errorf("song: %d %q %q", rec.Code, rec.Body, rec.Header().Get("Content-Type"))
	}
	rr := do(t, h, "GET", path, nil, map[string]string{"Range": "bytes=4-7"})
	if rr.Code != 206 || rr.Body.String() != "0123" {
		t.Errorf("range: %d %q", rr.Code, rr.Body)
	}
	for _, out := range []string{"/s/../secret.txt", "/s/..%2fsecret.txt", "/s/Rock/../../secret.txt", "/s/Rock"} {
		// ServeMux cleans a path with ".." by a redirect, away from /s/.
		rec := remote(t, h, "GET", out)
		redirected := rec.Code/100 == 3 && !strings.HasPrefix(rec.Header().Get("Location"), "/s/")
		if rec.Code != 404 && !redirected || strings.Contains(rec.Body.String(), "outside") {
			t.Errorf("%s: %d %q", out, rec.Code, rec.Body)
		}
	}
	if rec := remote(t, New(Config{}, b), "GET", path); rec.Code != 404 {
		t.Errorf("without a saved folder: %d", rec.Code)
	}
}
