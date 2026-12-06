package playlistimport

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

const embedHTML = `<!DOCTYPE html><html><head><title>x</title></head><body><div id="__next"></div>
<script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"state":{"data":{"entity":{
 "type":"playlist","name":"Road trip","uri":"spotify:playlist:0123456789abcdefABCDEF","subtitle":"someone",
 "trackList":[
  {"uri":"spotify:track:1","title":"Salt and Ash","subtitle":"Iron Lantern,` + " " + `Grey Harbor","duration":245000},
  {"uri":"spotify:track:2","title":"Rain","subtitle":"Grey Harbor","duration":200000}
 ]}}}},"__N_SSP":true},"page":"/embed/playlist/[id]"}</script></body></html>`

func TestEmbedLink(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path
		if r.URL.Path == "/embed/playlist/0123456789abcdefABCDEF" {
			w.Write([]byte(embedHTML))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	l := &embedLink{HTTP: srv.Client(), URL: srv.URL}

	for _, u := range []string{
		"https://open.spotify.com/playlist/0123456789abcdefABCDEF?si=abc",
		"https://open.spotify.com/embed/playlist/0123456789abcdefABCDEF",
		"https://open.spotify.com/intl-ru/playlist/0123456789abcdefABCDEF",
		"spotify:playlist:0123456789abcdefABCDEF",
	} {
		lists, err := l.Fetch(context.Background(), u)
		if err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		if len(lists) != 1 || lists[0].Name != "Road trip" || len(lists[0].Tracks) != 2 {
			t.Fatalf("%s: %+v", u, lists)
		}
		if tr := lists[0].Tracks[0]; tr.Title != "Salt and Ash" || tr.Artist != "Iron Lantern, Grey Harbor" {
			t.Errorf("%s: track %+v", u, tr)
		}
	}
	if _, err := l.Fetch(context.Background(), "https://example.com/playlist/0123456789abcdefABCDEF"); !errors.Is(err, ErrBadLink) {
		t.Errorf("foreign link: %v", err)
	}
	if _, err := l.Fetch(context.Background(), "https://open.spotify.com/playlist/0000000000000000000000"); err == nil || got != "/embed/playlist/0000000000000000000000" {
		t.Errorf("missing playlist: %v, asked %s", err, got)
	}
	if Links(srv.Client()) == nil {
		t.Error("no link reader registered")
	}
}
