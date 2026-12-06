package library

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// recordingsJSON is a recording search answer: "We Are the Signal" by
// Fogcandle on a studio album and a compilation, its remix, another
// band's song of that title, and a song of another title.
const recordingsJSON = `{"recordings":[
 {"id":"r1","title":"We Are the Signal","length":245000,
  "artist-credit":[{"name":"Fogcandle","joinphrase":"","artist":{"id":"a1"}}],
  "releases":[
   {"date":"2015-02-01","release-group":{"id":"g2","title":"Best Of","primary-type":"Album","secondary-types":["Compilation"]}},
   {"date":"2014-05-13","release-group":{"id":"g1","title":"The Patient & The Moth","primary-type":"Album"}},
   {"date":"2014-06-01","release-group":{"id":"g1","title":"The Patient & The Moth","primary-type":"Album"}}]},
 {"id":"r2","title":"We Are the Signal 3.0","artist-credit":[{"name":"Fogcandle","artist":{"id":"a1"}}],
  "releases":[{"date":"2014","release-group":{"id":"g1","title":"The Patient & The Moth","primary-type":"Album"}}]},
 {"id":"r3","title":"We Are the Signal (live)","artist-credit":[{"name":"Fogcandle","artist":{"id":"a1"}}],
  "releases":[{"date":"2016","release-group":{"id":"g3","title":"Live","primary-type":"Album","secondary-types":["Live"]}}]},
 {"id":"r4","title":"We Are the Signal","artist-credit":[{"name":"QRVN","artist":{"id":"a2"}}],
  "releases":[{"date":"2018","release-group":{"id":"g4","title":"We Are the Signal","primary-type":"Album"}},
   {"date":"2018","release-group":{"id":"g5","title":"We Are the Signal","primary-type":"Single"}},
   {"date":"2021","release-group":{"id":"g4","title":"We Are the Signal","primary-type":"Album"}},
   {"date":"2019","release-group":{"id":"g6","title":"Other","primary-type":"Album"}},
   {"date":"2020","release-group":{"id":"g7","title":"More","primary-type":"Album"}}]},
 {"id":"r5","title":"We Don't Wait","artist-credit":[{"name":"Fogcandle","artist":{"id":"a1"}}],"releases":[]}
]}`

// deezerJSON is a Deezer search answer for "marrowkite driftwood": the
// studio take first, live takes of it, a remaster's album, another song.
const deezerJSON = `{"data":[
 {"title":"Driftwood","duration":318,"artist":{"name":"Marrowkite"},"album":{"title":"Cardboard Summer (Remastered)"}},
 {"title":"Driftwood (Live)","duration":341,"artist":{"name":"Marrowkite"},"album":{"title":"Granary Nights"}},
 {"title":"Driftwood (Live)","duration":377,"artist":{"name":"Marrowkite"},"album":{"title":"Granary Nights 2"}},
 {"title":"Driftwood","duration":296,"artist":{"name":"Marrowkite"},"album":{"title":"Cardboard Summer"}},
 {"title":"Driftwood (Live)","duration":330,"artist":{"name":"Marrowkite"},"album":{"title":"Harbourfest 2009"}},
 {"title":"Marrowkite Driftwood","duration":188,"artist":{"name":"Lionel Crane"},"album":{"title":"Tuesday Weather"}},
 {"title":"Driftwood","duration":233,"artist":{"name":"Juno Faye"},"album":{"title":"Second Kitchen"}},
 {"title":"Copper Kettle","duration":402,"artist":{"name":"Marrowkite"},"album":{"title":"Lowland Static"}}
]}`

// cardboardJSON is MusicBrainz's answer for "marrowkite driftwood".
const cardboardJSON = `{"recordings":[{"id":"r","title":"Driftwood","artist-credit":[{"name":"Marrowkite","artist":{"id":"m"}}],
 "releases":[{"date":"2006-04-17","release-group":{"id":"cardboard","title":"Cardboard Summer","primary-type":"Album"}}]}]}`

func TestFindSongsDeezer(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mb/recording" {
			w.Write([]byte(cardboardJSON))
			return
		}
		asked = append(asked, r.URL.Path+"?"+r.URL.Query().Get("q"))
		w.Write([]byte(deezerJSON))
	}))
	defer srv.Close()
	c := New(Options{UserAgent: "tas-test", MusicBrainz: srv.URL + "/mb", Deezer: srv.URL, Backoff: time.Millisecond})
	ss, err := c.FindSongs(context.Background(), "Marrowkite - Driftwood (Official Music Video)")
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "/search?marrowkite driftwood" {
		t.Errorf("asked %v", asked)
	}
	// Marrowkite's Driftwood, the live takes with it, the remaster's album as
	// the album, its year from MusicBrainz. The artist is named: not Lionel
	// Crane's "Marrowkite Driftwood", not Juno Faye's Driftwood; not another
	// song.
	if len(ss) != 1 || ss[0].Artist != "Marrowkite" {
		t.Fatalf("songs %+v", ss)
	}
	if a := ss[0].Albums[0]; a.Year != 2006 || a.MBID != "cardboard" {
		t.Errorf("album from both %+v", a)
	}
	var albums []string
	for _, a := range ss[0].Albums {
		albums = append(albums, a.Title)
	}
	if got := strings.Join(albums, ", "); got != "Cardboard Summer, Granary Nights, Granary Nights 2" || ss[0].Length != 318*time.Second {
		t.Errorf("albums %s, length %v", got, ss[0].Length)
	}
	// A typo: nothing is exactly the words, Deezer's first few are taken.
	if ss, _ := c.FindSongs(context.Background(), "marowkite driftwood"); len(ss) != 1 || ss[0].Artist != "Marrowkite" {
		t.Errorf("typo %+v", ss)
	}
}

