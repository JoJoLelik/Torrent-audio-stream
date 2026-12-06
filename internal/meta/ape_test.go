package meta

import (
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

func TestReadAPE(t *testing.T) {
	// A synthetic image, the first 0x50 bytes: a 52-byte descriptor (version
	// 3990, a seek table for 523 frames, a made-up MD5), the 24-byte header
	// (73728 blocks per frame, 523 frames, the last of 41000 blocks, 16 bits,
	// 2 channels, 44100 Hz) and the first seek table entry.
	modern, _ := hex.DecodeString(strings.ReplaceAll(
		"4d414320 960f 0000 34000000 18000000 2c080000 2c000000 00e1f505 00000000 00000000"+
			" 00112233445566778899aabbccddeeff"+
			" d007 0000 00200100 28a00000 0b020000 1000 0200 44ac0000"+
			" a4080000", " ", ""))
	got, err := ReadAPE(modern)
	frame := time.Duration(73728 * uint64(time.Second) / 44100)
	want := HeadInfo{Duration: time.Duration((522*73728 + 41000) * uint64(time.Second) / 44100), Frame: frame, Bits: 16, Rate: 44100}
	if err != nil || got != want {
		t.Errorf("modern: %+v, %v; want %+v", got, err, want)
	}
	if got.Duration.Round(time.Second) != 874*time.Second {
		t.Errorf("modern: %v", got.Duration)
	}

	// Before 3.98 the header follows the magic: version 3970, so 73728*4
	// blocks per frame, as Monkey's Audio and FFmpeg have it from 3.95.
	old := []byte("MAC \x82\x0f\xd0\x07\x00\x00\x02\x00\x44\xac\x00\x00" +
		"\x00\x00\x00\x00\x00\x00\x00\x00\x0a\x00\x00\x00\x00\x10\x00\x00")
	got, err = ReadAPE(old)
	want = HeadInfo{Duration: time.Duration((9*73728*4 + 4096) * uint64(time.Second) / 44100), Frame: time.Duration(4 * 73728 * uint64(time.Second) / 44100), Bits: 16, Rate: 44100}
	if err != nil || got != want {
		t.Errorf("old: %+v, %v; want %+v", got, err, want)
	}

	for _, bad := range [][]byte{nil, []byte("MAC "), []byte("fLaC...."), modern[:60]} {
		if _, err := ReadAPE(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}
