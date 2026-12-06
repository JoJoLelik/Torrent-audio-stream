// SPDX-License-Identifier: LGPL-2.1-or-later
//
// A port of FFmpeg's Monkey's Audio decoder: Copyright (c) 2007 Benjamin
// Zores, based upon libdemac by Dave Chapman, and the FFmpeg developers.
// This package is under the GNU Lesser General Public License 2.1 or later
// (LICENSE in this directory); the rest of tas is under the MIT license.

// Package ape decodes Monkey's Audio (.ape) files, versions 3.80 to 3.99:
// the container and its frames, read at random places, each frame on its
// own. It is a port of FFmpeg's decoder (libavformat/ape.c,
// libavcodec/apedec.c), down to its integer overflows, so that the samples
// come out bit for bit the same.
package ape

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
)

var (
	ErrNotAPE      = errors.New("ape: not a Monkey's Audio file")
	ErrUnsupported = errors.New("ape: unsupported")
	// ErrCorrupt is a frame that does not decode, or whose samples do not
	// match the frame's checksum: a damaged file, or data not downloaded.
	ErrCorrupt = errors.New("ape: corrupt frame")
)

const (
	minVersion = 3800
	maxVersion = 3990

	flag8Bit          = 1
	flagPeakLevel     = 4
	flag24Bit         = 8
	flagSeekElements  = 16
	flagCreateWAVHead = 32
)

// File is the header of an APE file: what its frames hold and where they are.
type File struct {
	Version     int
	Compression int // 1000 fast … 5000 insane
	Channels    int
	Bits        int
	Rate        int
	Samples     int64 // per channel

	flags          int
	blocksPerFrame int64
	frames         []frame
}

// frame is where a frame's data is: pos is aligned to 4 bytes from the first
// frame, and skip is how much of it to skip (bytes, or bits before 3.81).
type frame struct {
	pos, size int64
	skip      int
	blocks    int
}

// Open reads the header and the seek table of an APE file of size bytes.
func Open(r io.ReaderAt, size int64) (*File, error) {
	head, junk, err := readHead(r)
	if err != nil {
		return nil, err
	}
	if len(head) < 32 || string(head[:4]) != "MAC " {
		return nil, ErrNotAPE
	}
	f := &File{Version: int(binary.LittleEndian.Uint16(head[4:]))}
	if f.Version < minVersion || f.Version > maxVersion {
		return nil, fmt.Errorf("%w: version %d.%02d", ErrUnsupported, f.Version/1000, f.Version%1000/10)
	}
	var l layout
	if f.Version >= 3980 {
		l, err = f.readNewHeader(head)
	} else {
		l, err = f.readOldHeader(head)
	}
	if err != nil {
		return nil, err
	}
	l.junk = junk
	l.seekAt += junk
	if err := f.check(l, size); err != nil {
		return nil, err
	}
	f.Samples = l.finalBlocks + (l.totalFrames-1)*f.blocksPerFrame
	if err := f.readFrames(r, l, size); err != nil {
		return nil, err
	}
	return f, nil
}

// layout is where the parts of an APE file are, from its header.
type layout struct {
	junk                                              int64 // an ID3v2 tag before the stream
	descLen, headLen, seekLen, wavHeadLen, wavTailLen int64
	finalBlocks, totalFrames                          int64
	seekAt                                            int64 // the seek table, from the stream's start until Open adds junk
}

// readHead reads the start of the stream, past an ID3v2 tag.
func readHead(r io.ReaderAt) (head []byte, junk int64, err error) {
	head = make([]byte, 4096)
	n, err := r.ReadAt(head, 0)
	if n < 64 && err != nil && !errors.Is(err, io.EOF) {
		return nil, 0, err
	}
	head = head[:n]
	junk = int64(id3Len(head))
	if junk > 0 {
		head = make([]byte, 512)
		n, err = r.ReadAt(head, junk)
		if n < 64 && err != nil && !errors.Is(err, io.EOF) {
			return nil, 0, err
		}
		head = head[:n]
	}
	return head, junk, nil
}

