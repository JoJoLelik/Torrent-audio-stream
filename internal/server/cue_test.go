package server_test

import (
	"bytes"
	"strings"
	"testing"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine/enginetest"
	"torrent-audio-stream/internal/flacsplit"
	"torrent-audio-stream/internal/flacsplit/flactest"
	"torrent-audio-stream/internal/scheduler"
)

// An album ripped to one FLAC file with a sheet: the release first shows the
// image as one track, then the sheet is downloaded and the image becomes its
// tracks, each served as a FLAC file of its own. The image's header tells
// the last track where it ends.
func TestCueSplitsImage(t *testing.T) {
	sheet := "PERFORMER \"Band\"\r\nTITLE \"Record\"\r\nFILE \"Band - Record.wav\" WAVE\r\n" +
		"  TRACK 01 AUDIO\r\n    TITLE \"Intro\"\r\n    INDEX 01 00:00:00\r\n" +
		"  TRACK 02 AUDIO\r\n    TITLE \"Song\"\r\n    INDEX 01 01:30:00\r\n" +
		"  TRACK 03 AUDIO\r\n    TITLE \"Outro\"\r\n    INDEX 01 04:00:37\r\n"
	// Five minutes at 100 Hz in frames of 16 samples.
	const rate, block, samples = 100, 16, 300 * 100
	swarm := enginetest.NewSwarm(t, "Band - Record", []enginetest.File{
		{Path: "Band - Record.flac", Data: flactest.Image(samples, block, rate, 1)},
		{Path: "Band - Record.cue", Data: []byte(sheet)},
	})
	e := newEnv(t, scheduler.ModeListened)
	code, rel := e.add(swarm.Torrent)
	if code != 201 {
		t.Fatalf("add: %d", code)
	}
	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}

	var r domain.Release
	waitFor(t, func() bool {
		r, _ = e.svc.Release(rel.InfoHash)
		return len(r.Tracks) == 3 && r.Tracks[2].Duration > 0
	}, "image split into three tracks, its header read")
	for i, want := range []string{"Intro", "Song", "Outro"} {
		tr := r.Tracks[i]
		if tr.Title != want || tr.Number != i+1 || tr.Artist != "Band" || tr.Album != "Record" || tr.FileIndex != r.Tracks[0].FileIndex {
			t.Errorf("track %d: %+v", i, tr)
		}
	}

	_, body := e.get(e.http.URL+"/p/queue.m3u", nil)
	m3u := string(body)
	if strings.Contains(m3u, "EXTVLCOPT") {
		t.Errorf("FLAC parts carry VLC options:\n%s", m3u)
	}
	for _, want := range []string{"#EXTINF:90,Band - Intro\n", "#EXTINF:150,Band - Song\n", "#EXTINF:60,Band - Outro\n"} {
		if !strings.Contains(m3u, want) {
			t.Errorf("playlist lacks %q:\n%s", want, m3u)
		}
	}
	urls := playlistURLs(m3u)
	if len(urls) != 3 || !strings.Contains(urls[1], "/c/"+rel.InfoHash+"/") || !strings.HasSuffix(urls[1], "/2/02.%20Song.flac") {
		t.Fatalf("urls: %v", urls)
	}

	// Each part is a FLAC file of its own, and the three hold every sample
	// of the image exactly once.
	var total uint64
	for i, u := range urls {
		resp, data := e.get(u, nil)
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "audio/flac" {
			t.Fatalf("part %d: %d %s", i+1, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		img, err := flacsplit.Open(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatalf("part %d is not FLAC: %v", i+1, err)
		}
		total += img.Samples()
		if i == 1 {
			// 90 s to 240.49 s, to the frame.
			if s := img.Samples(); s < 15049-block || s > 15049+block {
				t.Errorf("part 2 has %d samples", s)
			}
		}
	}
	if total != samples {
		t.Errorf("parts hold %d samples, the image %d", total, samples)
	}
}
