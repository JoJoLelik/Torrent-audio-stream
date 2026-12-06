// Package flacsplit cuts a track out of a FLAC album image without decoding:
// the track is a FLAC file of its own whose header is new and whose frames
// are the image's frames, renumbered from zero.
//
// A track takes the frames that start inside it, so a cut is accurate to a
// frame (4096 samples, under 0.1 s) and consecutive tracks add up to the
// image exactly, with nothing doubled and nothing lost.
//
// Renumbering changes the frame header (the number is a variable-length code)
// and so both checksums of every frame, but the length of each frame changes
// by an amount known from the numbers alone. The size of the track, and where
// any of its frames lies in it, are therefore known as soon as its first and
// last frames are found in the image; nothing in between has to be read.
//
// Only images with a fixed block size are supported, which is what the
// reference encoder and every common ripper write.
package flacsplit

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
)

var ErrUnsupported = errors.New("flacsplit: unsupported FLAC stream")

// Image is the parsed header of an album image plus the frame positions
// found so far. It is safe for concurrent use and does not hold the data:
// every method that reads takes the source.
type Image struct {
	size       int64
	audioStart int64
	block      int64  // samples per frame
	total      uint64 // samples in the image
	frames     int64  // frames in the image
	streamInfo [34]byte
	maxFrame   int64 // bound for a frame's length when scanning

	mu    sync.Mutex
	known map[int64]int64 // frame number -> offset in the image
}

// Open reads the metadata of a FLAC image.
func Open(src io.ReaderAt, size int64) (*Image, error) {
	var magic [4]byte
	if _, err := src.ReadAt(magic[:], 0); err != nil {
		return nil, err
	}
	if string(magic[:]) != "fLaC" {
		return nil, fmt.Errorf("%w: not FLAC", ErrUnsupported)
	}
	img := &Image{size: size, known: map[int64]int64{}}
	off := int64(4)
	var seek []byte
	for last := false; !last; {
		var h [4]byte
		if _, err := src.ReadAt(h[:], off); err != nil {
			return nil, fmt.Errorf("metadata: %w", err)
		}
		last = h[0]&0x80 != 0
		typ := h[0] & 0x7f
		n := int64(h[1])<<16 | int64(h[2])<<8 | int64(h[3])
		off += 4
		switch typ {
		case 0:
			if n != 34 {
				return nil, fmt.Errorf("%w: STREAMINFO of %d bytes", ErrUnsupported, n)
			}
			if _, err := src.ReadAt(img.streamInfo[:], off); err != nil {
				return nil, err
			}
		case 3:
			seek = make([]byte, n)
			if _, err := src.ReadAt(seek, off); err != nil {
				return nil, err
			}
		}
		off += n
		if off > size {
			return nil, fmt.Errorf("%w: metadata past the end", ErrUnsupported)
		}
	}
	img.audioStart = off

	si := img.streamInfo[:]
	minBlock, maxBlock := binary.BigEndian.Uint16(si[0:]), binary.BigEndian.Uint16(si[2:])
	if minBlock != maxBlock || minBlock < 16 {
		return nil, fmt.Errorf("%w: variable block size %d..%d", ErrUnsupported, minBlock, maxBlock)
	}
	img.block = int64(maxBlock)
	img.total = binary.BigEndian.Uint64(si[10:18]) & (1<<36 - 1)
	if img.total == 0 {
		return nil, fmt.Errorf("%w: unknown length", ErrUnsupported)
	}
	img.frames = (int64(img.total) + img.block - 1) / img.block
	img.maxFrame = int64(si[7])<<16 | int64(si[8])<<8 | int64(si[9])
	if img.maxFrame == 0 {
		// Unknown: the largest a frame can be is a verbatim one.
		channels := int64(si[12]>>1&7) + 1
		bps := int64(si[12]&1)<<4 | int64(si[13]>>4) + 1
		img.maxFrame = img.block*channels*bps/8 + 64
	}

	img.known[0] = img.audioStart
	for p := seek; len(p) >= 18; p = p[18:] {
		sample := binary.BigEndian.Uint64(p)
		if sample == ^uint64(0) || int64(sample)%img.block != 0 {
			continue // placeholder, or not at a frame start
		}
		img.known[int64(sample)/img.block] = img.audioStart + int64(binary.BigEndian.Uint64(p[8:]))
	}
	return img, nil
}

