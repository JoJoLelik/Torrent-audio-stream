package library

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	single = "0badcafe-1111-4222-8333-444455556666"
	ep     = "deadbeef-2222-4333-8444-555566667777"
)

// fakeMB answers like MusicBrainz for "Small Hours, Late Trains", which is
// both a single and an EP of the same year, and fails the first search with
// 503.
func fakeMB(t *testing.T) (*httptest.Server, *atomic.Int32) {
	var hits atomic.Int32
	var failed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("User-Agent") != "tas-test" {
			t.Errorf("User-Agent %q", r.Header.Get("User-Agent"))
		}
		switch r.URL.Path {
		case "/ws/2/release-group":
			if !failed.Swap(true) {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if q := r.URL.Query().Get("query"); q != `releasegroup:(Small Hours, Late Trains) AND artist:(Tin Meridian)` {
				t.Errorf("query %q", q)
			}
			w.Write([]byte(`{"release-groups":[
				{"id":"` + single + `","score":100,"title":"Small Hours, Late Trains","primary-type":"Single","first-release-date":"2025-03-11",
				 "artist-credit":[{"name":"Tin Meridian"}]},
				{"id":"` + ep + `","score":100,"title":"Small Hours, Late Trains","primary-type":"EP","first-release-date":"2025-05-23",
				 "artist-credit":[{"name":"Tin Meridian"}],"tags":[{"count":1,"name":"post-rock"},{"count":3,"name":"ambient"},{"count":0,"name":"x"}]},
				{"id":"00000000-0000-0000-0000-000000000000","score":48,"title":"Harbour Lights Revisited","artist-credit":[{"name":"Tin Meridian"}]}
			]}`))
		case "/ws/2/release":
			if r.URL.Query().Get("release-group") != ep {
				t.Errorf("listing of %q", r.URL.Query().Get("release-group"))
			}
			w.Write([]byte(`{"releases":[
				{"id":"short","status":"Official","date":"2025-05-23","media":[{"position":1,"tracks":[{"position":1,"title":"Small Hours, Late Trains","length":254000}]}]},
				{"id":"nolengths","status":"Official","date":"2025-05-20","media":[{"position":1,"tracks":[{"position":1,"title":"a"},{"position":2,"title":"b"}]}]},
				{"id":"bootleg","status":"Bootleg","date":"2025-01-01","media":[{"position":1,"tracks":[{"position":1,"title":"a"},{"position":2,"title":"b"}]}]},
				{"id":"full","status":"Official","date":"2025-05-24","media":[{"position":1,"tracks":[
					{"position":1,"title":"Small Hours, Late Trains","length":255500},{"position":2,"title":"Second","length":200000}]}]}
			]}`))
		case "/release-group/" + ep + "/front-250":
			w.Write([]byte("\x89PNG cover"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestFindAlbum(t *testing.T) {
	srv, hits := fakeMB(t)
	opts := Options{CacheDir: t.TempDir(), UserAgent: "tas-test", MusicBrainz: srv.URL + "/ws/2", CoverArt: srv.URL, Backoff: time.Millisecond}
	c := New(opts)
	ctx := context.Background()
	q := Query{Dir: "2025 - Small Hours, Late Trains (EP)", Artist: "Tin Meridian", Title: "Small Hours, Late Trains", Year: 2025, Type: "EP", Tracks: []int{4, 5}}

	a, err := c.FindAlbum(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if a.MBID != ep || a.Type != "EP" || a.Year != 2025 || a.Dir != q.Dir || a.Artist != "Tin Meridian" {
		t.Errorf("album %+v: the EP, as the directory says", a)
	}
	if strings.Join(a.Genres, ",") != "ambient,post-rock" {
		t.Errorf("genres %v", a.Genres)
	}
	// Two tracks: not the one-track edition; an official one before a
	// bootleg; one with lengths before an earlier one without.
	if a.Release != "full" || len(a.Listing) != 2 || a.Listing[0].Length != 255500*time.Millisecond {
		t.Errorf("listing %q %+v", a.Release, a.Listing)
	}
	if n := hits.Load(); n != 3 {
		t.Errorf("%d requests, want 3: a 503, the search again, the listing", n)
	}

	// Asked again, by a new client over the same cache: no requests.
	if _, err := New(opts).FindAlbum(ctx, q); err != nil {
		t.Fatal(err)
	}
	cover, err := c.Cover(ctx, ep)
	if err != nil || string(cover) != "\x89PNG cover" {
		t.Errorf("cover %q %v", cover, err)
	}
	if n := hits.Load(); n != 4 {
		t.Errorf("%d requests, want 4: the cover only", n)
	}

	// No cover: a 404, kept too.
	for range 2 {
		if _, err := c.Cover(ctx, single); !errors.Is(err, ErrNotFound) {
			t.Errorf("missing cover: %v", err)
		}
	}
	if n := hits.Load(); n != 5 {
		t.Errorf("%d requests, want 5: a missing cover is asked for once", n)
	}
}

func TestFindAlbumRejectsAnotherTitle(t *testing.T) {
	srv, _ := fakeMB(t)
	c := New(Options{UserAgent: "tas-test", MusicBrainz: srv.URL + "/ws/2", Backoff: time.Millisecond})
	// The fake answers with "Small Hours, Late Trains" whatever is asked; a
	// wrong guess of the title must not take it.
	_, err := c.FindAlbum(context.Background(), Query{Artist: "Tin Meridian", Title: "Small Hours, Late Trains", Year: 2025})
	if err != nil {
		t.Fatal(err)
	}
	g, ok := best(Query{Title: "E.P", Artist: "Halvard Quay-Window Seat"}, []releaseGroup{{ID: ep, Score: 100, Title: "Window Seat"}})
	if ok {
		t.Errorf("matched %+v", g)
	}
}
