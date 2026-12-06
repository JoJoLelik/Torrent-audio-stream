// SPDX-License-Identifier: LGPL-2.1-or-later
//
// A port of FFmpeg's Monkey's Audio decoder: Copyright (c) 2007 Benjamin
// Zores, based upon libdemac by Dave Chapman, and the FFmpeg developers.
// This package is under the GNU Lesser General Public License 2.1 or later
// (LICENSE in this directory); the rest of tas is under the MIT license.

package ape

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// padded reads zeros past the end of a file.
type padded struct{ r io.ReaderAt }

func (p padded) ReadAt(b []byte, off int64) (int, error) {
	n, err := p.r.ReadAt(b, off)
	if err == io.EOF {
		clear(b[n:])
		return len(b), nil
	}
	return n, err
}

// pcm decodes a whole file, as far as its frames are whole, into
// little-endian interleaved samples, as ffmpeg's s16le/s24le write them.
func pcm(t *testing.T, path string) ([]byte, *File, error) {
	t.Helper()
	fh, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	st, _ := fh.Stat()
	f, err := Open(fh, st.Size())
	if err != nil {
		return nil, nil, err
	}
	var src io.ReaderAt = fh
	if strings.Contains(path, "-cut") {
		// Cut inside its first frame: zeros after the end, no checksum.
		src = padded{fh}
		checkCRC = false
		defer func() { checkCRC = true }()
	}
	var out bytes.Buffer
	err = f.Decode(src, 0, f.Samples, func(run [][]int32) error {
		for i := range run[0] {
			for c := range run {
				v := run[c][i]
				switch f.Bits {
				case 8:
					out.WriteByte(byte(v + 0x80))
				case 16:
					out.Write([]byte{byte(v), byte(v >> 8)})
				default:
					out.Write([]byte{byte(v), byte(v >> 8), byte(v >> 16)})
				}
			}
		}
		return nil
	})
	return out.Bytes(), f, err
}

// The samples of APE files, bit for bit what ffmpeg decodes. The files are
// in $TAS_APE_DIR (FFmpeg's own test samples of APE do), and
// ffmpeg must be on PATH; some are cut short, so only their whole frames
// are compared.
func TestAgainstFFmpeg(t *testing.T) {
	dir := os.Getenv("TAS_APE_DIR")
	ff, err := exec.LookPath("ffmpeg")
	if dir == "" || err != nil {
		t.Skip("needs $TAS_APE_DIR and ffmpeg")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.ape"))
	if len(files) == 0 {
		t.Skip("no .ape files in $TAS_APE_DIR")
	}
	for _, p := range files {
		t.Run(filepath.Base(p), func(t *testing.T) {
			got, f, err := pcm(t, p)
			if f == nil {
				t.Fatalf("open: %v", err)
			}
			if err != nil && !errors.Is(err, ErrCorrupt) {
				t.Logf("decode stopped: %v", err)
			}
			format := map[int]string{8: "u8", 16: "s16le", 24: "s24le"}[f.Bits]
			cmd := exec.CommandContext(t.Context(), ff, "-v", "error", "-i", p, "-f", format, "-")
			want, _ := cmd.Output()
			n := min(len(got), len(want))
			t.Logf("version %d, level %d, %d bits, %d ch: ours %d bytes, ffmpeg %d (%v)",
				f.Version, f.Compression, f.Bits, f.Channels, len(got), len(want), err)
			if n == 0 {
				t.Fatal("nothing decoded")
			}
			if i := firstDiff(got[:n], want[:n]); i >= 0 {
				t.Fatalf("differ at byte %d of %d", i, n)
			}
		})
	}
}

func firstDiff(a, b []byte) int {
	for i := range a {
		if a[i] != b[i] {
			return i
		}
	}
	return -1
}
