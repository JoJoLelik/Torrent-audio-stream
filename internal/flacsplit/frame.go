package flacsplit

import (
	"errors"
	"fmt"
	"io"
)

// frameHeader is what is needed of a FLAC frame header to renumber it.
type frameHeader struct {
	number   uint64
	numStart int // offset of the coded frame number
	numLen   int
	length   int // whole header including its CRC-8
}

const maxHeader = 16 // 4 fixed bytes, up to 7 of number, 2 + 2 optional, CRC-8

// parseHeader reads a fixed-block-size frame header at the start of b.
func parseHeader(b []byte) (frameHeader, bool) {
	if len(b) < 6 || b[0] != 0xFF || b[1] != 0xF8 {
		return frameHeader{}, false
	}
	bs, rate := b[2]>>4, b[2]&0x0F
	ch, bits := b[3]>>4, b[3]>>1&7
	if bs == 0 || rate == 15 || ch > 10 || bits == 3 || b[3]&1 != 0 {
		return frameHeader{}, false
	}
	num, n, ok := decodeNumber(b[4:])
	if !ok {
		return frameHeader{}, false
	}
	l := 4 + n
	switch bs {
	case 6:
		l++
	case 7:
		l += 2
	}
	switch rate {
	case 12:
		l++
	case 13, 14:
		l += 2
	}
	if len(b) < l+1 || crc8(b[:l]) != b[l] {
		return frameHeader{}, false
	}
	return frameHeader{number: num, numStart: 4, numLen: n, length: l + 1}, true
}

// renumber returns the frame with a new frame number and both checksums
// recomputed. The rest of the frame is copied as is.
func renumber(frame []byte, number uint64) ([]byte, error) {
	h, ok := parseHeader(frame)
	if !ok || len(frame) < h.length+2 {
		return nil, errors.New("not a frame")
	}
	code := encodeNumber(number)
	out := make([]byte, 0, len(frame)+len(code)-h.numLen)
	out = append(out, frame[:h.numStart]...)
	out = append(out, code...)
	out = append(out, frame[h.numStart+h.numLen:h.length-1]...)
	out = append(out, crc8(out))
	out = append(out, frame[h.length:len(frame)-2]...)
	c := crc16(0, out)
	return append(out, byte(c>>8), byte(c)), nil
}

// codeLen is the length of n in FLAC's UTF-8-like coding.
func codeLen(n uint64) int {
	switch {
	case n < 1<<7:
		return 1
	case n < 1<<11:
		return 2
	case n < 1<<16:
		return 3
	case n < 1<<21:
		return 4
	case n < 1<<26:
		return 5
	case n < 1<<31:
		return 6
	}
	return 7
}

func encodeNumber(n uint64) []byte {
	l := codeLen(n)
	if l == 1 {
		return []byte{byte(n)}
	}
	b := make([]byte, l)
	for i := l - 1; i > 0; i-- {
		b[i] = 0x80 | byte(n&0x3F)
		n >>= 6
	}
	b[0] = byte(uint16(0xFF00)>>l) | byte(n)
	return b
}

func decodeNumber(b []byte) (uint64, int, bool) {
	if len(b) == 0 {
		return 0, 0, false
	}
	c := b[0]
	var l int
	var n uint64
	switch {
	case c&0x80 == 0:
		return uint64(c), 1, true
	case c&0xE0 == 0xC0:
		l, n = 2, uint64(c&0x1F)
	case c&0xF0 == 0xE0:
		l, n = 3, uint64(c&0x0F)
	case c&0xF8 == 0xF0:
		l, n = 4, uint64(c&0x07)
	case c&0xFC == 0xF8:
		l, n = 5, uint64(c&0x03)
	case c&0xFE == 0xFC:
		l, n = 6, uint64(c&0x01)
	case c == 0xFE:
		l, n = 7, 0
	default:
		return 0, 0, false
	}
	if len(b) < l {
		return 0, 0, false
	}
	for _, x := range b[1:l] {
		if x&0xC0 != 0x80 {
			return 0, 0, false
		}
		n = n<<6 | uint64(x&0x3F)
	}
	return n, l, true
}

// scanner finds frame boundaries in an image. It reads the image in windows
// much larger than a frame: walking from frame to frame is many small reads
// of nearby data, and on a torrent every read has a cost of its own.
type scanner struct {
	src io.ReaderAt
	img *Image

	win    []byte
	winOff int64
}

var window int64 = 256 << 10 // a var for tests

// read returns n bytes at off. The slice may share memory with the window
// and is valid until the next read.
func (s *scanner) read(off, n int64) ([]byte, error) {
	if off >= s.winOff && off+n <= s.winOff+int64(len(s.win)) {
		return s.win[off-s.winOff : off-s.winOff+n], nil
	}
	l := min(max(n, window), s.img.size-off)
	if l < n {
		return nil, io.ErrUnexpectedEOF
	}
	b := make([]byte, l)
	got, err := s.src.ReadAt(b, off)
	if int64(got) < n {
		if err == nil || err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	s.win, s.winOff = b[:got], off
	return b[:n], nil
}

// frameEnd returns where frame number n, starting at off, ends. A frame ends
// where the bytes so far carry a valid CRC-16 and the next frame's header
// follows with number n+1. The last frame has no next one: it ends at the end
// of the image if the checksum holds there (anything after it is a tag), or
// else at the last point where the checksum holds.
func (s *scanner) frameEnd(off, n int64) (int64, error) {
	limit := min(s.img.maxFrame+maxHeader, s.img.size-off)
	b, err := s.read(off, limit)
	if err != nil {
		return 0, err
	}
	h, ok := parseHeader(b)
	if !ok || int64(h.number) != n {
		return 0, fmt.Errorf("no frame %d at %d", n, off)
	}
	lastFrame := n == s.img.frames-1
	found := int64(-1)
	crc := crc16(0, b[:h.length]) // CRC-16 of b[:i-2]
	for i := h.length + 2; i <= len(b); i++ {
		if crc == uint16(b[i-2])<<8|uint16(b[i-1]) {
			if !lastFrame {
				if nh, ok := parseHeader(b[i:]); ok && int64(nh.number) == n+1 {
					return off + int64(i), nil
				}
			} else {
				found = off + int64(i)
			}
		}
		crc = crc16(crc, b[i-2:i-1])
	}
	if found >= 0 {
		return found, nil
	}
	return 0, fmt.Errorf("end of frame %d not found", n)
}

var crc8Table, crc16Table = func() ([256]byte, [256]uint16) {
	var t8 [256]byte
	var t16 [256]uint16
	for i := range 256 {
		c := byte(i)
		for range 8 {
			if c&0x80 != 0 {
				c = c<<1 ^ 0x07
			} else {
				c <<= 1
			}
		}
		t8[i] = c
		w := uint16(i) << 8
		for range 8 {
			if w&0x8000 != 0 {
				w = w<<1 ^ 0x8005
			} else {
				w <<= 1
			}
		}
		t16[i] = w
	}
	return t8, t16
}()

func crc8(b []byte) byte {
	var c byte
	for _, x := range b {
		c = crc8Table[c^x]
	}
	return c
}

func crc16(c uint16, b []byte) uint16 {
	for _, x := range b {
		c = c<<8 ^ crc16Table[byte(c>>8)^x]
	}
	return c
}
