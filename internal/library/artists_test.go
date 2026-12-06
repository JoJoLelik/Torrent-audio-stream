package library

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const wrenhollow = "5c0ffee0-1a2b-4c3d-9e8f-0123456789ab"

// fakeArtists answers like MusicBrainz for Wrenhollow: a search, the artist,
// and a discography of 105 groups over two pages.
func fakeArtists(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/ws/2/genre/all":
			w.Write([]byte("synth-pop\nnew wave\n"))
		case "/ws/2/artist":
			switch q.Get("query") {
			case "artist:(nonexistent band)":
				w.Write([]byte(`{"count":1,"artists":[{"score":100,"id":"qsb","name":"The Q Street Band","sort-name":"Q Street Band, The"}]}`))
				return
			case "artist:(quillfeathers)":
				w.Write([]byte(`{"count":1,"artists":[{"score":100,"id":"` + wrenhollow + `","name":"The Quillfeathers","sort-name":"Quillfeathers, The"}]}`))
				return
			case "artist:(quill four)":
				w.Write([]byte(`{"count":1,"artists":[{"score":100,"id":"` + wrenhollow + `","name":"The Quillfeathers","aliases":[{"name":"Quill Four"}]}]}`))
				return
			case `artist:(KL\/MN)`, "artist:(wrenhollow)", "artist:(wrenhollow glasshouse)":
			default:
				t.Errorf("query %q", q.Get("query"))
			}
			w.Write([]byte(`{"count":3,"artists":[
				{"score":100,"id":"` + wrenhollow + `","name":"Wrenhollow","type":"Group","country":"DK","life-span":{"begin":"1987"},
				 "tags":[{"count":5,"name":"synth-pop"},{"count":2,"name":"danish"}]},
				{"score":100,"id":"other","name":"Wrenhollow","disambiguation":"jazz trio"},
				{"score":57,"id":"tribute","name":"Glasshouse – A Wrenhollow Tribute"}]}`))
		case "/ws/2/artist/" + wrenhollow:
			w.Write([]byte(`{"id":"` + wrenhollow + `","name":"Wrenhollow","country":"DK","tags":[{"count":5,"name":"synth-pop"}]}`))
		case "/ws/2/release-group":
			if q.Has("query") {
				if want := "arid:" + wrenhollow + " AND primarytype:(album OR ep) AND NOT secondarytype:*"; q.Get("query") != want {
					t.Errorf("studio query %q", q.Get("query"))
				}
				w.Write([]byte(`{"count":2,"release-groups":[
					{"id":"glasshouse","title":"Glasshouse","first-release-date":"1992-05-18","primary-type":"Album"},
					{"id":"paper","title":"Paper Weather","first-release-date":"1990-11-12","primary-type":"Album"}]}`))
				return
			}
			if q.Get("artist") != wrenhollow {
				t.Errorf("browse %v", q)
			}
			var gs []string
			switch q.Get("offset") {
			case "0":
				gs = append(gs,
					`{"id":"glasshouse","title":"Glasshouse","first-release-date":"1992-05-18","primary-type":"Album","secondary-types":[]}`,
					`{"id":"lamps","title":"Northern Lamps","first-release-date":"1989-03","primary-type":"Album","secondary-types":[]}`,
					`{"id":"lampslive","title":"Northern Lamps Live","first-release-date":"1989","primary-type":"Album","secondary-types":["Live"]}`,
					`{"id":"lumenfall","title":"Lumenfall","first-release-date":"","primary-type":"Album","secondary-types":["Live"]}`,
					`{"id":"best","title":"B-Sides","first-release-date":"1995","primary-type":"Album","secondary-types":["Compilation"]}`,
					`{"id":"quillon","title":"Quillon","first-release-date":"1998-02-09","primary-type":"EP","secondary-types":[]}`,
					`{"id":"score","title":"Harbour Film","first-release-date":"2016","primary-type":"Album","secondary-types":["Soundtrack"]}`)
				for i := len(gs); i < 100; i++ {
					gs = append(gs, fmt.Sprintf(`{"id":"s%d","title":"Single %d","first-release-date":"2020","primary-type":"Single"}`, i, i))
				}
			case "100":
				for i := 0; i < 5; i++ {
					gs = append(gs, fmt.Sprintf(`{"id":"t%d","title":"Tail %d","first-release-date":"2021","primary-type":"Single"}`, i, i))
				}
			default:
				t.Errorf("offset %q", q.Get("offset"))
			}
			fmt.Fprintf(w, `{"release-group-count":105,"release-groups":[%s]}`, strings.Join(gs, ","))
		case "/1/popularity/artist":
			w.Write([]byte(`[{"artist_mbid":"` + wrenhollow + `","total_user_count":64318},{"artist_mbid":"other","total_user_count":3}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFindArtists(t *testing.T) {
	srv := fakeArtists(t)
	c := New(Options{UserAgent: "tas-test", MusicBrainz: srv.URL + "/ws/2", ListenBrainz: srv.URL + "/1", Backoff: time.Millisecond})
	as, err := c.FindArtists(context.Background(), " wrenhollow ")
	if err != nil {
		t.Fatal(err)
	}
	// The tribute scores too low; of the two of that name, the listened to first.
	if len(as) != 2 || as[0].MBID != wrenhollow || as[1].Disambiguation != "jazz trio" {
		t.Fatalf("artists %+v", as)
	}
	if a := as[0]; a.Listeners != 64318 || a.Begin != 1987 || strings.Join(a.Genres, ",") != "synth-pop" {
		t.Errorf("Wrenhollow %+v", a)
	}
	if _, err := c.FindArtists(context.Background(), "KL/MN"); err != nil {
		t.Errorf("a name with a \"/\": %v", err)
	}
	// Only the names like the query: a query of nobody's name finds nobody,
	// a name with words after it still finds the artist.
	for q, want := range map[string]int{"nonexistent band": 0, "quillfeathers": 1, "quill four": 1, "wrenhollow glasshouse": 2} {
		if as, err := c.FindArtists(context.Background(), q); err != nil || len(as) != want {
			t.Errorf("%q: %d artists, %v; want %d", q, len(as), err, want)
		}
	}
	if as, err := c.FindArtists(context.Background(), "  "); err != nil || len(as) != 0 {
		t.Errorf("empty query: %v, %v", as, err)
	}
}

func TestDiscography(t *testing.T) {
	srv := fakeArtists(t)
	c := New(Options{UserAgent: "tas-test", MusicBrainz: srv.URL + "/ws/2", ListenBrainz: srv.URL + "/1", Backoff: time.Millisecond})
	d, err := c.Discography(context.Background(), wrenhollow)
	if err != nil {
		t.Fatal(err)
	}
	if d.Artist.Name != "Wrenhollow" || d.Artist.Listeners != 64318 {
		t.Errorf("artist %+v", d.Artist)
	}
	// Paper Weather only the search finds, Glasshouse both: once.
	if len(d.Groups) != 106 {
		t.Fatalf("%d groups, want the studio ones and both pages, 106", len(d.Groups))
	}
	// The earliest first, by date then title; no date last.
	var first []string
	for _, g := range d.Groups[:5] {
		first = append(first, g.Title+":"+g.Kind)
	}
	if got := strings.Join(first, " "); got != "Northern Lamps Live:live Northern Lamps:album Paper Weather:album Glasshouse:album B-Sides:compilation" {
		t.Errorf("first: %s", got)
	}
	if g := d.Groups[len(d.Groups)-1]; g.Title != "Lumenfall" || g.Year != 0 {
		t.Errorf("last %+v", g)
	}
	for _, g := range d.Groups {
		if g.MBID == "score" && (g.Kind != "other" || g.Type != "Album, Soundtrack") {
			t.Errorf("soundtrack %+v", g)
		}
	}
	if _, err := c.Discography(context.Background(), "../x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("not an MBID: %v", err)
	}
}
