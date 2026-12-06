package flacsplit

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"testing"
)

// A synthetic image: stereo 16-bit verbatim frames of 16 samples, 160 Hz in
// STREAMINFO so that 10 s is 100 frames, 2300 frames so that frame numbers
// cross both 128 and 2048, a short last frame, and audio data full of fake
// frame sync codes.
const (
	testBlock  = 16
	testRate   = 160
	testFrames = 2300
	testLast   = 5 // samples in the last frame
)

type image struct {
	data     []byte
	frames   [][]byte // each whole frame as written
	payloads [][]byte // each frame without header and CRC-16
	offsets  []int64
}

func frame(n int, samples int, rng *rand.Rand) (whole, payload []byte) {
	h := []byte{0xFF, 0xF8, 0, 0x18} // rate from STREAMINFO, stereo, 16 bit
	// Explicit 16-bit block size (code 7) for every frame keeps the test
	// encoder simple and still exercises the optional header bytes.
	h[2] = 7 << 4
	extra := []byte{byte((samples - 1) >> 8), byte(samples - 1)}
	h = append(h, encodeNumber(uint64(n))...)
	h = append(h, extra...)
	h = append(h, crc8(h))
	for range 2 {
		payload = append(payload, 0x02) // VERBATIM subframe
		for range samples {
			if rng.IntN(8) == 0 {
				payload = append(payload, 0xFF, 0xF8) // a fake sync code
			} else {
				payload = append(payload, byte(rng.Uint32()), byte(rng.Uint32()))
			}
		}
	}
	whole = append(h, payload...)
	c := crc16(0, whole)
	return append(whole, byte(c>>8), byte(c)), payload
}

func buildImage(t *testing.T, seekEvery int) *image {
	t.Helper()
	rng := rand.New(rand.NewPCG(1, 2))
	img := &image{}
	var audio bytes.Buffer
	maxF := 0
	total := uint64(0)
	for n := range testFrames {
		samples := testBlock
		if n == testFrames-1 {
			samples = testLast
		}
		w, p := frame(n, samples, rng)
		img.offsets = append(img.offsets, int64(audio.Len()))
		img.frames = append(img.frames, w)
		img.payloads = append(img.payloads, p)
		audio.Write(w)
		maxF = max(maxF, len(w))
		total += uint64(samples)
	}

	var b bytes.Buffer
	b.WriteString("fLaC")
	si := make([]byte, 34)
	binary.BigEndian.PutUint16(si[0:], testBlock)
	binary.BigEndian.PutUint16(si[2:], testBlock)
	si[7], si[8], si[9] = byte(maxF>>16), byte(maxF>>8), byte(maxF)
	// rate (20 bits) | channels-1 (3) | bps-1 (5) | total (36)
	v := uint64(testRate)<<44 | uint64(1)<<41 | uint64(15)<<36 | total
	binary.BigEndian.PutUint64(si[10:], v)
	si[20] = 0xAB // part of an MD5
	block(&b, 0, false, si)
	if seekEvery > 0 {
		var st bytes.Buffer
		for n := 0; n < testFrames; n += seekEvery {
			var pt [18]byte
			binary.BigEndian.PutUint64(pt[0:], uint64(n*testBlock))
			binary.BigEndian.PutUint64(pt[8:], uint64(img.offsets[n]))
			binary.BigEndian.PutUint16(pt[16:], testBlock)
			st.Write(pt[:])
		}
		ph := make([]byte, 18)
		binary.BigEndian.PutUint64(ph, ^uint64(0)) // placeholder point
		st.Write(ph)
		block(&b, 3, false, st.Bytes())
	}
	block(&b, 1, true, make([]byte, 100)) // padding
	start := int64(b.Len())
	for i := range img.offsets {
		img.offsets[i] += start
	}
	b.Write(audio.Bytes())
	b.WriteString("TAG trailing junk") // as if an ID3v1 tag followed
	img.data = b.Bytes()
	return img
}

