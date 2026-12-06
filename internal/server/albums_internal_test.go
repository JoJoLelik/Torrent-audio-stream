package server

import (
	"testing"

	"torrent-audio-stream/internal/domain"
)

func TestSongName(t *testing.T) {
	for in, want := range map[string]string{
		"05 - Am I the Tide?":     "05 - Am I the Tide",
		`Say "Ember"`:             "Say 'Ember'",
		"Ash/Coal: Live":          "Ash_Coal_ Live",
		"Why?.":                   "Why",
		"Wh*re":                   "Whre",
		"1996 - Old Stones (CON)": "1996 - Old Stones (CON)",
	} {
		if got := songName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// A track goes by the listing's entry of its own title, wherever that is;
// by its place only when its name tells nothing and no other file has the
// name of the entry there.
func TestListed(t *testing.T) {
	l := []domain.AlbumTrack{
		{Number: 1, Title: "Grey Shore"},
		{Number: 2, Title: "Am I the Tide?"},
		{Number: 3, Title: "Saltmarsh"},
		{Number: 4, Title: "Lantern"},
	}
	tracks := []domain.Track{
		{Number: 1, Title: "Grey Shore"},
		{Number: 2, Title: "Saltmarsh"},      // the rip has these two
		{Number: 3, Title: "Am I the Tide"},  // the other way round
		{Number: 4, Title: "04-track_four"},  // a name that tells nothing
		{Number: 9, Title: "05-track_extra"}, // nothing in its place
	}
	idx := []int{0, 1, 2, 3}
	for k, want := range []string{"Grey Shore", "Saltmarsh", "Am I the Tide?", "Lantern"} {
		if x, ok := listed(tracks, idx, l, k); !ok || x.Title != want {
			t.Errorf("track %d: %q %v, want %q", k, x.Title, ok, want)
		}
	}
	if x, ok := listed(tracks, idx, l, 1); x.Number != 3 || !ok {
		t.Errorf("the number of its own entry: %+v", x)
	}

	// The entry in its place is another file's: not taken.
	other := []domain.Track{{Number: 1, Title: "x1"}, {Number: 2, Title: "Grey Shore"}}
	if x, ok := listed(other, []int{0, 1}, l[:2], 0); ok {
		t.Errorf("took %q, the title of another file", x.Title)
	}
	// Numbers that disagree, or a listing of another length.
	if _, ok := listed(tracks, []int{4, 1, 2, 3}, l, 0); ok {
		t.Error("track 9 in place 1")
	}
	if _, ok := listed(tracks, idx[:3], l, 0); ok {
		t.Error("a listing of 4 for 3 tracks")
	}
}
