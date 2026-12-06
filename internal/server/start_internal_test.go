package server

import (
	"bytes"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/flacsplit/flactest"
)

// Where a track starts in its file: a whole file and the first part of an
// image at once, another part once it is cut, at its first frame.
func TestTrackStart(t *testing.T) {
	const rate, block, samples = 100, 16, 300 * 100
	data := flactest.Image(samples, block, rate, 1)
	s := &Service{}
	whole := domain.Track{InfoHash: "h", FileIndex: 1}
	first := domain.Track{InfoHash: "h", FileIndex: 2, Number: 1, End: 90 * time.Second}
	second := domain.Track{InfoHash: "h", FileIndex: 2, Number: 2, Start: 90 * time.Second, End: 240 * time.Second}

	for _, tr := range []domain.Track{whole, first} {
		if off, ok := s.trackStart(tr); !ok || off != 0 {
			t.Errorf("track %+v starts at %d, %v; want 0", tr, off, ok)
		}
	}
	if _, ok := s.trackStart(second); ok {
		t.Fatal("a part not cut yet has a start")
	}
	p, err := s.cut(bytes.NewReader(data), int64(len(data)), second)
	if err != nil {
		t.Fatal(err)
	}
	off, ok := s.trackStart(second)
	if !ok || off != p.Begin() || off <= 0 || off >= int64(len(data)) {
		t.Fatalf("part 2 starts at %d, %v; its first frame is at %d", off, ok, p.Begin())
	}
	// 90 s of 300 s: the frame is about that far into the audio.
	if want := int64(len(data)) * 90 / 300; off < want*9/10 || off > want*11/10 {
		t.Errorf("part 2 starts at %d of %d bytes, want about %d", off, len(data), want)
	}
}
