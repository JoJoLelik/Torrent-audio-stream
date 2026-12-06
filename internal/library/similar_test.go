package library

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const meridian = "7a11ce00-b0b5-4d1e-8f2a-3c4d5e6f7a8b"

// fakeSimilar: ListenBrainz finds Ironmaw, Coldforge and Tin Meridian like
// Wrenhollow and Mossfield like Tin Meridian; Deezer relates Ironmaw,
// Ashwing to Wrenhollow. lbDown makes ListenBrainz fail.
func fakeSimilar(t *testing.T) (*httptest.Server, *atomic.Bool) {
	var lbDown atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/ws/2/artist/" + wrenhollow:
			w.Write([]byte(`{"id":"` + wrenhollow + `","name":"Wrenhollow"}`))
		case "/ws/2/artist/" + meridian:
			w.Write([]byte(`{"id":"` + meridian + `","name":"Tin Meridian"}`))
		case "/similar-artists/json":
			if lbDown.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if q.Get("algorithm") != similarAlgorithm {
				t.Errorf("algorithm %q", q.Get("algorithm"))
			}
			switch q.Get("artist_mbids") {
			case wrenhollow:
				w.Write([]byte(`[{"artist_mbid":"ironmaw","name":"Ironmaw","score":3000},{"artist_mbid":"coldforge","name":"Coldforge","score":1500},
					{"artist_mbid":"` + meridian + `","name":"Tin Meridian","score":300}]`))
			case meridian:
				w.Write([]byte(`[{"artist_mbid":"mossfield","name":"Mossfield","score":800},{"artist_mbid":"ironmaw","name":"Ironmaw","score":400}]`))
			}
		case "/search/artist":
			switch q.Get("q") {
			case "Wrenhollow":
				w.Write([]byte(`{"data":[{"id":900002,"name":"Wrenhollow Revival","nb_fan":5},{"id":900001,"name":"Wrenhollow","nb_fan":40000}]}`))
			default:
				w.Write([]byte(`{"data":[]}`))
			}
		case "/artist/900001/related":
			w.Write([]byte(`{"data":[{"id":1,"name":"IRONMAW","nb_fan":50000},{"id":2,"name":"Ashwing","nb_fan":9000}]}`))
		case "/1/popularity/artist":
			w.Write([]byte(`[{"artist_mbid":"ironmaw","total_user_count":90000},{"artist_mbid":"coldforge","total_user_count":80000}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &lbDown
}

func similarClient(srv *httptest.Server) *Client {
	return New(Options{UserAgent: "tas-test", MusicBrainz: srv.URL + "/ws/2", ListenBrainz: srv.URL + "/1",
		ListenBrainzLabs: srv.URL, Deezer: srv.URL, Backoff: time.Millisecond})
}

func names(ss []Similar) string {
	var n []string
	for _, s := range ss {
		n = append(n, s.Name)
	}
	return strings.Join(n, ",")
}

func TestSimilarArtists(t *testing.T) {
	srv, lbDown := fakeSimilar(t)
	ss, err := similarClient(srv).SimilarArtists(context.Background(), wrenhollow)
	if err != nil {
		t.Fatal(err)
	}
	// Ironmaw is in both: first, with ListenBrainz's MBID and Deezer's fans.
	if names(ss) != "Ironmaw,Coldforge,Ashwing,Tin Meridian" {
		t.Fatalf("similar %s", names(ss))
	}
	if s := ss[0]; s.MBID != "ironmaw" || s.Fans != 50000 || s.Listeners != 90000 || s.Score != 2 || s.Deezer != 1 {
		t.Errorf("Ironmaw %+v", s)
	}
	if s := ss[2]; s.MBID != "" || s.Fans != 9000 || s.Deezer != 2 {
		t.Errorf("Ashwing, only on Deezer: %+v", s)
	}

	// ListenBrainz down: Deezer's still.
	lbDown.Store(true)
	ss, err = similarClient(srv).SimilarArtists(context.Background(), wrenhollow)
	if err != nil || names(ss) != "IRONMAW,Ashwing" {
		t.Errorf("without ListenBrainz: %s, %v", names(ss), err)
	}
	// Both: an error. Tin Meridian is unknown to Deezer.
	if _, err := similarClient(srv).SimilarArtists(context.Background(), meridian); err == nil {
		t.Error("no error with both services failing")
	}
}

func TestRecommend(t *testing.T) {
	srv, _ := fakeSimilar(t)
	ss, err := similarClient(srv).Recommend(context.Background(), []string{wrenhollow, meridian}, []string{"coldforge"})
	if err != nil {
		t.Fatal(err)
	}
	// Ironmaw is like both; Tin Meridian and Coldforge are the user's already.
	if names(ss) != "Ironmaw,Mossfield,Ashwing" {
		t.Fatalf("recommended %s", names(ss))
	}
	if b := strings.Join(ss[0].Because, ","); b != "Wrenhollow,Tin Meridian" {
		t.Errorf("Ironmaw because of %s", b)
	}
}

// Recommendations are grouped: those like several of the user's artists
// first, then a shelf for each of them of those not shown, none of fewer
// than three.
func TestShelves(t *testing.T) {
	sim := func(name string, because ...string) Similar { return Similar{Name: name, Because: because} }
	list := []Similar{
		sim("Mix One", "Iron Lantern", "Salt Year"),
		sim("Mix Two", "Salt Year", "Iron Lantern"),
		sim("Mix Three", "Iron Lantern", "Copper Hours"),
		sim("Salt A", "Salt Year"),
		sim("Iron A", "Iron Lantern"),
		sim("Salt B", "Salt Year"),
		sim("Iron B", "Iron Lantern"),
		sim("Salt C", "Salt Year"),
		sim("Iron C", "Iron Lantern"),
		sim("Copper A", "Copper Hours"),
	}
	got := Shelves(list)
	names := func(sh Shelf) []string {
		var out []string
		for _, s := range sh.Artists {
			out = append(out, s.Name)
		}
		return out
	}
	if len(got) != 3 {
		t.Fatalf("shelves: %+v", got)
	}
	if got[0].Like != "" || !slices.Equal(names(got[0]), []string{"Mix One", "Mix Two", "Mix Three"}) {
		t.Errorf("first: %q %q", got[0].Like, names(got[0]))
	}
	if got[1].Like != "Iron Lantern" || !slices.Equal(names(got[1]), []string{"Iron A", "Iron B", "Iron C"}) {
		t.Errorf("second: %q %q", got[1].Like, names(got[1]))
	}
	if got[2].Like != "Salt Year" || !slices.Equal(names(got[2]), []string{"Salt A", "Salt B", "Salt C"}) {
		t.Errorf("third: %q %q", got[2].Like, names(got[2]))
	}
}

// An artist's picture comes from Deezer by the artist's ID there, once:
// then from the cache.
func TestArtistPicture(t *testing.T) {
	var asks atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asks.Add(1)
		if r.URL.Path != "/artist/900001/image" || r.URL.Query().Get("size") != "medium" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte("\xff\xd8\xffpicture"))
	}))
	defer srv.Close()
	c := New(Options{UserAgent: "tas-test", CacheDir: t.TempDir(), Deezer: srv.URL, Backoff: time.Millisecond})
	for range 2 {
		b, err := c.ArtistPicture(context.Background(), 900001)
		if err != nil || !strings.HasSuffix(string(b), "picture") {
			t.Fatalf("picture: %q %v", b, err)
		}
	}
	if asks.Load() != 1 {
		t.Errorf("asked %d times", asks.Load())
	}
	if _, err := c.ArtistPicture(context.Background(), 0); err == nil {
		t.Error("no ID: a picture")
	}
}
