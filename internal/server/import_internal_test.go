package server

import (
	"slices"
	"testing"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/library"
	"torrent-audio-stream/internal/playlistimport"
	"torrent-audio-stream/internal/search"
)

func TestSongWantTitle(t *testing.T) {
	w := songWant{title: playlistimport.Key("Salt and Ash"), artists: artistKeys("Iron Lantern")}
	for title, want := range map[string]bool{
		"Salt and Ash":                        true,
		"Salt and Ash - 2011 Remaster":        true,
		"Iron Lantern - Salt and Ash":         true,
		"Iron Lantern - Salt and Ash [Demo]":  false,
		"Salt and Ash (Acoustic)":             false,
		"Salt and Ash (Instrumental)":         false,
		"Salt And Ash (Live)":                 false,
		"Salt and Ash - Live at the Harbor":   false,
		"Iron Lantern - Salt and Ash (Live!)": false,
		"Salt":                                false,
		"Ash and Salt":                        false,
	} {
		if got := w.titleIs(title); got != want {
			t.Errorf("titleIs(%q) = %v, want %v", title, got, want)
		}
	}
	for name, want := range map[string]bool{
		"Iron Lantern":        true,
		"Iron Lantern & Grey": true,
		"The Iron Lantern":    true,
		"Grey Harbor":         false,
		"":                    false,
	} {
		if got := w.artistIs(name); got != want {
			t.Errorf("artistIs(%q) = %v, want %v", name, got, want)
		}
	}
	// A live song wanted takes live recordings; a version the song names
	// is the one wanted.
	l := wantOf(playlistimport.Track{Title: "Harbor Live", Album: "Live in the Bay"})
	if !l.live || !l.titleIs("Harbor Live (Live at the Harbor)") {
		t.Error("a live song wanted did not take a live recording")
	}
	if a := wantOf(playlistimport.Track{Title: "Salt and Ash (Acoustic)"}); !a.titleIs("Salt and Ash [Acoustic]") || a.titleIs("Salt and Ash (Live)") {
		t.Error("an acoustic song wanted: not the acoustic one taken, or a live one taken")
	}
}

// A track of a live album is not the song, by its title alone: its folder,
// its tag of the album, the album the library found say so.
func TestTrackOfVersion(t *testing.T) {
	w := wantOf(playlistimport.Track{Artist: "Iron Lantern", Title: "Rain"})
	r := domain.Release{InfoHash: "aa", Name: "Iron Lantern - Discography", Tracks: []domain.Track{
		{Path: "Iron Lantern - Discography/2001 - Live at the Harbor/01 - Rain.flac", Title: "Rain"},
		{Path: "Iron Lantern - Discography/2003 - Harbor/01 - Rain.flac", Title: "Rain", Album: "Harbor Nights (Live)"},
		{Path: "Iron Lantern - Discography/2004 - Bay/03 - Rain.flac", Title: "Rain"},
		{Path: "Iron Lantern - Discography/2005 - Best of/02 - Rain.flac", Title: "Rain"},
		{Path: "Iron Lantern - Discography/1994 - Salt and Ash/05 - Rain.flac", Title: "Rain"},
	}, Albums: []domain.Album{{Tracks: []int{2}, Title: "Bay", Type: "Album, Live"}}}
	if got := trackOf(r, w, ""); got != 3 {
		t.Errorf("track = %d, want 3: the first not live", got)
	}
	w.studio, w.albums = true, []string{playlistimport.Key("Salt and Ash")}
	if got := trackOf(r, w, ""); got != 4 {
		t.Errorf("studio track = %d, want 4: the one on the album", got)
	}
	// The library knows none of its albums here: any but a compilation,
	// by its folder.
	w.albums = []string{"tide"}
	if got := trackOf(r, w, ""); got != 4 {
		t.Errorf("studio track off the library's albums = %d, want 4", got)
	}
	w.not = "aa"
	if got := trackOf(r, w, ""); got != -1 {
		t.Errorf("track of the release replaced = %d, want none", got)
	}
}

// A studio version is looked for on albums, EPs and singles alone.
func TestStudioAlbums(t *testing.T) {
	w := wantOf(playlistimport.Track{Title: "Rain"})
	w.studio = true
	w.studioAlbums([]library.SongAlbum{
		{Title: "Salt and Ash (Deluxe)", Kind: "album"},
		{Title: "Rain", Kind: "single"},
		{Title: "Harbor Nights", Kind: "live"},
		{Title: "Best of the Decade", Kind: "compilation"},
		{Title: "Rain (Acoustic)", Kind: "single"},
		{Title: "Bay"},
	})
	if want := []string{playlistimport.Key("Salt and Ash"), "rain", "bay"}; !slices.Equal(w.albums, want) {
		t.Errorf("albums = %q, want %q", w.albums, want)
	}
}

