// Package flactest writes small but valid FLAC files for tests: stereo,
// 16-bit, verbatim frames of random samples with a fixed block size.
package flactest

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
)

// Image returns a FLAC file of the given length in samples. rate is only
// written to STREAMINFO, so a low rate keeps a long file small.
func Image(samples, block, rate int, seed uint64) []byte {
	rng := rand.New(rand.NewPCG(seed, seed+1))
	var audio bytes.Buffer
	maxFrame := 0
	for n, left := 0, samples; left > 0; n++ {
		s := min(block, left)
		left -= s
		f := frame(n, s, rng)
		maxFrame = max(maxFrame, len(f))
		audio.Write(f)
	}
	var b bytes.Buffer
	b.WriteString("fLaC")
	si := make([]byte, 34)
	binary.BigEndian.PutUint16(si[0:], uint16(block))
	binary.BigEndian.PutUint16(si[2:], uint16(block))
	si[7], si[8], si[9] = byte(maxFrame>>16), byte(maxFrame>>8), byte(maxFrame)
	binary.BigEndian.PutUint64(si[10:], uint64(rate)<<44|1<<41|15<<36|uint64(samples))
	b.Write([]byte{0x80, 0, 0, 34}) // last metadata block, STREAMINFO
	b.Write(si)
	b.Write(audio.Bytes())
	return b.Bytes()
}

func frame(n, samples int, rng *rand.Rand) []byte {
	// Rate from STREAMINFO, explicit 16-bit block size, stereo, 16 bit.
	f := []byte{0xFF, 0xF8, 7 << 4, 0x18}
	f = append(f, number(uint64(n))...)
	f = append(f, byte((samples-1)>>8), byte(samples-1))
	f = append(f, crc8(f))
	for range 2 {
		f = append(f, 0x02) // VERBATIM subframe
		for range samples {
			f = append(f, byte(rng.Uint32()), byte(rng.Uint32()))
		}
	}
	c := crc16(f)
	return append(f, byte(c>>8), byte(c))
}

func number(n uint64) []byte {
	if n < 0x80 {
		return []byte{byte(n)}
	}
	l := 2
	for n >= 1<<(5*l+1) {
		l++
	}
	b := make([]byte, l)
	for i := l - 1; i > 0; i-- {
		b[i] = 0x80 | byte(n&0x3F)
		n >>= 6
	}
	b[0] = byte(uint16(0xFF00)>>l) | byte(n)
	return b
}

func crc8(b []byte) byte {
	var c byte
	for _, x := range b {
		c ^= x
		for range 8 {
			if c&0x80 != 0 {
				c = c<<1 ^ 0x07
			} else {
				c <<= 1
			}
		}
	}
	return c
}

func crc16(b []byte) uint16 {
	var c uint16
	for _, x := range b {
		c ^= uint16(x) << 8
		for range 8 {
			if c&0x8000 != 0 {
				c = c<<1 ^ 0x8005
			} else {
				c <<= 1
			}
		}
	}
	return c
}

// Tagged returns a FLAC file made by Image with a Vorbis comment after its
// STREAMINFO. fields are "KEY=value".
func Tagged(img []byte, fields ...string) []byte {
	var vc bytes.Buffer
	put := func(s string) {
		binary.Write(&vc, binary.LittleEndian, uint32(len(s)))
		vc.WriteString(s)
	}
	put("flactest")
	binary.Write(&vc, binary.LittleEndian, uint32(len(fields)))
	for _, f := range fields {
		put(f)
	}
	n := vc.Len()
	var b bytes.Buffer
	b.Write(img[:4+4+34])
	b.Bytes()[4] &^= 0x80 // STREAMINFO is no longer the last block
	b.Write([]byte{0x80 | 4, byte(n >> 16), byte(n >> 8), byte(n)})
	b.Write(vc.Bytes())
	b.Write(img[4+4+34:])
	return b.Bytes()
}
