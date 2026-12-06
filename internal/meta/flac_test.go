package meta

import (
	"bytes"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/flacsplit/flactest"
)

func TestReadFLAC(t *testing.T) {
	// 90 s at 100 Hz.
	img := flactest.Image(9000, 16, 100, 1)
	tagged := flactest.Tagged(img, "title=Chant", "ARTIST=Band", "artist=Other", "Album=Record", "COMMENT=x")
	id3 := append([]byte("ID3\x04\x00\x00\x00\x00\x00\x05abcde"), tagged...)
	tests := []struct {
		name string
		head []byte
		want HeadInfo
	}{
		{"bare", img[:100], HeadInfo{Duration: 90 * time.Second, Bits: 16, Rate: 100}},
		{"tags", tagged, HeadInfo{Duration: 90 * time.Second, Bits: 16, Rate: 100, Title: "Chant", Artist: "Band", Album: "Record"}},
		{"behind ID3v2", id3, HeadInfo{Duration: 90 * time.Second, Bits: 16, Rate: 100, Title: "Chant", Artist: "Band", Album: "Record"}},
		// The tags do not fit in what was read: the duration is still there.
		{"cut short", tagged[:60], HeadInfo{Duration: 90 * time.Second, Bits: 16, Rate: 100}},
		{"album artist", flactest.Tagged(img, "ALBUMARTIST=Band"), HeadInfo{Duration: 90 * time.Second, Bits: 16, Rate: 100, Artist: "Band"}},
	}
	for _, tt := range tests {
		got, err := ReadFLAC(tt.head)
		if err != nil || got != tt.want {
			t.Errorf("%s: %+v, %v; want %+v", tt.name, got, err, tt.want)
		}
	}
	for _, bad := range [][]byte{nil, []byte("ID3"), []byte("RIFF....WAVE"), img[:20]} {
		if _, err := ReadFLAC(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	if !bytes.Equal(tagged[len(tagged)-len(img)+42:], img[42:]) {
		t.Error("Tagged changed the audio")
	}
}

func TestWithHead(t *testing.T) {
	info := HeadInfo{Duration: 300 * time.Second, Title: "Tag title", Artist: "Tag artist", Album: "Tag album"}

	got := WithHead(domain.Track{Title: "path title", Album: "Dir album"}, info)
	if got.Duration != info.Duration || got.Title != "Tag title" || got.Artist != "Tag artist" || got.Album != "Dir album" {
		t.Errorf("track: %+v", got)
	}

	// Parts of an image keep the sheet's names and get their own length.
	mid := domain.Track{Title: "Song", Start: 60 * time.Second, End: 200 * time.Second}
	if got := WithHead(mid, info); got.Duration != 140*time.Second || got.Title != "Song" || got.Artist != "" {
		t.Errorf("middle part: %+v", got)
	}
	last := domain.Track{Title: "Outro", Start: 200 * time.Second}
	if got := WithHead(last, info); got.Duration != 100*time.Second || got.Length() != 100*time.Second {
		t.Errorf("last part: %+v", got)
	}
}
