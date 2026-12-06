package server_test

import (
	"strings"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine/enginetest"
	"torrent-audio-stream/internal/flacsplit/flactest"
	"torrent-audio-stream/internal/scheduler"
	"torrent-audio-stream/internal/server"
)

func taggedAlbum(t *testing.T) *enginetest.Swarm {
	// 90 s and 125 s at 100 Hz.
	return enginetest.NewSwarm(t, "band_record", []enginetest.File{
		{Path: "01 track one.flac", Data: flactest.Tagged(flactest.Image(9000, 16, 100, 1), "TITLE=Chant", "ARTIST=Band")},
		{Path: "02 track two.flac", Data: flactest.Tagged(flactest.Image(12500, 16, 100, 2), "TITLE=Hymn", "ARTIST=Band")},
	})
}

// An album is cheap to read up front: its headers are fetched as soon as it
// is added, and the playlist gets durations and names from the tags.
func TestHeadsFetchedUpFront(t *testing.T) {
	swarm := taggedAlbum(t)
	e := newEnv(t, scheduler.ModeListened)
	code, rel := e.add(swarm.Torrent)
	if code != 201 {
		t.Fatalf("add: %d", code)
	}
	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		r, _ := e.svc.Release(rel.InfoHash)
		return len(r.Tracks) == 2 && r.Tracks[1].Duration > 0
	}, "headers read")

	_, body := e.get(e.http.URL+"/p/queue.m3u", nil)
	for _, want := range []string{"#EXTINF:90,Band - Chant\n", "#EXTINF:125,Band - Hymn\n"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("playlist lacks %q:\n%s", want, body)
		}
	}
}

// With nothing fetched up front, a header is read once its track has been
// downloaded for playback, and not before.
func TestHeadsReadAfterPlayback(t *testing.T) {
	swarm := taggedAlbum(t)
	e := newEnvWith(t, scheduler.ModeListened, engineDir(t), server.Options{Interval: -1, HeadBudget: -1})
	code, rel := e.add(swarm.Torrent)
	if code != 201 {
		t.Fatalf("add: %d", code)
	}

	e.svc.ScanHeads()
	r, _ := e.svc.Release(rel.InfoHash)
	if d := r.Tracks[0].Duration; d != 0 {
		t.Fatalf("duration %v before anything was downloaded", d)
	}

	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	_, body := e.get(e.http.URL+"/p/queue.m3u", nil)
	urls := playlistURLs(string(body))
	if resp, _ := e.get(urls[0], nil); resp.StatusCode != 200 {
		t.Fatalf("play: %d", resp.StatusCode)
	}
	var tr domain.Track
	waitFor(t, func() bool {
		e.svc.ScanHeads()
		r, _ := e.svc.Release(rel.InfoHash)
		tr = r.Tracks[0]
		return tr.Duration > 0
	}, "header read after playback")
	if tr.Duration != 90*time.Second || tr.Title != "Chant" || tr.Artist != "Band" {
		t.Errorf("track: %+v", tr)
	}
}
