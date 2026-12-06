package library

import (
	"slices"
	"testing"

	"torrent-audio-stream/internal/domain"
)

// The names are invented, in the shapes release directories take.
func TestParseAlbum(t *testing.T) {
	for _, c := range []struct {
		name, artist, title string
		year                int
		typ                 string
	}{
		{"1997 - …of Salt and Rope (Demo)", "Tin Meridian", "…of Salt and Rope", 1997, "Demo"},
		{"1998 - Lowtide (Notes from the Quay)", "Tin Meridian", "Lowtide", 1998, ""},
		{"2003 - Atlas.4", "Tin Meridian", "Atlas.4", 2003, ""},
		{"2025 - Small Hours, Late Trains (EP)", "Tin Meridian", "Small Hours, Late Trains", 2025, "EP"},
		{"Halvard Quay-...Slow Weather Coming", "Halvard Quay", "...Slow Weather Coming", 0, ""},
		{"Halvard Quay-Window Seat - E.P", "Halvard Quay", "Window Seat", 0, "EP"},
		{"Halvard Quay-Halvard Quay 2008", "Halvard Quay", "Halvard Quay", 2008, ""},
		{"Halvard Quay-North Rooms And South Rooms", "Halvard Quay", "North Rooms And South Rooms", 0, ""},
		{"1986 - Тёплые провода (2003, Тихий Двор_Owl Tape, TD-017_OW5512 CD)", "Белая Верфь", "Тёплые провода", 1986, ""},
		{"Tin Meridian - Copperline (2007) [FLAC]", "Tin Meridian", "Copperline", 2007, ""},
		{"1987-88 - Сад на крыше (2004, Moss Hall, MH-0412)", "Белая Верфь", "Сад на крыше", 1987, ""},
		{"!1990 - Карты и чайники ч.2 (2004, Тихий Двор, TD-021)", "Белая Верфь", "Карты и чайники ч.2", 1990, ""},
	} {
		title, year, typ := ParseAlbum(c.name, c.artist)
		if title != c.title || year != c.year || typ != c.typ {
			t.Errorf("ParseAlbum(%q) = %q %d %q, want %q %d %q", c.name, title, year, typ, c.title, c.year, c.typ)
		}
	}
}

func TestArtistOf(t *testing.T) {
	for name, want := range map[string]string{
		"Tin Meridian (Expanded)":                   "Tin Meridian",
		"Белая Верфь - Дискография":                 "Белая Верфь",
		"Halvard Quay":                              "Halvard Quay",
		"Halvard Quay - Halvard Quay (2008) [FLAC]": "Halvard Quay",
		"Tin Meridian - Discography 1997-2025 FLAC": "Tin Meridian",
		"2002 - Weathervane":                        "",
	} {
		if got := ArtistOf(name); got != want {
			t.Errorf("ArtistOf(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestQueriesGroupByDirectory(t *testing.T) {
	tracks := []domain.Track{
		{Path: "2003 - Atlas.4/01. A.flac"},
		{Path: "2003 - Atlas.4/02. B.flac"},
		{Path: "2007 - Copperline/CD1/01. C.flac"},
		{Path: "2007 - Copperline/CD2/01. D.flac"},
	}
	qs := Queries("Tin Meridian (Expanded)", tracks)
	if len(qs) != 2 {
		t.Fatalf("%d albums, want 2: %+v", len(qs), qs)
	}
	if q := qs[0]; q.Title != "Atlas.4" || q.Artist != "Tin Meridian" || q.Year != 2003 || !slices.Equal(q.Tracks, []int{0, 1}) {
		t.Errorf("first: %+v", q)
	}
	if q := qs[1]; q.Dir != "2007 - Copperline" || q.Title != "Copperline" || !slices.Equal(q.Tracks, []int{2, 3}) {
		t.Errorf("second, two discs in one: %+v", q)
	}
}

func TestQueriesSideProjects(t *testing.T) {
	tracks := []domain.Track{
		{Path: "!Альбомы студийные/1992a - Зимний трамвай/1992 - Зимний трамвай (2012, Тихий Двор, TD-044)/x.flac"},
		{Path: "Чердачный оркестр/1993 - Мокрый асфальт/1993 - Мокрый асфальт (2011, Тихий Двор, TD-039)/x.flac"},
		{Path: "Белая Верфь/1995 - Письма с маяка/x.flac"},
	}
	qs := Queries("Белая Верфь - Дискография", tracks)
	if len(qs) != 3 {
		t.Fatalf("%+v", qs)
	}
	if qs[0].AltArtist != "" || qs[0].Title != "Зимний трамвай" {
		t.Errorf("a section, not an artist: %+v", qs[0])
	}
	if qs[1].AltArtist != "Чердачный оркестр" || qs[1].Artist != "Белая Верфь" || qs[1].Title != "Мокрый асфальт" {
		t.Errorf("side project: %+v", qs[1])
	}
	if qs[2].AltArtist != "" {
		t.Errorf("the artist itself: %+v", qs[2])
	}
}

func TestSimilar(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"Lowtide", "Lowtide (Notes from the Quay)", true},
		{"...Slow Weather Coming", "…Slow Weather coming", true},
		{"Тёплые провода", "Теплые провода", true},
		{"Белая Верфь", "Белая верфь", true},
		{"E.P", "Window Seat", false},
		{"", "x", false},
	} {
		if got := similar(c.a, c.b); got != c.want {
			t.Errorf("similar(%q, %q) = %v", c.a, c.b, got)
		}
	}
}
