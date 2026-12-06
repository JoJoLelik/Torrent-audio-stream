package server

import (
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/library"
)

func TestLyricsQuery(t *testing.T) {
	r := domain.Release{Name: "Ashen Crown - Discography (1985-2020) [FLAC]", Tracks: []domain.Track{
		{FileIndex: 0, Number: 1, Title: "01-old_stones_falling", Album: "1996 - Old Stones", Duration: 212 * time.Second},
		{FileIndex: 1, Number: 2, Title: "02-low_ember", Album: "1996 - Old Stones", Duration: 255 * time.Second},
		{FileIndex: 2, Number: 1, Title: "Teacups at Noon", Artist: "Ashen Crown feat. nobody", Album: "Dusk A.M.", End: time.Minute},
		{FileIndex: 2, Number: 2, Title: "Marrow Fields", Album: "Dusk A.M.", Start: time.Minute, End: 5 * time.Minute},
	}, Albums: []domain.Album{{Tracks: []int{0, 1}, Title: "Old Stones", Artist: "Ashen Crown",
		Listing: []domain.AlbumTrack{{Number: 1, Title: "Old Stones Falling"}, {Number: 2, Title: "Low Ember"}}}}}

	for i, want := range []library.LyricsQuery{
		{Artist: "Ashen Crown", Title: "Low Ember", Album: "Old Stones", Duration: 255 * time.Second},
		{Artist: "Ashen Crown feat. nobody", Title: "Teacups at Noon", Album: "Dusk A.M.", Duration: time.Minute},
		{Artist: "Ashen Crown", Title: "Marrow Fields", Album: "Dusk A.M.", Duration: 4 * time.Minute},
	} {
		if got := lyricsQuery(r, i+1); got != want {
			t.Errorf("track %d: %+v, want %+v", i+1, got, want)
		}
	}
	if i := trackIndex(r.Tracks, 2, 2); i != 3 {
		t.Errorf("part 2 of file 2 is track %d", i)
	}
	if i := trackIndex(r.Tracks, 1, 0); i != 1 {
		t.Errorf("file 1 is track %d", i)
	}
	if i := trackIndex(r.Tracks, 2, 7); i != -1 {
		t.Errorf("no part 7: %d", i)
	}
}
