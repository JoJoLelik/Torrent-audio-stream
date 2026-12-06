package server

import (
	"bytes"
	"io"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
)

func TestPlaying(t *testing.T) {
	now := time.Date(2026, 10, 13, 20, 0, 0, 0, time.UTC)
	s := &Service{}
	s.opts.Now = func() time.Time { return now }
	const size = 4 << 20
	data := make([]byte, size)
	track := domain.Track{InfoHash: "h", FileIndex: 1, Title: "Old Stones", Size: size, Duration: 200 * time.Second}
	open := func(t domain.Track) io.ReadSeekCloser {
		return s.listened(nopCloser{bytes.NewReader(data)}, "h", t, nil, size)
	}
	read := func(r io.ReadSeekCloser, at, n int64) {
		if _, err := r.Seek(at, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		if _, err := io.CopyN(io.Discard, r, n); err != nil {
			t.Fatal(err)
		}
	}
	want := func(what string, title string, pos time.Duration) {
		t.Helper()
		p, ok := s.Playing()
		switch {
		case title == "" && ok:
			t.Errorf("%s: playing %s at %v, want nothing", what, p.Track.Title, p.Position)
		case title != "" && (!ok || p.Track.Title != title || p.Position != pos):
			t.Errorf("%s: %+v %v, want %s at %v", what, p, ok, title, pos)
		}
	}

	want("nothing read", "", 0)
	r := open(track)
	read(r, 0, 64<<10)
	want("a look at the header", "", 0)
	read(r, 64<<10, 1<<20)
	now = now.Add(30 * time.Second)
	want("playing", "Old Stones", 30*time.Second)

	// The next track's header read ahead does not take its place.
	next := domain.Track{InfoHash: "h", FileIndex: 2, Title: "Low Ember", Size: size, Duration: 300 * time.Second}
	read(open(next), 0, 100<<10)
	want("next track's header", "Old Stones", 30*time.Second)

	// The player reads on, waits for data too long and asks again from where
	// it stopped (AIMP after 5 s): the same play.
	read(r, 64<<10+1<<20, 256<<10)
	now = now.Add(5 * time.Second)
	read(open(track), 64<<10+1<<20+256<<10, 512<<10)
	want("reconnect", "Old Stones", 35*time.Second)

	// A seek to the middle.
	read(open(track), size/2, 512<<10)
	want("seek", "Old Stones", 100*time.Second)
	now = now.Add(20 * time.Second)
	want("after the seek", "Old Stones", 120*time.Second)

	// Past the end: nothing plays.
	now = now.Add(90 * time.Second)
	want("over", "", 0)

	// A whole album image from one URL: the part by the position.
	parts := []domain.Track{
		{InfoHash: "h", FileIndex: 3, Number: 1, Title: "One", End: 60 * time.Second, Duration: 60 * time.Second},
		{InfoHash: "h", FileIndex: 3, Number: 2, Title: "Two", Start: 60 * time.Second, Duration: 90 * time.Second},
	}
	whole := domain.Track{InfoHash: "h", FileIndex: 3, Size: size, Duration: 150 * time.Second}
	read(s.listened(nopCloser{bytes.NewReader(data)}, "h", whole, parts, size), 0, 1<<20)
	now = now.Add(70 * time.Second)
	want("image", "Two", 10*time.Second)
}
