package store

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/playlistimport"
)

func TestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if recs, err := s.Load(); err != nil || recs != nil {
		t.Fatalf("first start: %v %v", recs, err)
	}

	at := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	want := []Record{
		{InfoHash: "bb", Name: "B", Queued: true, AddedAt: at, PlayedAt: at.Add(time.Minute),
			Seed: domain.SeedStats{Downloaded: 10, Uploaded: 3, LastUploadAt: at.Add(time.Hour)}},
		{InfoHash: "aa", Magnet: "magnet:?xt=urn:btih:aa", AddedAt: at},
	}
	if err := s.Save(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}

	// Saving again replaces the file and leaves no temporaries behind.
	if err := s.Save(want[:1]); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Load(); len(got) != 1 {
		t.Fatalf("after second save: %+v", got)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Errorf("leftover %s", e.Name())
		}
	}
}

func TestImports(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if v, err := s.LoadImports(); err != nil || v != nil {
		t.Fatalf("first start: %v %v", v, err)
	}
	at := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	want := []Import{{
		Job: playlistimport.Job{ID: "3", Playlist: "Road", Total: 2, Done: 1, State: playlistimport.JobRunning,
			Missing: []playlistimport.Missing{{Track: playlistimport.Track{Artist: "Grey Harbor", Title: "Rain"}, Why: "no"}}, Started: at},
		Tracks: []playlistimport.Track{{Artist: "Grey Harbor", Title: "Rain"}, {Artist: "Iron Lantern", Title: "Salt and Ash", Album: "Ash"}},
	}}
	if err := s.SaveImports(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadImports()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestTorrents(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Torrent("aa"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing torrent: %v", err)
	}
	if err := s.SaveTorrent("aa", []byte("d4:infoe")); err != nil {
		t.Fatal(err)
	}
	if data, err := s.Torrent("aa"); err != nil || string(data) != "d4:infoe" {
		t.Fatalf("%q %v", data, err)
	}
	if err := s.DeleteTorrent("aa"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTorrent("aa"); err != nil {
		t.Fatalf("second delete: %v", err)
	}
}

// The oldest of the files not kept go first, until the rest fit.
func TestPruneTorrents(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour)
	for i, h := range []string{"old", "kept", "mid", "new"} {
		if err := s.SaveTorrent(h, make([]byte, 100)); err != nil {
			t.Fatal(err)
		}
		at := base.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(s.torrentPath(h), at, at); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.PruneTorrents(250, func(h string) bool { return h == "kept" })
	if err != nil || n != 2 {
		t.Fatalf("pruned %d, %v; want 2", n, err)
	}
	for h, want := range map[string]bool{"old": false, "kept": true, "mid": false, "new": true} {
		if _, err := s.Torrent(h); (err == nil) != want {
			t.Errorf("%s there = %v, want %v", h, err == nil, want)
		}
	}
}

func TestRejectsUnknownVersion(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	if err := os.WriteFile(filepath.Join(dir, stateFile), []byte(`{"version": 99, "releases": []}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(); err == nil {
		t.Fatal("expected an error for an unknown version")
	}
}