// checkTrack parses a track file and checks it holds exactly the frames
// [first, end) of the image, renumbered, with valid checksums.
func checkTrack(t *testing.T, img *image, track []byte, first, end int, tags Tags) {
	t.Helper()
	if string(track[:4]) != "fLaC" {
		t.Fatal("no fLaC")
	}
	off := 4
	var seek []byte
	var comments string
	samples := uint64(0)
	for last := false; !last; {
		h := track[off : off+4]
		last = h[0]&0x80 != 0
		n := int(h[1])<<16 | int(h[2])<<8 | int(h[3])
		body := track[off+4 : off+4+n]
		switch h[0] & 0x7f {
		case 0:
			samples = binary.BigEndian.Uint64(body[10:18]) & (1<<36 - 1)
			if !bytes.Equal(body[18:], make([]byte, 16)) || !bytes.Equal(body[4:10], make([]byte, 6)) {
				t.Errorf("MD5 or frame sizes kept: %x", body)
			}
		case 3:
			seek = body
		case 4:
			comments = string(body)
		}
		off += 4 + n
	}
	audioStart := off

	wantSamples := uint64(end-first) * testBlock
	if end == testFrames {
		wantSamples -= testBlock - testLast
	}
	if samples != wantSamples {
		t.Errorf("STREAMINFO samples %d, want %d", samples, wantSamples)
	}
	for _, want := range []string{"TITLE=" + tags.Title, "ARTIST=" + tags.Artist} {
		if !strings.Contains(comments, want) {
			t.Errorf("comments %q lack %q", comments, want)
		}
	}

	starts := map[int64]int{}
	for k := 0; k < end-first; k++ {
		h, ok := parseHeader(track[off:])
		if !ok || h.number != uint64(k) {
			t.Fatalf("frame %d at %d: header %+v ok=%v", k, off, h, ok)
		}
		starts[int64(off-audioStart)] = k
		p := img.payloads[first+k]
		if !bytes.Equal(track[off+h.length:off+h.length+len(p)], p) {
			t.Fatalf("frame %d payload differs", k)
		}
		l := h.length + len(p)
		if c := crc16(0, track[off:off+l]); c != uint16(track[off+l])<<8|uint16(track[off+l+1]) {
			t.Fatalf("frame %d CRC-16", k)
		}
		off += l + 2
	}
	if off != len(track) {
		t.Fatalf("track has %d bytes, frames end at %d", len(track), off)
	}
	for p := seek; len(p) >= 18; p = p[18:] {
		s, o := binary.BigEndian.Uint64(p), int64(binary.BigEndian.Uint64(p[8:]))
		if k, ok := starts[o]; !ok || uint64(k)*testBlock != s {
			t.Errorf("seek point %d -> %d is not a frame start (%d, %v)", s, o, k, ok)
		}
	}
}

