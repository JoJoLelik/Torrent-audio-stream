package library

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeGenres answers like MusicBrainz and ListenBrainz for shoegaze and
// dream pop; down makes both answer 503.
func fakeGenres(t *testing.T) (*httptest.Server, *atomic.Bool, *atomic.Int32) {
	var down atomic.Bool
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/ws/2/genre/all":
			w.Write([]byte("dream pop\nshoegaze\nslowcore\n\n"))
		case "/ws/2/artist":
			if q := r.URL.Query().Get("query"); q != `tag:"shoegaze" AND tag:"dream pop"` {
				t.Errorf("query %q", q)
			}
			if r.URL.Query().Get("offset") != "100" || r.URL.Query().Get("limit") != "100" {
				t.Errorf("page %v", r.URL.Query())
			}
			w.Write([]byte(`{"count":437,"artists":[
				{"id":"mossfield","name":"Mossfield","type":"Group","country":"IE","life-span":{"begin":"1988"},
				 "tags":[{"count":3,"name":"shoegaze"},{"count":10,"name":"dream pop"},{"count":2,"name":"irish"}]},
				{"id":"lowbeam","name":"Lowbeam","country":"NZ","life-span":{"begin":"1990-12"},
				 "tags":[{"count":11,"name":"shoegaze"},{"count":6,"name":"dream pop"},{"count":6,"name":"slowcore"}]},
				{"id":"go","name":"Glass Orchard","tags":[{"count":-1,"name":"shoegaze"},{"count":1,"name":"dream pop"}]},
				{"id":"near","name":"Near Miss","tags":[{"count":2,"name":"dream-pop/shoegaze"},{"count":1,"name":"dream pop"}]},
				{"id":"tallowmere","name":"Tallowmere","country":"US","life-span":{"begin":"1986","end":"2004-07-19"},
				 "tags":[{"count":5,"name":"Dream Pop"},{"count":1,"name":"shoegaze"}]}
			]}`))
		case "/1/popularity/artist":
			b, _ := io.ReadAll(r.Body)
			if r.Method != http.MethodPost || string(b) != `{"artist_mbids":["mossfield","lowbeam","tallowmere"]}` {
				t.Errorf("%s %s", r.Method, b)
			}
			w.Write([]byte(`[{"artist_mbid":"mossfield","total_user_count":28513},{"artist_mbid":"lowbeam","total_user_count":52871},
				{"artist_mbid":"tallowmere","total_user_count":null}]`))
		case "/ws/2/release-group":
			if q := r.URL.Query().Get("query"); q != `tag:"shoegaze" AND secondarytype:compilation AND arid:`+variousArtists {
				t.Errorf("query %q", q)
			}
			w.Write([]byte(`{"count":57,"release-groups":[
				{"id":"rp","title":"Reverb Postcards 3","first-release-date":"2008","tags":[{"count":1,"name":"shoegaze"}]},
				{"id":"soul","title":"Harbor Soul Classics","first-release-date":"2005","tags":[{"count":1,"name":"soul"}]}
			]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &down, &hits
}

func TestArtistsOf(t *testing.T) {
	srv, down, hits := fakeGenres(t)
	dir := t.TempDir()
	c := New(Options{CacheDir: dir, UserAgent: "tas-test", MusicBrainz: srv.URL + "/ws/2", ListenBrainz: srv.URL + "/1", Backoff: time.Millisecond})
	ctx := context.Background()

	gs, err := c.Genres(ctx)
	if err != nil || strings.Join(gs, ",") != "dream pop,shoegaze,slowcore" {
		t.Fatalf("genres %q, %v", gs, err)
	}

	p, err := c.ArtistsOf(ctx, []string{"Shoegaze", " dream pop "}, 100)
	if err != nil {
		t.Fatal(err)
	}
	// Voted down and near-miss tags are left out; the most listened first,
	// those ListenBrainz does not know last.
	var names []string
	for _, a := range p.Items {
		names = append(names, a.Name)
	}
	if strings.Join(names, ",") != "Lowbeam,Mossfield,Tallowmere" {
		t.Errorf("artists %q", names)
	}
	if p.Offset != 100 || p.Next != 105 || p.Total != 437 {
		t.Errorf("page %d %d %d", p.Offset, p.Next, p.Total)
	}
	s := p.Items[0]
	if s.Listeners != 52871 || s.Country != "NZ" || s.Begin != 1990 || strings.Join(s.Genres, ",") != "shoegaze,dream pop,slowcore" {
		t.Errorf("Lowbeam %+v", s)
	}
	if d := p.Items[2]; d.End != 2004 || d.Listeners != 0 {
		t.Errorf("Tallowmere %+v", d)
	}
	if strings.Join(p.Items[1].Genres, ",") != "dream pop,shoegaze" {
		t.Errorf("Mossfield's genres %q: irish is no genre", p.Items[1].Genres)
	}

	cs, err := c.CompilationsOf(ctx, []string{"shoegaze"}, 0)
	if err != nil || len(cs.Items) != 1 || cs.Items[0].Title != "Reverb Postcards 3" || cs.Items[0].Year != 2008 || cs.Total != 57 {
		t.Errorf("compilations %+v, %v", cs, err)
	}
	if _, err := c.ArtistsOf(ctx, []string{" "}, 0); !errors.Is(err, ErrNoGenre) {
		t.Errorf("no genre: %v", err)
	}

	// Asked again: from the cache. Older than a month and the services down:
	// the old answers still.
	n := hits.Load()
	if _, err := c.ArtistsOf(ctx, []string{"shoegaze", "dream pop"}, 100); err != nil || hits.Load() != n {
		t.Errorf("not from the cache: %v, %d requests", err, hits.Load()-n)
	}
	old := time.Now().Add(-monthly - time.Hour)
	err = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		return os.Chtimes(p, old, old)
	})
	if err != nil {
		t.Fatal(err)
	}
	down.Store(true)
	p, err = c.ArtistsOf(ctx, []string{"shoegaze", "dream pop"}, 100)
	if err != nil || len(p.Items) != 3 || p.Items[0].Listeners != 52871 {
		t.Errorf("with the services down: %+v, %v", p, err)
	}
	if hits.Load() == n {
		t.Error("an answer older than a month was not asked for again")
	}
}
