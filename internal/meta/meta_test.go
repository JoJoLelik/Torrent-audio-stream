package meta

import (
	"testing"

	"torrent-audio-stream/internal/domain"
)

func TestParseFileName(t *testing.T) {
	cases := []struct {
		in           string
		disc, number int
		title        string
	}{
		{"01 - A Sailor's Thoughts.flac", 0, 1, "A Sailor's Thoughts"},
		{"02. Copper Beat.flac", 0, 2, "Copper Beat"},
		{"03 Lantern Over Water.flac", 0, 3, "Lantern Over Water"},
		{"04) Harbor City.ape", 0, 4, "Harbor City"},
		{"1-05 Down the Grey Alley.flac", 1, 5, "Down the Grey Alley"},
		{"2.07 - Oh! My Lantern.flac", 2, 7, "Oh! My Lantern"},
		{"Interlude.flac", 0, 0, "Interlude"},
		{"10_-_Tutorial.flac", 0, 10, "Tutorial"},
		{"1999.flac", 0, 0, "1999"},
	}
	for _, c := range cases {
		disc, number, title := ParseFileName(c.in)
		if disc != c.disc || number != c.number || title != c.title {
			t.Errorf("ParseFileName(%q) = %d, %d, %q; want %d, %d, %q",
				c.in, disc, number, title, c.disc, c.number, c.title)
		}
	}
}

func TestParseAlbumName(t *testing.T) {
	cases := []struct{ in, artist, album string }{
		{"Grey Harbor - Lanternfall (Original Game Soundtrack) - 2023", "Grey Harbor", "Lanternfall"},
		{"Iron Lantern - The Long Shore [FLAC]", "Iron Lantern", "The Long Shore"},
		{"Velvet Orchard - 1959 - Quiet Copper", "Velvet Orchard", "Quiet Copper"},
		{"Quiet Copper", "", "Quiet Copper"},
		{"(2001) Far Meridian", "", "Far Meridian"},
		{"1999", "", "1999"},
	}
	for _, c := range cases {
		artist, album := ParseAlbumName(c.in)
		if artist != c.artist || album != c.album {
			t.Errorf("ParseAlbumName(%q) = %q, %q; want %q, %q", c.in, artist, album, c.artist, c.album)
		}
	}
}

func TestBuildTracks_FlatAlbum(t *testing.T) {
	files := []domain.FileInfo{
		{Index: 0, Path: "10 - Tutorial.flac", Length: 10},
		{Index: 1, Path: "02 - Copper Beat.flac", Length: 20},
		{Index: 2, Path: "cover.jpg", Length: 5},
		{Index: 3, Path: "01 - A Sailor's Thoughts.flac", Length: 30},
		{Index: 4, Path: "foo_dr.txt", Length: 1},
	}
	got := BuildTracks("h", "Grey Harbor - Lanternfall - 2023", files)
	wantIdx := []int{3, 1, 0}
	if len(got) != len(wantIdx) {
		t.Fatalf("got %d tracks, want %d: %+v", len(got), len(wantIdx), got)
	}
	for i, w := range wantIdx {
		if got[i].FileIndex != w {
			t.Errorf("track %d: file %d, want %d", i, got[i].FileIndex, w)
		}
	}
	if got[0].Artist != "Grey Harbor" || got[0].Album != "Lanternfall" || got[0].Title != "A Sailor's Thoughts" {
		t.Errorf("unexpected names: %+v", got[0])
	}
	if got[0].MIME != "audio/flac" || got[0].InfoHash != "h" || got[0].Size != 30 {
		t.Errorf("unexpected fields: %+v", got[0])
	}
}

func TestBuildTracks_MultiDisc(t *testing.T) {
	files := []domain.FileInfo{
		{Index: 0, Path: "CD2/01 - B1.flac"},
		{Index: 1, Path: "CD1/02 - A2.flac"},
		{Index: 2, Path: "CD1/01 - A1.flac"},
		{Index: 3, Path: "CD10/01 - J1.flac"},
	}
	got := BuildTracks("h", "Artist - Album", files)
	var order []string
	for _, tr := range got {
		order = append(order, tr.Title)
	}
	want := []string{"A1", "A2", "B1", "J1"}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v, want %v", order, want)
		}
	}
	if got[0].Disc != 1 || got[2].Disc != 2 || got[3].Disc != 10 {
		t.Errorf("discs: %+v", got)
	}
	if got[0].Album != "Album" || got[0].Artist != "Artist" {
		t.Errorf("names: %+v", got[0])
	}
}

func TestBuildTracks_Discography(t *testing.T) {
	files := []domain.FileInfo{
		{Index: 0, Path: "1999 - Second/01 - S1.flac"},
		{Index: 1, Path: "1995 - First/01 - F1.flac"},
	}
	got := BuildTracks("h", "Some Band - Discography", files)
	if got[0].Title != "F1" || got[0].Album != "First" || got[0].Artist != "Some Band" {
		t.Errorf("first track: %+v", got[0])
	}
	if got[1].Album != "Second" {
		t.Errorf("second track: %+v", got[1])
	}
}