// readNewHeader reads the descriptor and the header of 3.98 and later.
func (f *File) readNewHeader(head []byte) (layout, error) {
	le := binary.LittleEndian
	var l layout
	if len(head) < 52 {
		return l, ErrNotAPE
	}
	l.descLen = int64(le.Uint32(head[8:]))
	l.headLen = int64(le.Uint32(head[12:]))
	l.seekLen = int64(le.Uint32(head[16:]))
	l.wavHeadLen = int64(le.Uint32(head[20:]))
	l.wavTailLen = int64(le.Uint32(head[32:]))
	if l.descLen < 52 || int64(len(head)) < l.descLen+24 {
		return l, ErrNotAPE
	}
	h := head[l.descLen:]
	f.Compression = int(le.Uint16(h[0:]))
	f.flags = int(le.Uint16(h[2:]))
	f.blocksPerFrame = int64(le.Uint32(h[4:]))
	l.finalBlocks = int64(le.Uint32(h[8:]))
	l.totalFrames = int64(le.Uint32(h[12:]))
	f.Bits = int(le.Uint16(h[16:]))
	f.Channels = int(le.Uint16(h[18:]))
	f.Rate = int(le.Uint32(h[20:]))
	l.seekAt = l.descLen + l.headLen
	return l, nil
}

// readOldHeader reads the header before 3.98.
func (f *File) readOldHeader(head []byte) (layout, error) {
	le := binary.LittleEndian
	l := layout{headLen: 32}
	f.Compression = int(le.Uint16(head[6:]))
	f.flags = int(le.Uint16(head[8:]))
	f.Channels = int(le.Uint16(head[10:]))
	f.Rate = int(le.Uint32(head[12:]))
	l.wavHeadLen = int64(le.Uint32(head[16:]))
	l.wavTailLen = int64(le.Uint32(head[20:]))
	l.totalFrames = int64(le.Uint32(head[24:]))
	l.finalBlocks = int64(le.Uint32(head[28:]))
	at := 32
	if f.flags&flagPeakLevel != 0 {
		at += 4
		l.headLen += 4
	}
	if f.flags&flagSeekElements != 0 {
		if len(head) < at+4 {
			return l, ErrNotAPE
		}
		l.seekLen = int64(le.Uint32(head[at:])) * 4
		l.headLen += 4
	} else {
		l.seekLen = l.totalFrames * 4
	}
	switch {
	case f.flags&flag8Bit != 0:
		f.Bits = 8
	case f.flags&flag24Bit != 0:
		f.Bits = 24
	default:
		f.Bits = 16
	}
	switch {
	case f.Version >= 3950:
		f.blocksPerFrame = 73728 * 4
	case f.Version >= 3900 || f.Version >= 3800 && f.Compression >= 4000:
		f.blocksPerFrame = 73728
	default:
		f.blocksPerFrame = 9216
	}
	l.seekAt = l.headLen
	if f.flags&flagCreateWAVHead == 0 {
		l.seekAt += l.wavHeadLen
	}
	return l, nil
}

// check refuses a header this decoder cannot read, or one that cannot be.
func (f *File) check(l layout, size int64) error {
	switch {
	case l.totalFrames == 0 || f.blocksPerFrame == 0:
		return fmt.Errorf("%w: no frames", ErrNotAPE)
	case l.seekLen/4 < l.totalFrames:
		return fmt.Errorf("%w: %d seek entries for %d frames", ErrNotAPE, l.seekLen/4, l.totalFrames)
	case f.Channels < 1 || f.Channels > 2:
		return fmt.Errorf("%w: %d channels", ErrUnsupported, f.Channels)
	case f.Bits != 8 && f.Bits != 16 && f.Bits != 24:
		return fmt.Errorf("%w: %d bits", ErrUnsupported, f.Bits)
	case f.Rate <= 0:
		return ErrNotAPE
	case f.Compression%1000 != 0 || f.Compression == 0 || f.Compression > 5000 ||
		f.Version < 3930 && f.Compression == 5000:
		return fmt.Errorf("%w: compression level %d", ErrNotAPE, f.Compression)
	case l.totalFrames > size/4:
		return fmt.Errorf("%w: %d frames in %d bytes", ErrNotAPE, l.totalFrames, size)
	}
	return nil
}

