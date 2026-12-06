package library

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseLRC(t *testing.T) {
	got := ParseLRC("[ar: Wrenhollow]\n[00:12.50] Lamps in the glasshouse\n[01:02.345][00:20.00]Chorus\n\n[00:30] \nplain line\n[bad] x\n")
	want := []LyricLine{
		{12500 * time.Millisecond, "Lamps in the glasshouse"},
		{20 * time.Second, "Chorus"},
		{30 * time.Second, ""},
		{62345 * time.Millisecond, "Chorus"},
	}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

// fakeLRCLib knows "Lamps in the Glasshouse" by the exact lookup, and
// "Tramlines" only by search: in three editions, of which the 248 s one is
// timed.
func fakeLRCLib(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/api/get":
			if q.Get("track_name") == "Lamps in the Glasshouse" && q.Get("album_name") == "Glasshouse" && q.Get("duration") == "187" {
				w.Write([]byte(`{"id":1,"trackName":"Lamps in the Glasshouse","artistName":"Wrenhollow","duration":187,
					"plainLyrics":"Lamps in the glasshouse","syncedLyrics":"[00:01.00] Lamps in the glasshouse"}`))
				return
			}
			http.NotFound(w, r)
		case "/api/search":
			if q.Get("artist_name") != "Wrenhollow" {
				t.Errorf("search %v", q)
			}
			switch q.Get("track_name") {
			case "Tramlines":
				w.Write([]byte(`[
					{"id":2,"trackName":"Tramlines (live)","artistName":"Wrenhollow","duration":261,"plainLyrics":"live words","syncedLyrics":"[00:05.00] live"},
					{"id":3,"trackName":"Tramlines","artistName":"Wrenhollow","duration":251,"plainLyrics":"words","syncedLyrics":""},
					{"id":4,"trackName":"Tramlines","artistName":"Wrenhollow","duration":248,"plainLyrics":"timed words","syncedLyrics":"[00:10.00] timed words"},
					{"id":5,"trackName":"Tramlines","artistName":"Wrenhollow Tribute","duration":248,"plainLyrics":"x","syncedLyrics":"[00:01.00] x"}]`))
			case "Saltmarsh":
				w.Write([]byte(`[{"id":6,"trackName":"Saltmarsh","artistName":"Wrenhollow","duration":196,"instrumental":true}]`))
			default:
				w.Write([]byte(`[]`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLyrics(t *testing.T) {
	srv := fakeLRCLib(t)
	c := New(Options{UserAgent: "tas-test", LRCLib: srv.URL + "/api", Backoff: time.Millisecond})
	ctx := context.Background()

	l, err := c.Lyrics(ctx, LyricsQuery{Artist: "Wrenhollow", Title: "Lamps in the Glasshouse", Album: "Glasshouse", Duration: 187400 * time.Millisecond})
	if err != nil || l.Plain != "Lamps in the glasshouse" || len(l.Synced) != 1 || l.Synced[0].At != time.Second {
		t.Errorf("exact: %+v, %v", l, err)
	}

	// By search: the edition as long as ours, timed.
	l, err = c.Lyrics(ctx, LyricsQuery{Artist: "Wrenhollow", Title: "Tramlines", Album: "Paper Weather", Duration: 247 * time.Second})
	if err != nil || len(l.Synced) != 1 || l.Synced[0].At != 10*time.Second {
		t.Errorf("by search: %+v, %v", l, err)
	}
	// An edition as long as ours without timing beats a timed one of
	// another length: that timing would not fit.
	l, err = c.Lyrics(ctx, LyricsQuery{Artist: "Wrenhollow", Title: "Tramlines", Duration: 254 * time.Second})
	if err != nil || l.Synced != nil || l.Plain != "words" {
		t.Errorf("as long, untimed: %+v, %v", l, err)
	}
	// A live recording of ours, minutes longer than any edition: the words of
	// the closest, no timing, it would not fit.
	l, err = c.Lyrics(ctx, LyricsQuery{Artist: "Wrenhollow", Title: "Tramlines", Duration: 9 * time.Minute})
	if err != nil || l.Synced != nil || l.Plain != "live words" {
		t.Errorf("no edition as long: %+v, %v", l, err)
	}
	// Length unknown: words, but no timing.
	l, err = c.Lyrics(ctx, LyricsQuery{Artist: "Wrenhollow", Title: "Tramlines"})
	if err != nil || l.Synced != nil || l.Plain == "" {
		t.Errorf("no length: %+v, %v", l, err)
	}

	l, err = c.Lyrics(ctx, LyricsQuery{Artist: "Wrenhollow", Title: "Saltmarsh", Duration: 196 * time.Second})
	if err != nil || !l.Instrumental {
		t.Errorf("instrumental: %+v, %v", l, err)
	}
	for _, q := range []LyricsQuery{{Artist: "Wrenhollow", Title: "Nobody Knows"}, {Title: "Tramlines"}} {
		if _, err := c.Lyrics(ctx, q); !errors.Is(err, ErrNotFound) {
			t.Errorf("%+v: %v", q, err)
		}
	}
}