// Rate is the sample rate of the image.
func (img *Image) Rate() int {
	si := img.streamInfo[:]
	return int(si[10])<<12 | int(si[11])<<4 | int(si[12]>>4)
}

// Samples is the length of the image in samples.
func (img *Image) Samples() uint64 { return img.total }

// Tags go into the track's VORBIS_COMMENT block.
type Tags struct {
	Title, Artist, Album string
	Number               int
}

// Part is one track cut from an image.
type Part struct {
	img         *Image
	first, end  int64 // frame numbers, end exclusive
	offFirst    int64 // offset of the first frame in the image
	offEnd      int64 // offset just past the last frame
	header      []byte
	size        int64
	seekSamples []int64 // frame numbers of the seek points, for tests
}

// Cut makes a track of the samples [start, end) of the image; end 0 means to
// the end of the image. It reads the image around both ends of the track, at
// the same time, so src must allow concurrent reads.
func (img *Image) Cut(src io.ReaderAt, start, end uint64, tags Tags) (*Part, error) {
	if end == 0 || end > img.total {
		end = img.total
	}
	first := (int64(start) + img.block - 1) / img.block
	last := (int64(end) + img.block - 1) / img.block // exclusive
	if first >= last {
		return nil, fmt.Errorf("flacsplit: empty track %d..%d", start, end)
	}
	// On a torrent each end is likely a piece of its own still to download.
	var (
		wg     sync.WaitGroup
		offEnd int64
		errEnd error
	)
	wg.Go(func() { offEnd, errEnd = img.frameOffset(src, last) })
	offFirst, err := img.frameOffset(src, first)
	wg.Wait()
	if err == nil {
		err = errEnd
	}
	if err != nil {
		return nil, err
	}
	p := &Part{img: img, first: first, end: last, offFirst: offFirst, offEnd: offEnd}
	p.header = p.buildHeader(tags)
	p.size = p.vOff(last, offEnd)
	return p, nil
}

// Size is the length of the track file.
func (p *Part) Size() int64 { return p.size }

// Begin is where the track's first frame is in the image.
func (p *Part) Begin() int64 { return p.offFirst }

// Samples is the length of the track in samples.
func (p *Part) Samples() uint64 {
	n := uint64(p.end-p.first) * uint64(p.img.block)
	if p.end == p.img.frames {
		n -= uint64(p.img.frames)*uint64(p.img.block) - p.img.total
	}
	return n
}

// vOff is where frame n, found at offset off in the image, starts in the
// track file.
func (p *Part) vOff(n, off int64) int64 {
	return int64(len(p.header)) + (off - p.offFirst) + p.delta(n)
}

// delta is how much longer the frames before n are in the track than in the
// image, from renumbering alone.
func (p *Part) delta(n int64) int64 {
	var d int64
	for j := p.first; j < n; j++ {
		d += int64(codeLen(uint64(j-p.first)) - codeLen(uint64(j)))
	}
	return d
}