// readFrames reads the seek table into where each frame is.
func (f *File) readFrames(r io.ReaderAt, l layout, size int64) error {
	le := binary.LittleEndian
	totalFrames := l.totalFrames
	table := make([]byte, totalFrames*4)
	if _, err := r.ReadAt(table, l.seekAt); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	first := l.junk + l.descLen + l.headLen + l.seekLen + l.wavHeadLen
	if f.Version < 3810 {
		first += totalFrames
	}
	f.frames = make([]frame, totalFrames)
	f.frames[0] = frame{pos: first, blocks: int(f.blocksPerFrame)}
	for i := int64(1); i < totalFrames; i++ {
		pos := int64(le.Uint32(table[i*4:])) + l.junk
		f.frames[i] = frame{pos: pos, blocks: int(f.blocksPerFrame), skip: int((pos - first) & 3)}
		f.frames[i-1].size = pos - f.frames[i-1].pos
	}
	last := &f.frames[totalFrames-1]
	last.blocks = int(l.finalBlocks)
	if final := size - last.pos - l.wavTailLen; final > 0 {
		last.size = final - final&3
	} else {
		last.size = l.finalBlocks * 8
	}
	for i := range f.frames {
		fr := &f.frames[i]
		fr.pos -= int64(fr.skip)
		fr.size += int64(fr.skip)
		if fr.size <= 0 || fr.size > 1<<30 {
			return fmt.Errorf("%w: frame %d of %d bytes", ErrNotAPE, i, fr.size)
		}
		fr.size = (fr.size + 3) &^ 3
	}
	if f.Version < 3810 {
		// A table of bit offsets after the seek table (FFmpeg skips the extra
		// seek entries as bytes).
		bits := make([]byte, totalFrames)
		if _, err := r.ReadAt(bits, l.seekAt+totalFrames*4+(l.seekLen/4-totalFrames)); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		for i := range f.frames {
			if i > 0 && bits[i] != 0 {
				f.frames[i-1].size += 4
			}
			f.frames[i].skip = f.frames[i].skip<<3 + int(bits[i])
		}
	}
	return nil
}

// id3Len is the length of an ID3v2 tag at the start of b, 0 if none.
func id3Len(b []byte) int {
	if len(b) < 10 || string(b[:3]) != "ID3" {
		return 0
	}
	n := int(b[6]&0x7f)<<21 | int(b[7]&0x7f)<<14 | int(b[8]&0x7f)<<7 | int(b[9]&0x7f) + 10
	if b[5]&0x10 != 0 {
		n += 10
	}
	return n
}

// Decode decodes the samples from from to to (per channel, to excluded) and
// hands them to emit in runs, a slice per channel, signed, Bits wide. emit
// must not keep the slices. Only the frames holding them are read.
func (f *File) Decode(r io.ReaderAt, from, to int64, emit func([][]int32) error) error {
	if to > f.Samples {
		to = f.Samples
	}
	if from < 0 || from >= to {
		return nil
	}
	d := newDecoder(f)
	var buf []byte
	for k := from / f.blocksPerFrame; k < int64(len(f.frames)) && k*f.blocksPerFrame < to; k++ {
		fr := f.frames[k]
		need := int(fr.size)
		if f.Version < 3950 {
			need += 2 // older versions read two bytes past the frame
		}
		if cap(buf) < need {
			buf = make([]byte, need)
		}
		buf = buf[:need]
		clear(buf)
		n, err := r.ReadAt(buf[:fr.size], fr.pos)
		// The last frame's size is a guess and may run past the end.
		last := k == int64(len(f.frames))-1
		short := (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) && last && n > 0
		if err != nil && !short {
			return fmt.Errorf("ape: frame %d: %w", k, err)
		}
		// The frame is little-endian 32-bit words, read as big-endian bytes.
		for i := 0; i+4 <= int(fr.size); i += 4 {
			buf[i], buf[i+1], buf[i+2], buf[i+3] = buf[i+3], buf[i+2], buf[i+1], buf[i]
		}
		out, err := d.frame(buf, fr)
		if err != nil {
			return fmt.Errorf("frame %d: %w", k, err)
		}
		start := k * f.blocksPerFrame
		lo, hi := max(from-start, 0), min(to-start, int64(fr.blocks))
		run := make([][]int32, f.Channels)
		for c := range run {
			run[c] = out[c][lo:hi]
		}
		if err := emit(run); err != nil {
			return err
		}
	}
	return nil
}

// crcBytes adds a sample, as FFmpeg writes it out, to a frame's checksum.
func crcBytes(crc uint32, v int32, bits int, b *[3]byte) uint32 {
	switch bits {
	case 8:
		b[0] = byte(v + 0x80)
		return crc32.Update(crc, crc32.IEEETable, b[:1])
	case 16:
		b[0], b[1] = byte(v), byte(v>>8)
		return crc32.Update(crc, crc32.IEEETable, b[:2])
	default:
		b[0], b[1], b[2] = byte(v), byte(v>>8), byte(v>>16)
		return crc32.Update(crc, crc32.IEEETable, b[:3])
	}
}