func TestIsLive(t *testing.T) {
	for title, want := range map[string]bool{
		"Rain (Live)":                        true,
		"Live at the Harbor":                 true,
		"Iron Lantern - Unplugged (2004)":    true,
		"Iron Lantern — Концерт в Гавани":    true,
		"Rain - 2011 Remaster":               false,
		"Alive":                              false,
		"Deliverance":                        false,
		"Iron Lantern - Salt and Ash (1994)": false,
	} {
		if got := isLive(title); got != want {
			t.Errorf("isLive(%q) = %v, want %v", title, got, want)
		}
	}
}

// The releases to try: seeded, not live, discographies first.
func TestReleaseOrder(t *testing.T) {
	rs := []search.Result{
		{Title: "Iron Lantern - Salt and Ash (1994) [FLAC]", InfoHash: "a", Seeders: 5, Lossless: true},
		{Title: "Iron Lantern - Live at the Harbor (2001) [FLAC]", InfoHash: "b", Seeders: 50, Lossless: true},
		{Title: "Iron Lantern - Discography (1990-2010) [FLAC]", InfoHash: "c", Seeders: 2, Lossless: true, Discography: true},
		{Title: "Iron Lantern - Salt and Ash (1994) [MP3]", InfoHash: "d", Seeders: 0},
	}
	var got []string
	for _, r := range releaseOrder(rs, false) {
		got = append(got, r.InfoHash)
	}
	if want := []string{"c", "a"}; !slices.Equal(got, want) {
		t.Errorf("order: %v, want %v", got, want)
	}
	if n := len(releaseOrder(rs, true)); n != 3 {
		t.Errorf("with live: %d releases, want 3", n)
	}
}

// The albums asked for: no live ones unless the song is; compilations stay.
func TestAlbumsToSearch(t *testing.T) {
	albums := []library.SongAlbum{
		{Title: "Salt and Ash", Kind: "album"},
		{Title: "Harbor Nights", Kind: "live"},
		{Title: "Live in the Harbor", Kind: "other"},
		{Title: "Best of the Decade", Kind: "compilation"},
		{Title: "Rain"},
	}
	var got []string
	for _, a := range albumsToSearch(albums, songWant{}) {
		got = append(got, a.Title)
	}
	if want := []string{"Salt and Ash", "Best of the Decade", "Rain"}; !slices.Equal(got, want) {
		t.Errorf("albums: %v, want %v", got, want)
	}
	if n := len(albumsToSearch(albums, songWant{live: true})); n != 5 {
		t.Errorf("for a live song: %d albums, want 5", n)
	}
}

// Each song is searched by the album most of the artist's songs share;
// the songs of one album make one album, those of two make two.
func TestSharedAlbums(t *testing.T) {
	al := func(titles ...string) []library.SongAlbum {
		var out []library.SongAlbum
		for _, t := range titles {
			out = append(out, library.SongAlbum{Title: t})
		}
		return out
	}
	picks, n := sharedAlbums([][]library.SongAlbum{
		al("Greatest Waves", "Copper Hours"),
		al("Copper Hours (Deluxe)", "Live in Tallow"),
		al("Copper Hours"),
		nil,
	})
	if !slices.Equal(picks, []string{"Copper Hours", "Copper Hours (Deluxe)", "Copper Hours", ""}) || n != 1 {
		t.Errorf("one album: %q, %d albums", picks, n)
	}
	picks, n = sharedAlbums([][]library.SongAlbum{al("Copper Hours"), al("Salt Year", "Greatest Waves"), al("Greatest Waves")})
	if !slices.Equal(picks, []string{"Copper Hours", "Greatest Waves", "Greatest Waves"}) || n != 2 {
		t.Errorf("two albums: %q, %d albums", picks, n)
	}
}

// A song on several albums of a discography is taken from the album the
// list names, however the folder spells it.
func TestTrackOfListedAlbum(t *testing.T) {
	r := domain.Release{InfoHash: "aa", Name: "Iron Lantern - Discography", Tracks: []domain.Track{
		{Title: "Salt and Ash", Path: "2007 - Copper Hours/03 - Salt and Ash.mp3"},
		{Title: "Salt and Ash", Path: "2001 - Racers/05 - Salt and Ash.mp3"},
	}}
	w := wantOf(playlistimport.Track{Artist: "Iron Lantern", Title: "Salt and Ash", Album: "Racers. Songs in a Style"})
	if i := trackOf(r, w, ""); i != 1 {
		t.Errorf("track %d, want the one of the listed album", i)
	}
	w.album = "Tidewater"
	if i := trackOf(r, w, ""); i != 0 {
		t.Errorf("an album not in the release: track %d, want the first", i)
	}
	for _, c := range []struct {
		a, b string
		like bool
	}{
		{"Racers. Songs in a Style", "2001 - Racers", true},
		{"Copper Hours", "Copper Hours (CD1)", true},
		{"Copper Hours", "Copper Rain", false},
		{"1999", "2001 - 1999", false},
	} {
		if albumLike(c.a, c.b) != c.like {
			t.Errorf("albumLike(%q, %q) = %v", c.a, c.b, !c.like)
		}
	}
}
