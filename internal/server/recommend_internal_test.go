package server

import (
	"slices"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
)

func TestArtistsOf(t *testing.T) {
	r := domain.Release{Name: "VA - Metal Hits", Albums: []domain.Album{
		{Artist: "Ashen Crown"}, {Artist: "Various Artists"}, {Artist: "Ashen Crown"}, {Artist: "Black Meridian"},
	}}
	if got := artistsOf(r); !slices.Equal(got, []string{"Ashen Crown", "Black Meridian"}) {
		t.Errorf("albums: %q", got)
	}
	r = domain.Release{Name: "Тихий Причал - Дискография"}
	if got := artistsOf(r); !slices.Equal(got, []string{"Тихий Причал"}) {
		t.Errorf("by name: %q", got)
	}
	now := time.Now()
	if lastUsed(domain.Release{AddedAt: now.Add(-time.Hour), PlayedAt: now}) != now || lastUsed(domain.Release{AddedAt: now}) != now {
		t.Error("last used")
	}
}

func TestSeedsOfSongs(t *testing.T) {
	songs := mostSongs([]string{"Black Meridian", "Ashen Crown feat. Tide", "", "ashen crown", "Various Artists",
		"Ashen Crown, Black Meridian", "Grey Lantern", "Black Meridian\x00"})
	if want := []string{"Ashen Crown", "Black Meridian", "Grey Lantern"}; !slices.Equal(songs, want) {
		t.Errorf("most songs: %q, want %q", songs, want)
	}
	// Black Meridian has two songs, one of a tag with a NUL: more than Grey Lantern.
	if nul := mostSongs([]string{"Grey Lantern", "Black Meridian", "Black Meridian\x00"}); !slices.Equal(nul, []string{"Black Meridian", "Grey Lantern"}) {
		t.Errorf("a NUL: %q", nul)
	}
	got := inTurn([]string{"Storm", "Black Meridian", "Hollow"}, songs)
	if want := []string{"Storm", "Ashen Crown", "Black Meridian", "Hollow", "Grey Lantern"}; !slices.Equal(got, want) {
		t.Errorf("in turn: %q, want %q", got, want)
	}
	if got := inTurn([]string{"Storm", "storm", "Hollow"}, nil); !slices.Equal(got, []string{"Storm", "Hollow"}) {
		t.Errorf("once each: %q", got)
	}
}