func (p *Part) buildHeader(tags Tags) []byte {
	var b bytes.Buffer
	b.WriteString("fLaC")

	si := p.img.streamInfo
	// Frame sizes change by a byte or two and the MD5 is of the whole image:
	// both become "unknown".
	clear(si[4:10])
	clear(si[18:34])
	samples := p.Samples()
	si[13] = si[13]&0xF0 | byte(samples>>32&0x0F)
	binary.BigEndian.PutUint32(si[14:18], uint32(samples))
	block(&b, 0, false, si[:])

	// Seek points every ~10 s, at the image's own known frames that fall
	// inside the track: their offsets in the track follow from arithmetic.
	p.img.mu.Lock()
	var pts []int64
	for n := range p.img.known {
		if n >= p.first && n < p.end {
			pts = append(pts, n)
		}
	}
	p.img.mu.Unlock()
	sort.Slice(pts, func(i, j int) bool { return pts[i] < pts[j] })
	if len(pts) > 0 {
		var st bytes.Buffer
		step := 10 * int64(p.img.Rate()) / p.img.block
		lastPt := int64(-1 << 62)
		for _, n := range pts {
			if n != p.first && n-lastPt < step {
				continue
			}
			lastPt = n
			p.seekSamples = append(p.seekSamples, n)
		}
		// The header holds the seek table, so its length must be fixed before
		// the offsets inside it can be written: offsets are relative to the
		// first frame, which keeps them independent of the header.
		for _, n := range p.seekSamples {
			p.img.mu.Lock()
			off := p.img.known[n]
			p.img.mu.Unlock()
			var pt [18]byte
			binary.BigEndian.PutUint64(pt[0:], uint64((n-p.first)*p.img.block))
			binary.BigEndian.PutUint64(pt[8:], uint64(off-p.offFirst+p.delta(n)))
			binary.BigEndian.PutUint16(pt[16:], uint16(p.img.block))
			st.Write(pt[:])
		}
		block(&b, 3, false, st.Bytes())
	}

	var vc bytes.Buffer
	vendor := "torrent-audio-stream flacsplit"
	binary.Write(&vc, binary.LittleEndian, uint32(len(vendor)))
	vc.WriteString(vendor)
	var comments []string
	add := func(k, v string) {
		if v != "" {
			comments = append(comments, k+"="+v)
		}
	}
	add("TITLE", tags.Title)
	add("ARTIST", tags.Artist)
	add("ALBUM", tags.Album)
	if tags.Number > 0 {
		add("TRACKNUMBER", fmt.Sprint(tags.Number))
	}
	binary.Write(&vc, binary.LittleEndian, uint32(len(comments)))
	for _, c := range comments {
		binary.Write(&vc, binary.LittleEndian, uint32(len(c)))
		vc.WriteString(c)
	}
	block(&b, 4, true, vc.Bytes())
	return b.Bytes()
}

func block(b *bytes.Buffer, typ byte, last bool, body []byte) {
	if last {
		typ |= 0x80
	}
	n := len(body)
	b.Write([]byte{typ, byte(n >> 16), byte(n >> 8), byte(n)})
	b.Write(body)
}

// walkBytes is how far from a frame already known another one is reached by
// walking from frame to frame; farther ones are looked for. Walking reads
// every byte in between, which on a torrent means downloading it: without a
// seek table, the last track of an image would need the whole image.
var walkBytes int64 = 1 << 20

// frameOffset returns where frame n starts in the image; n == frames gives
// the end of the last frame. A frame far from any known one is looked for:
// a frame header carries its number, so a guess by proportion between the
// known frames around n, and a scan for the first frame after the guess,
// give a known frame close to n in a read or two. From there it walks.
func (img *Image) frameOffset(src io.ReaderAt, n int64) (int64, error) {
	if n < 0 || n > img.frames {
		return 0, fmt.Errorf("flacsplit: frame %d of %d", n, img.frames)
	}
	sc := &scanner{src: src, img: img}
	var from, off int64
	for range 16 {
		var to, toOff int64
		var exact bool
		from, off, to, toOff, exact = img.around(n)
		if exact {
			return off, nil
		}
		est := off + (n-from)*(toOff-off)/(to-from)
		if est-off <= walkBytes {
			break
		}
		k, o, err := img.probe(sc, max(off, est-walkBytes/4))
		if err != nil || k <= from || k >= to {
			break // nothing better than walking
		}
		img.remember(k, o)
	}
	for k := from; k < n; k++ {
		next, err := sc.frameEnd(off, k)
		if err != nil {
			return 0, fmt.Errorf("frame %d at %d: %w", k, off, err)
		}
		off = next
		img.remember(k+1, off)
	}
	return off, nil
}

// around returns the nearest known frames at or before n and after it; past
// the last known one, the end of the file stands for the end of the audio.
// exact means frame n itself is known, at off.
func (img *Image) around(n int64) (from, off, to, toOff int64, exact bool) {
	img.mu.Lock()
	defer img.mu.Unlock()
	if o, ok := img.known[n]; ok {
		return n, o, n, o, true
	}
	from, to, toOff = -1, img.frames+1, img.size
	for k, o := range img.known {
		if k <= n && k > from {
			from, off = k, o
		}
		if k > n && k < to {
			to, toOff = k, o
		}
	}
	return from, off, to, toOff, false
}