// MusicBrainz is asked when Deezer fails.
func TestFindSongsMusicBrainz(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			http.Error(w, "down", http.StatusNotFound)
			return
		}
		asked = append(asked, r.URL.Query().Get("query"))
		w.Write([]byte(recordingsJSON))
	}))
	defer srv.Close()
	c := New(Options{UserAgent: "tas-test", MusicBrainz: srv.URL, Deezer: srv.URL, Backoff: time.Millisecond})

	ss, err := c.FindSongs(context.Background(), "Fogcandle - We Are The Signal (Official Video) [HD] | Tarpit Records")
	if err != nil {
		t.Fatal(err)
	}
	if got := asked[0]; got != `(recording:"fogcandle" OR artist:"fogcandle") AND (recording:"we" OR artist:"we") AND (recording:"are" OR artist:"are") AND (recording:"the" OR artist:"the") AND (recording:"signal" OR artist:"signal")` {
		t.Errorf("query %s", got)
	}
	// The artist named: their song, the live take with it; not "3.0", not
	// "We Don't Wait", not another band's song of the title.
	if len(ss) != 1 {
		t.Fatalf("songs %+v", ss)
	}
	s := ss[0]
	if s.Title != "We Are the Signal" || s.Artist != "Fogcandle" || s.ArtistMBID != "a1" || s.Length != 245*time.Second {
		t.Errorf("song %+v", s)
	}
	var albums []string
	for _, a := range s.Albums {
		albums = append(albums, a.Title+"/"+a.Kind)
	}
	if got := strings.Join(albums, ", "); got != "The Patient & The Moth/album, Live/live, Best Of/compilation" {
		t.Errorf("albums %s", got)
	}
	if s.Albums[0].Year != 2014 {
		t.Errorf("year %d", s.Albums[0].Year)
	}
	// The title alone: every band's song of that title, the most released
	// first.
	ss, _ = c.FindSongs(context.Background(), "we are the signal")
	if len(ss) != 2 || ss[0].Artist != "QRVN" || ss[1].Artist != "Fogcandle" {
		t.Fatalf("title alone %+v", ss)
	}
	if len(ss[0].Albums) != maxSongAlbums || ss[0].Albums[2].Title != "More" {
		t.Errorf("albums of the other %+v", ss[0].Albums)
	}
	if ss, err := c.FindSongs(context.Background(), " (Official Video) "); err != nil || len(ss) != 0 {
		t.Errorf("nothing left: %v %v", ss, err)
	}
}

func TestCleanSong(t *testing.T) {
	for in, want := range map[string]string{
		"Fogcandle - We Are The Signal (Official Video) [HD]":         "Fogcandle - We Are The Signal",
		"Copper Lane - Hollow [Official Music Video] | Copper Lane":   "Copper Lane - Hollow",
		"Jonah Vale - Lamplight ft. Pale Ferry":                       "Jonah Vale - Lamplight",
		"Kettleburn - Moorland (Official Video) 4K Remastered":        "Kettleburn - Moorland",
		"Сизый Кит – Окна на север (клип)":                            "Сизый Кит – Окна на север",
		"Pale Ferry - Night Bus (Official Audio) feat. Ondine":        "Pale Ferry - Night Bus",
		"Marrowkite: Paper Boats Remain (Official Music Video) HD HQ": "Marrowkite: Paper Boats Remain",
		"Copper Lane - Hollow Lyrics":                                 "Copper Lane - Hollow",
	} {
		if got := cleanSong(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		q, artist, title string
		ok, named        bool
	}{
		{"fogcandle we are the signal", "Fogcandle", "We Are the Signal", true, true},
		{"we are the signal", "Fogcandle", "We Are the Signal", true, false},
		{"we are the signal", "Fogcandle", "We Are the Signal 3.0", false, false},
		// A band called as the song: the title alone, so every "Ache".
		{"ache", "Ache", "Ache", true, false},
		{"ache", "Seven Copper Nails", "Ache", true, false},
		{"seven copper nails ache", "Seven Copper Nails", "Ache", true, true},
		{"seven copper nails ache", "Ache", "Ache", false, false},
	} {
		ok, named := match(set(wordsOf(c.q)), c.artist, c.title)
		if ok != c.ok || named != c.named {
			t.Errorf("%q, %s — %s: %v %v, want %v %v", c.q, c.artist, c.title, ok, named, c.ok, c.named)
		}
	}
}
