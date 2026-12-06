package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine/enginetest"
	"torrent-audio-stream/internal/library"
	"torrent-audio-stream/internal/scheduler"
	"torrent-audio-stream/internal/server"
)

const tideMBID = "5c1e9a2b-7d3f-4b8a-9e6c-2f0a1b3c4d5e"

// A release is matched to its album in the library in the background; the
// album shows up in the API, and the library's lengths in the playlist for
// files that have no header to tell them.
func TestAlbumsFromLibrary(t *testing.T) {
	mb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ws/2/release-group":
			w.Write([]byte(`{"release-groups":[{"id":"` + tideMBID + `","score":100,"title":"Tidewater Letters","primary-type":"Album",
				"first-release-date":"2004-10","artist-credit":[{"name":"Black Meridian"}],"tags":[{"count":2,"name":"dream pop"}]}]}`))
		case "/ws/2/release":
			var tracks []string
			for i, ms := range []string{"61000", "62000", "63000", "64000"} {
				tracks = append(tracks, `{"position":`+string(rune('1'+i))+`,"title":"t","length":`+ms+`}`)
			}
			w.Write([]byte(`{"releases":[{"id":"rel","status":"Official","media":[{"position":1,"tracks":[` + strings.Join(tracks, ",") + `]}]}]}`))
		case "/release-group/" + tideMBID + "/front-250":
			w.Write([]byte("\xff\xd8\xff\xe0 jpeg"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mb.Close()
	lib := library.New(library.Options{CacheDir: t.TempDir(), UserAgent: "tas-test", MusicBrainz: mb.URL + "/ws/2", CoverArt: mb.URL})

	swarm := enginetest.NewSwarm(t, "Black Meridian - Tidewater Letters (2004) [FLAC]", album())
	e := newEnvWith(t, scheduler.ModeListened, engineDir(t), server.Options{Interval: -1, HeadBudget: -1, Library: lib})
	_, rel := e.add(swarm.Torrent)

	var got struct {
		Albums []domain.Album `json:"albums"`
		Tracks []domain.Track `json:"tracks"`
	}
	waitFor(t, func() bool {
		_, body := e.get(e.http.URL+"/api/releases/"+rel.InfoHash, nil)
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		return len(got.Albums) > 0
	}, "the album is found")
	a := got.Albums[0]
	if a.MBID != tideMBID || a.Title != "Tidewater Letters" || a.Year != 2004 || a.Dir != "." || len(a.Tracks) != 4 || a.Genres[0] != "dream pop" {
		t.Errorf("album %+v", a)
	}
	if got.Tracks[0].Duration != 61*time.Second || got.Tracks[3].Duration != 64*time.Second {
		t.Errorf("durations %v %v", got.Tracks[0].Duration, got.Tracks[3].Duration)
	}
	_, m3u := e.get(rel.Playlist, nil)
	if !strings.Contains(string(m3u), "#EXTINF:61,Black Meridian - First") {
		t.Errorf("playlist without the library's length:\n%s", m3u)
	}
	if resp, body := e.get(e.http.URL+"/api/covers/"+tideMBID, nil); resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/jpeg" || len(body) == 0 {
		t.Errorf("cover: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
}