// probe finds the first frame that starts at or after off: a header with a
// valid CRC-8 whose frame ends with a valid CRC-16 and is followed by the
// header of the next frame. Audio data is full of sync codes; the checks
// leave none of them.
func (img *Image) probe(sc *scanner, off int64) (int64, int64, error) {
	b, err := sc.read(off, min(window, img.size-off))
	if err != nil {
		return 0, 0, err
	}
	b = append([]byte(nil), b...) // frameEnd moves the scanner's window
	for i := 0; i+1 < len(b); i++ {
		if b[i] != 0xFF || b[i+1] != 0xF8 {
			continue
		}
		h, ok := parseHeader(b[i:])
		if !ok || int64(h.number) >= img.frames {
			continue
		}
		if _, err := sc.frameEnd(off+int64(i), int64(h.number)); err == nil {
			return int64(h.number), off + int64(i), nil
		}
	}
	return 0, 0, fmt.Errorf("no frame in %d bytes at %d", len(b), off)
}

func (img *Image) remember(n, off int64) {
	img.mu.Lock()
	img.known[n] = off
	img.mu.Unlock()
}

// NewReader returns the track file, reading frames from src as needed.
func (p *Part) NewReader(src io.ReaderAt) io.ReadSeeker {
	return &reader{p: p, sc: &scanner{src: src, img: p.img}}
}

type reader struct {
	p   *Part
	sc  *scanner
	pos int64

	// The frame in buf, as it appears in the track file.
	bufN    int64
	bufVOff int64
	buf     []byte
	// Where the frame after it starts in the image.
	nextOff int64
}

func (r *reader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		offset += r.pos
	case io.SeekEnd:
		offset += r.p.size
	default:
		return 0, errors.New("flacsplit: bad whence")
	}
	if offset < 0 {
		return 0, errors.New("flacsplit: negative position")
	}
	r.pos = offset
	return offset, nil
}

func (r *reader) Read(b []byte) (int, error) {
	p := r.p
	if r.pos >= p.size {
		return 0, io.EOF
	}
	if h := int64(len(p.header)); r.pos < h {
		n := copy(b, p.header[r.pos:])
		r.pos += int64(n)
		return n, nil
	}
	if r.buf == nil || r.pos < r.bufVOff || r.pos >= r.bufVOff+int64(len(r.buf)) {
		if err := r.load(); err != nil {
			return 0, err
		}
	}
	n := copy(b, r.buf[r.pos-r.bufVOff:])
	r.pos += int64(n)
	return n, nil
}

// load puts the frame holding r.pos into buf.
func (r *reader) load() error {
	p := r.p
	var n, off int64
	if r.buf != nil && r.pos == r.bufVOff+int64(len(r.buf)) {
		n, off = r.bufN+1, r.nextOff // playing on
	} else {
		// Guess the frame by proportion, a little early, and walk on.
		span := p.size - int64(len(p.header))
		n = p.first + (r.pos-int64(len(p.header)))*(p.end-p.first)/max(span, 1) - 2
		n = min(max(n, p.first), p.end-1)
		var err error
		for {
			if off, err = p.img.frameOffset(r.sc.src, n); err != nil {
				return err
			}
			if n == p.first || p.vOff(n, off) <= r.pos {
				break
			}
			n = max(p.first, n-16)
		}
	}
	for {
		end, err := r.sc.frameEnd(off, n)
		if err != nil {
			return fmt.Errorf("frame %d: %w", n, err)
		}
		p.img.remember(n+1, end)
		v := p.vOff(n, off)
		nv := v + (end - off) + int64(codeLen(uint64(n-p.first))-codeLen(uint64(n)))
		if r.pos < nv || n+1 >= p.end {
			frame, err := r.sc.read(off, end-off)
			if err != nil {
				return err
			}
			r.buf, err = renumber(frame, uint64(n-p.first))
			if err != nil {
				return fmt.Errorf("frame %d: %w", n, err)
			}
			r.bufN, r.bufVOff, r.nextOff = n, v, end
			return nil
		}
		n, off = n+1, end
	}
}
