package server

import (
	"slices"
	"testing"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/playlistimport"
)

func TestSongKeys(t *testing.T) {
	keys := songKeys([]domain.Track{{Title: "Rain (Remastered)"}, {Title: "Glass - Harbor"}, {Title: "Tide (Live)"},
		{Path: "Live at the Bay/01 - Storm.flac", Title: "Storm"}})
	if want := []string{"rain", "glass", "harbor", "~tide", "~storm"}; !slices.Equal(keys, want) {
		t.Errorf("keys = %q, want %q", keys, want)
	}
	for _, c := range []struct {
		title string
		want  bool
	}{
		{"Rain", true},
		{"Harbor", true},
		{"Tide", false}, // only live there
		{"Tide (Live)", true},
		{"Storm", false}, // only on a live album
		{"Wind", false},
	} {
		w := wantOf(playlistimport.Track{Title: c.title})
		if got := w.inSongs(keys); got != c.want {
			t.Errorf("%q in songs = %v, want %v", c.title, got, c.want)
		}
	}
}