func readAll(t *testing.T, r io.Reader) []byte {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCut(t *testing.T) {
	for _, seekEvery := range []int{100, 0} {
		img := buildImage(t, seekEvery)
		src := bytes.NewReader(img.data)
		cases := []struct {
			start, end  uint64
			first, last int
		}{
			{0, 100 * testBlock, 0, 100},                                  // from the start, on frame borders
			{100*testBlock + 1, 2100*testBlock + 3, 101, 2101},            // mid-frame on both ends, across 128 and 2048
			{2000 * testBlock, 0, 2000, testFrames},                       // to the end, short last frame
			{(testFrames - 1) * testBlock, 0, testFrames - 1, testFrames}, // the last frame alone
		}
		for _, c := range cases {
			im, err := Open(src, int64(len(img.data)))
			if err != nil {
				t.Fatal(err)
			}
			tags := Tags{Title: "Song", Artist: "Band", Album: "Record", Number: 3}
			p, err := im.Cut(src, c.start, c.end, tags)
			if err != nil {
				t.Fatalf("cut %d..%d: %v", c.start, c.end, err)
			}
			track := readAll(t, p.NewReader(src))
			if int64(len(track)) != p.Size() {
				t.Fatalf("cut %d..%d: read %d bytes, size %d", c.start, c.end, len(track), p.Size())
			}
			checkTrack(t, img, track, c.first, c.last, tags)
		}
	}
}

// Consecutive tracks cover the image exactly once.
func TestCutsCoverImage(t *testing.T) {
	img := buildImage(t, 100)
	src := bytes.NewReader(img.data)
	im, err := Open(src, int64(len(img.data)))
	if err != nil {
		t.Fatal(err)
	}
	bounds := []uint64{0, 777, 5000, 20011, 36000, 0}
	next := 0
	for i := 0; i+1 < len(bounds); i++ {
		p, err := im.Cut(src, bounds[i], bounds[i+1], Tags{Title: "x", Artist: "y"})
		if err != nil {
			t.Fatal(err)
		}
		if int(p.first) != next {
			t.Fatalf("track %d starts at frame %d, want %d", i, p.first, next)
		}
		next = int(p.end)
	}
	if next != testFrames {
		t.Fatalf("tracks end at frame %d of %d", next, testFrames)
	}
}

// Reading from anywhere gives the same bytes as reading from the start, on
// a fresh image too, where nothing but the seek table is known.
func TestSeek(t *testing.T) {
	for _, seekEvery := range []int{100, 0} {
		img := buildImage(t, seekEvery)
		src := bytes.NewReader(img.data)
		open := func() *Part {
			im, err := Open(src, int64(len(img.data)))
			if err != nil {
				t.Fatal(err)
			}
			p, err := im.Cut(src, 300*testBlock, 2200*testBlock, Tags{Title: "t", Artist: "a"})
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
		whole := readAll(t, open().NewReader(src))
		rng := rand.New(rand.NewPCG(3, 4))
		for range 200 {
			r := open().NewReader(src)
			pos := rng.Int64N(int64(len(whole)))
			if _, err := r.Seek(pos, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 3000)
			n, err := io.ReadFull(r, buf)
			if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatal(err)
			}
			if !bytes.Equal(buf[:n], whole[pos:pos+int64(n)]) {
				t.Fatalf("seek table every %d: bytes at %d differ", seekEvery, pos)
			}
		}
	}
}

func TestUnsupported(t *testing.T) {
	img := buildImage(t, 0)
	data := bytes.Clone(img.data)
	binary.BigEndian.PutUint16(data[8:], testBlock/2) // min block != max block
	if _, err := Open(bytes.NewReader(data), int64(len(data))); !errors.Is(err, ErrUnsupported) {
		t.Errorf("variable block size: %v", err)
	}
	if _, err := Open(strings.NewReader("ID3 not flac"), 12); !errors.Is(err, ErrUnsupported) {
		t.Errorf("not flac: %v", err)
	}
}

func TestNumberCoding(t *testing.T) {
	for _, n := range []uint64{0, 127, 128, 2047, 2048, 65535, 65536, 1<<21 - 1, 1 << 21, 1<<31 - 1, 1 << 31, 1<<36 - 1} {
		b := encodeNumber(n)
		got, l, ok := decodeNumber(b)
		if !ok || got != n || l != len(b) || l != codeLen(n) {
			t.Errorf("%d: %x -> %d, %d, %v", n, b, got, l, ok)
		}
	}
}

// countingReader counts the bytes read, as a stand-in for what a torrent
// would have to download.
type countingReader struct {
	r io.ReaderAt
	n atomic.Int64
}

func (c *countingReader) ReadAt(b []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(b, off)
	c.n.Add(int64(n))
	return n, err
}

// With no seek table, a track in the middle is found by looking for its
// frames, not by walking the image from the start; with fake sync codes all
// over the audio, the cuts are the same.
func TestCutLooksForFrames(t *testing.T) {
	defer func(w, b int64) { window, walkBytes = w, b }(window, walkBytes)
	window, walkBytes = 1<<10, 4<<10

	img := buildImage(t, 0)
	src := &countingReader{r: bytes.NewReader(img.data)}
	im, err := Open(src, int64(len(img.data)))
	if err != nil {
		t.Fatal(err)
	}
	tags := Tags{Title: "Song", Artist: "Band"}
	p, err := im.Cut(src, 1500*testBlock, 1600*testBlock, tags)
	if err != nil {
		t.Fatal(err)
	}
	cut := src.n.Load()
	checkTrack(t, img, readAll(t, p.NewReader(src)), 1500, 1600, tags)
	if cut > int64(len(img.data))/8 {
		t.Errorf("cutting read %d bytes of a %d-byte image", cut, len(img.data))
	}

	TestCut(t)
	TestCutsCoverImage(t)
	TestSeek(t)
}
