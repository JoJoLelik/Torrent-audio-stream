// SPDX-License-Identifier: LGPL-2.1-or-later
//
// A port of FFmpeg's Monkey's Audio decoder: Copyright (c) 2007 Benjamin
// Zores, based upon libdemac by Dave Chapman, and the FFmpeg developers.
// This package is under the GNU Lesser General Public License 2.1 or later
// (LICENSE in this directory); the rest of tas is under the MIT license.

package ape

import (
	"crypto/md5"
	"errors"
	"fmt"
	"os"
	"testing"
)

// testdata/chord.ape is a synthetic chord with noise, stereo, 16 bit, three
// frames encoded by Monkey's Audio 13.28 at "normal" (-c2000), the file cut
// after the second like one not downloaded to the end.
const sample = "testdata/chord.ape"

func open(t *testing.T) (*os.File, *File) {
	t.Helper()
	fh, err := os.Open(sample)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fh.Close() })
	st, _ := fh.Stat()
	f, err := Open(fh, st.Size())
	if err != nil {
		t.Fatal(err)
	}
	return fh, f
}

func s16(run [][]int32, out []byte) []byte {
	for i := range run[0] {
		for c := range run {
			out = append(out, byte(run[c][i]), byte(run[c][i]>>8))
		}
	}
	return out
}

// Its two frames decode to what ffmpeg makes of them, frame checksums and
// all.
func TestDecode(t *testing.T) {
	fh, f := open(t)
	if f.Version != 3990 || f.Compression != 2000 || f.Rate != 44100 || f.Channels != 2 || f.Bits != 16 {
		t.Fatalf("header %+v", f)
	}
	var pcm []byte
	if err := f.Decode(fh, 0, 2*73728, func(run [][]int32) error { pcm = s16(run, pcm); return nil }); err != nil {
		t.Fatal(err)
	}
	// The source WAV's first two frames, and what ffmpeg makes of them.
	if got := fmt.Sprintf("%x", md5.Sum(pcm)); got != "530f66cbda80da0a0e547541bf091843" {
		t.Errorf("md5 %s of %d bytes", got, len(pcm))
	}
}

// Any stretch decodes to the same samples as the whole, across a frame's
// end too; the frames past it are not read.
func TestDecodeStretch(t *testing.T) {
	fh, f := open(t)
	var all []byte
	if err := f.Decode(fh, 0, 2*73728, func(run [][]int32) error { all = s16(run, all); return nil }); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]int64{{0, 1}, {44100, 88200}, {73727, 73729}, {100000, 2 * 73728}} {
		var got []byte
		if err := f.Decode(fh, c[0], c[1], func(run [][]int32) error { got = s16(run, got); return nil }); err != nil {
			t.Fatal(err)
		}
		if string(got) != string(all[c[0]*4:c[1]*4]) {
			t.Errorf("%d..%d: not the same samples", c[0], c[1])
		}
	}
	// The third frame is not in the file.
	err := f.Decode(fh, 2*73728, 2*73728+1, func([][]int32) error { return nil })
	if err == nil {
		t.Error("decoded a frame that is not there")
	}
}

// A damaged frame is found out by its checksum.
func TestCorrupt(t *testing.T) {
	data, err := os.ReadFile(sample)
	if err != nil {
		t.Fatal(err)
	}
	data[50000] ^= 0x10
	f, err := Open(bytesAt(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	err = f.Decode(bytesAt(data), 0, 100, func([][]int32) error { return nil })
	if !errors.Is(err, ErrCorrupt) {
		t.Errorf("damaged frame: %v", err)
	}
}

type bytesAt []byte

func (b bytesAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(b)) {
		return 0, os.ErrClosed
	}
	n := copy(p, b[off:])
	if n < len(p) {
		return n, errors.New("short")
	}
	return n, nil
}

func TestNotAPE(t *testing.T) {
	if _, err := Open(bytesAt(make([]byte, 100)), 100); !errors.Is(err, ErrNotAPE) {
		t.Errorf("zeros: %v", err)
	}
}
