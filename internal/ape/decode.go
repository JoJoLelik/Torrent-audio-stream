// SPDX-License-Identifier: LGPL-2.1-or-later
//
// A port of FFmpeg's Monkey's Audio decoder: Copyright (c) 2007 Benjamin
// Zores, based upon libdemac by Dave Chapman, and the FFmpeg developers.
// This package is under the GNU Lesser General Public License 2.1 or later
// (LICENSE in this directory); the rest of tas is under the MIT license.

package ape

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// The decoder below follows libavcodec/apedec.c function by function; its
// names are kept in the comments. Integer types follow the C ones: where C
// relies on unsigned wrap-around, Go's wrapping arithmetic does the same.

const (
	frameMonoSilence   = 1
	frameStereoSilence = 3
	framePseudoStereo  = 4

	historySize   = 512
	predictorSize = 50

	yDelayA = 18 + 8*4
	yDelayB = 18 + 8*3
	xDelayA = 18 + 8*2
	xDelayB = 18 + 8

	yAdaptA = 18
	xAdaptA = 14
	yAdaptB = 10
	xAdaptB = 5

	// blocksPerLoop is how many samples FFmpeg decodes at a time: the 24-bit
	// predictor decides how to round per such run.
	blocksPerLoop = 4608

	levelFast      = 1000
	levelHigh      = 3000
	levelExtraHigh = 4000
)

var filterOrders = [5][3]int{{0, 0, 0}, {16, 0, 0}, {64, 0, 0}, {32, 256, 0}, {16, 256, 1280}}
var filterFracBits = [5][3]int{{0, 0, 0}, {11, 0, 0}, {11, 0, 0}, {10, 13, 0}, {11, 13, 15}}

var errCRC = fmt.Errorf("%w: checksum mismatch", ErrCorrupt)

// checkCRC is off only in tests of files cut short.
var checkCRC = true

type rice struct{ k, ksum uint32 }

type rangeCoder struct{ low, rng, help, buffer uint32 }

type predictor struct {
	buf      int // index into history
	lastA    [2]int32
	filterA  [2]int32
	filterB  [2]int32
	coeffsA  [2][4]uint32
	coeffsB  [2][5]uint32
	history  [historySize + predictorSize]int32
	samplePo uint32
}

type predictor64 struct {
	buf     int
	lastA   [2]int64
	filterA [2]int64
	filterB [2]int64
	coeffsA [2][4]uint64
	coeffsB [2][5]uint64
	history [historySize + predictorSize]int64
}

// filter is APEFilter: coeffs, then in one buffer the history, where the
// adaption coefficients trail the delayed values by order.
type filter struct {
	coeffs []int16
	hist   []int16
	delay  int
	adapt  int
	avg    uint32
}

type decoder struct {
	f        *File
	version  int
	level    int
	fset     int
	channels int
	bits     int
	interim  int // FFmpeg's interim_mode: -1 not known yet (24 bits), 0, 1

	data []byte
	ptr  int
	gb   bitReader
	rc   rangeCoder

	riceX, riceY rice
	crc          uint32
	frameFlags   uint32
	err          bool

	p   predictor
	p64 predictor64

	filters [3][2]filter

	decoded [2][]int32
	inter   [2][]int32
	out     [2][]int32
}

func newDecoder(f *File) *decoder {
	d := &decoder{f: f, version: f.Version, level: f.Compression, fset: f.Compression/1000 - 1,
		channels: f.Channels, bits: f.Bits}
	if f.Bits == 24 {
		d.interim = -1
	}
	for i := range 3 {
		order := filterOrders[d.fset][i]
		if order == 0 {
			break
		}
		for c := range 2 {
			d.filters[i][c] = filter{coeffs: make([]int16, order), hist: make([]int16, order*2+historySize)}
		}
	}
	n := blocksPerLoop
	if f.Version < 3930 {
		n = int(f.blocksPerFrame)
	}
	for c := range 2 {
		d.decoded[c] = make([]int32, n)
		d.inter[c] = make([]int32, n)
	}
	return d
}

// frame decodes one frame from its byte-swapped data (ape_decode_frame); a
// 24-bit frame whose checksum fails is tried again with the other rounding.
func (d *decoder) frame(data []byte, fr frame) ([2][]int32, error) {
	keep := d.interim
	out, err := d.decodeFrame(data, fr)
	if err != nil && errors.Is(err, errCRC) && d.bits == 24 {
		for _, m := range []int{0, 1} {
			if m == keep {
				continue
			}
			d.interim = m
			if out, err = d.decodeFrame(data, fr); err == nil {
				break
			}
		}
	}
	return out, err
}

func (d *decoder) decodeFrame(data []byte, fr frame) ([2][]int32, error) {
	d.data, d.ptr = data, 0
	if fr.blocks <= 0 {
		return d.out, fmt.Errorf("%w: no samples", ErrCorrupt)
	}
	end := len(data)
	if d.version >= 3900 {
		if fr.skip > 3 || end-d.ptr < fr.skip {
			return d.out, fmt.Errorf("%w: bad offset", ErrCorrupt)
		}
		d.ptr += fr.skip
	} else {
		d.gb = bitReader{b: data}
		if d.version > 3800 {
			d.gb.i = fr.skip * 8
		} else {
			d.gb.i = fr.skip
		}
	}
	if err := d.initFrame(); err != nil {
		return d.out, err
	}
	for c := range d.out {
		if cap(d.out[c]) < fr.blocks {
			d.out[c] = make([]int32, 0, fr.blocks)
		}
		d.out[c] = d.out[c][:0]
	}

	crc := uint32(0) // Go's form of FFmpeg's CRC_state = UINT32_MAX
	var b [3]byte
	for left := fr.blocks; left > 0; {
		n := min(blocksPerLoop, left)
		if d.version < 3930 {
			n = left
		}
		for c := range 2 {
			if cap(d.decoded[c]) < n {
				d.decoded[c] = make([]int32, n)
				d.inter[c] = make([]int32, n)
			}
			d.decoded[c] = d.decoded[c][:n]
			d.inter[c] = d.inter[c][:n]
			clear(d.decoded[c])
			clear(d.inter[c])
		}
		d.err = false
		if d.channels == 1 || d.frameFlags&framePseudoStereo != 0 {
			d.unpackMono(n)
		} else {
			d.unpackStereo(n)
		}
		if d.err {
			return d.out, fmt.Errorf("%w: bad data", ErrCorrupt)
		}
		for i := range n {
			for c := range d.channels {
				v := d.decoded[c][i]
				switch d.bits {
				case 8:
					v = int32(int8(v))
				case 16:
					v = int32(int16(v))
				default:
					v = v << 8 >> 8
				}
				d.out[c] = append(d.out[c], v)
				if d.version >= 3900 {
					crc = crcBytes(crc, v, d.bits, &b)
				}
			}
		}
		left -= n
	}
	if checkCRC && d.version >= 3900 && crc>>1 != d.crc {
		return d.out, errCRC
	}
	return d.out, nil
}

// --- range coder ---

func (d *decoder) byte() uint32 {
	if d.ptr >= len(d.data) {
		d.ptr++
		return 0
	}
	v := d.data[d.ptr]
	d.ptr++
	return uint32(v)
}

const (
	codeBits    = 32
	topValue    = uint32(1) << (codeBits - 1)
	extraBits   = (codeBits-2)%8 + 1
	bottomValue = topValue >> 8
)

func (d *decoder) rangeStart() {
	d.rc.buffer = d.byte()
	d.rc.low = d.rc.buffer >> (8 - extraBits)
	d.rc.rng = 1 << extraBits
}

func (d *decoder) rangeNormalize() {
	for d.rc.rng <= bottomValue {
		d.rc.buffer <<= 8
		if d.ptr < len(d.data) {
			d.rc.buffer += uint32(d.data[d.ptr])
			d.ptr++
		} else {
			d.err = true
		}
		d.rc.low = d.rc.low<<8 | (d.rc.buffer>>1)&0xff
		d.rc.rng <<= 8
	}
}

func (d *decoder) rangeCulFreq(tot uint32) uint32 {
	d.rangeNormalize()
	d.rc.help = d.rc.rng / tot
	if d.rc.help == 0 {
		d.err = true
		return 0
	}
	return d.rc.low / d.rc.help
}

func (d *decoder) rangeCulShift(shift uint32) uint32 {
	d.rangeNormalize()
	d.rc.help = d.rc.rng >> shift
	if d.rc.help == 0 {
		d.err = true
		return 0
	}
	return d.rc.low / d.rc.help
}

func (d *decoder) rangeUpdate(syF, ltF uint32) {
	d.rc.low -= d.rc.help * ltF
	d.rc.rng = d.rc.help * syF
}

func (d *decoder) rangeBits(n uint32) uint32 {
	sym := d.rangeCulShift(n)
	d.rangeUpdate(1, sym)
	return sym
}

const modelElements = 64

var counts3970 = [22]uint32{0, 14824, 28224, 39348, 47855, 53994, 58171, 60926,
	62682, 63786, 64463, 64878, 65126, 65276, 65365, 65419, 65450, 65469, 65480, 65487, 65491, 65493}
var countsDiff3970 = [21]uint32{14824, 13400, 11124, 8507, 6139, 4177, 2755, 1756,
	1104, 677, 415, 248, 150, 89, 54, 31, 19, 11, 7, 4, 2}
var counts3980 = [22]uint32{0, 19578, 36160, 48417, 56323, 60899, 63265, 64435,
	64971, 65232, 65351, 65416, 65447, 65466, 65476, 65482, 65485, 65488, 65490, 65491, 65492, 65493}
var countsDiff3980 = [21]uint32{19578, 16582, 12257, 7906, 4576, 2366, 1170, 536,
	261, 119, 65, 31, 19, 10, 6, 3, 3, 2, 1, 1, 1}

func (d *decoder) rangeSymbol(counts *[22]uint32, diff *[21]uint32) uint32 {
	cf := d.rangeCulShift(16)
	if cf > 65492 {
		sym := cf - 65535 + 63
		d.rangeUpdate(1, cf)
		if cf > 65535 {
			d.err = true
		}
		return sym
	}
	sym := 0
	for counts[sym+1] <= cf {
		sym++
	}
	d.rangeUpdate(diff[sym], counts[sym])
	return uint32(sym)
}

// --- entropy ---

func updateRice(r *rice, x uint32) {
	lim := uint32(0)
	if r.k != 0 {
		lim = 1 << (r.k + 4)
	}
	r.ksum += (x+1)/2 - (r.ksum+16)>>5
	if r.ksum < lim {
		r.k--
	} else if r.ksum >= 1<<(r.k+5) && r.k < 24 {
		r.k++
	}
}

func toSigned(x uint32) int32 { return int32((x>>1 ^ (x&1 - 1)) + 1) }

func (d *decoder) value3860(r *rice) int32 {
	overflow := d.gb.unary(d.gb.left())
	if d.version > 3880 {
		for overflow >= 16 {
			overflow -= 16
			r.k += 4
		}
	}
	var x uint32
	switch {
	case r.k == 0:
		x = overflow
	case r.k <= 25:
		x = overflow<<r.k + d.gb.read(int(r.k))
	default:
		d.err = true
		return 0
	}
	r.ksum += x - (r.ksum+8)>>4
	lim := uint32(0)
	if r.k != 0 {
		lim = 1 << (r.k + 4)
	}
	if r.ksum < lim {
		r.k--
	} else if r.ksum >= 1<<(r.k+5) && r.k < 24 {
		r.k++
	}
	return toSigned(x)
}

func (d *decoder) value3900(r *rice) int32 {
	overflow := d.rangeSymbol(&counts3970, &countsDiff3970)
	var tmpk uint32
	if overflow == modelElements-1 {
		tmpk = d.rangeBits(5)
		overflow = 0
	} else if r.k >= 1 {
		tmpk = r.k - 1
	}
	var x uint32
	switch {
	case tmpk <= 16 || d.version < 3910:
		if tmpk > 23 {
			d.err = true
			return 0
		}
		x = d.rangeBits(tmpk)
	case tmpk <= 31:
		x = d.rangeBits(16)
		x |= d.rangeBits(tmpk-16) << 16
	default:
		d.err = true
		return 0
	}
	x += overflow << tmpk
	updateRice(r, x)
	return toSigned(x)
}

func (d *decoder) value3990(r *rice) int32 {
	pivot := max(r.ksum>>5, 1)
	overflow := d.rangeSymbol(&counts3980, &countsDiff3980)
	if overflow == modelElements-1 {
		overflow = d.rangeBits(16) << 16
		overflow |= d.rangeBits(16)
	}
	var base uint32
	if pivot < 0x10000 {
		base = d.rangeCulFreq(pivot)
		d.rangeUpdate(1, base)
	} else {
		hi, bbits := pivot, uint32(0)
		for hi&^0xffff != 0 {
			hi >>= 1
			bbits++
		}
		hi = d.rangeCulFreq(hi + 1)
		d.rangeUpdate(1, hi)
		lo := d.rangeCulFreq(1 << bbits)
		d.rangeUpdate(1, lo)
		base = hi<<bbits + lo
	}
	x := base + overflow*pivot
	updateRice(r, x)
	return toSigned(x)
}

// getK is av_log2(ksum) + !!ksum.
func getK(ksum uint32) uint32 {
	k := uint32(0)
	for v := ksum; v > 1; v >>= 1 {
		k++
	}
	if ksum != 0 {
		k++
	}
	return k
}

func (d *decoder) array0000(out []int32, r *rice) {
	n := len(out)
	r.ksum = 0
	i := 0
	for ; i < min(n, 5); i++ {
		out[i] = int32(d.gb.riceOOK(10))
		r.ksum += uint32(out[i])
	}
	if n > 5 {
		r.k = getK(r.ksum / 10)
		if r.k >= 24 {
			return
		}
		for ; i < min(n, 64); i++ {
			out[i] = int32(d.gb.riceOOK(r.k))
			r.ksum += uint32(out[i])
			r.k = getK(r.ksum / uint32((i+1)*2))
			if r.k >= 24 {
				return
			}
		}
		if n > 64 {
			r.k = getK(r.ksum >> 7)
			ksummax := uint32(1) << (r.k + 7)
			ksummin := uint32(0)
			if r.k != 0 {
				ksummin = 1 << (r.k + 6)
			}
			for ; i < n; i++ {
				if d.gb.left() < 1 {
					d.err = true
					return
				}
				out[i] = int32(d.gb.riceOOK(r.k))
				r.ksum += uint32(out[i]) - uint32(out[i-64])
				for r.ksum < ksummin {
					r.k--
					if r.k != 0 {
						ksummin >>= 1
					} else {
						ksummin = 0
					}
					ksummax >>= 1
				}
				for r.ksum >= ksummax {
					r.k++
					if r.k > 24 {
						return
					}
					ksummax <<= 1
					if ksummin != 0 {
						ksummin <<= 1
					} else {
						ksummin = 128
					}
				}
			}
		}
	}
	for i := range out {
		out[i] = out[i]>>1 ^ (out[i]&1 - 1) + 1
	}
}

func (d *decoder) entropyMono(n int) {
	out := d.decoded[0][:n]
	switch {
	case d.version < 3860:
		d.array0000(out, &d.riceY)
	case d.version < 3900:
		for i := range out {
			out[i] = d.value3860(&d.riceY)
		}
	case d.version < 3990:
		for i := range out {
			out[i] = d.value3900(&d.riceY)
		}
	default:
		for i := range out {
			out[i] = d.value3990(&d.riceY)
		}
	}
}

func (d *decoder) entropyStereo(n int) {
	o0, o1 := d.decoded[0][:n], d.decoded[1][:n]
	switch {
	case d.version < 3860:
		d.array0000(o0, &d.riceY)
		d.array0000(o1, &d.riceX)
	case d.version < 3900:
		for i := range o0 {
			o0[i] = d.value3860(&d.riceY)
		}
		for i := range o1 {
			o1[i] = d.value3860(&d.riceX)
		}
	case d.version < 3930:
		for i := range o0 {
			o0[i] = d.value3900(&d.riceY)
		}
		d.rangeNormalize()
		// FFmpeg: "because of some implementation peculiarities we need to
		// backpedal here".
		d.ptr--
		d.rangeStart()
		for i := range o1 {
			o1[i] = d.value3900(&d.riceX)
		}
	case d.version < 3990:
		for i := range o0 {
			o0[i] = d.value3900(&d.riceY)
			o1[i] = d.value3900(&d.riceX)
		}
	default:
		for i := range o0 {
			o0[i] = d.value3990(&d.riceY)
			o1[i] = d.value3990(&d.riceX)
		}
	}
}

func (d *decoder) be32() uint32 {
	if d.ptr+4 > len(d.data) {
		d.ptr += 4
		return 0
	}
	v := binary.BigEndian.Uint32(d.data[d.ptr:])
	d.ptr += 4
	return v
}

// initFrame is init_frame_decoder: entropy, predictor and filters anew.
func (d *decoder) initFrame() error {
	end := len(d.data)
	if d.version >= 3900 {
		if end-d.ptr < 6 {
			return fmt.Errorf("%w: frame too short", ErrCorrupt)
		}
		d.crc = d.be32()
	} else {
		d.crc = d.gb.read(32)
	}
	d.frameFlags = 0
	if d.version > 3820 && d.crc&0x80000000 != 0 {
		d.crc &^= 0x80000000
		if end-d.ptr < 6 {
			return fmt.Errorf("%w: frame too short", ErrCorrupt)
		}
		d.frameFlags = d.be32()
	}
	d.riceX = rice{k: 10, ksum: (1 << 10) * 16}
	d.riceY = d.riceX
	if d.version >= 3900 {
		d.ptr++ // the first 8 bits of input are ignored
		d.rangeStart()
	}

	// init_predictor_decoder
	p, p64 := &d.p, &d.p64
	clear(p.history[:predictorSize])
	clear(p64.history[:predictorSize])
	p.buf, p64.buf = 0, 0
	p.coeffsA, p.coeffsB = [2][4]uint32{}, [2][5]uint32{}
	p64.coeffsA, p64.coeffsB = [2][4]uint64{}, [2][5]uint64{}
	if d.version < 3930 {
		a := [4]uint32{64, 115, 64}
		if d.level == levelFast {
			a = [4]uint32{375}
		}
		p.coeffsA = [2][4]uint32{a, a}
		p.coeffsB = [2][5]uint32{{740}, {740}}
	} else {
		a := [4]int32{360, 317, -109, 98}
		for c := range 2 {
			for i, v := range a {
				p.coeffsA[c][i] = uint32(v)
				p64.coeffsA[c][i] = uint64(int64(v))
			}
		}
	}
	p.filterA, p.filterB, p.lastA = [2]int32{}, [2]int32{}, [2]int32{}
	p64.filterA, p64.filterB, p64.lastA = [2]int64{}, [2]int64{}, [2]int64{}
	p.samplePo = 0

	for i := range 3 {
		order := filterOrders[d.fset][i]
		if order == 0 {
			break
		}
		for c := range 2 {
			f := &d.filters[i][c]
			clear(f.coeffs)
			clear(f.hist[:order*2])
			f.delay, f.adapt, f.avg = order*2, order, 0
		}
	}
	return nil
}

// apeSign is APESIGN: -1 for positive, 1 for negative, 0 for zero.
func apeSign(x int32) int32 {
	switch {
	case x > 0:
		return -1
	case x < 0:
		return 1
	}
	return 0
}

// --- predictors before 3.93 ---

func (p *predictor) fast3320(decoded int32, filter, delayA int) int32 {
	b := p.history[p.buf:]
	b[delayA] = p.lastA[filter]
	if p.samplePo < 3 {
		p.lastA[filter] = decoded
		p.filterA[filter] = decoded
		return decoded
	}
	predictionA := int32(uint32(b[delayA])*2 - uint32(b[delayA-1]))
	p.lastA[filter] = int32(uint32(decoded) + uint32(int32(uint32(predictionA)*p.coeffsA[filter][0])>>9))
	if decoded^predictionA > 0 {
		p.coeffsA[filter][0]++
	} else {
		p.coeffsA[filter][0]--
	}
	p.filterA[filter] += p.lastA[filter]
	return p.filterA[filter]
}

func (p *predictor) filter3800(decoded uint32, filter, delayA, delayB int, start uint32, shift uint) int32 {
	b := p.history[p.buf:]
	b[delayA] = p.lastA[filter]
	b[delayB] = p.filterB[filter]
	if p.samplePo < start {
		predictionA := int32(decoded + uint32(p.filterA[filter]))
		p.lastA[filter] = int32(decoded)
		p.filterB[filter] = int32(decoded)
		p.filterA[filter] = predictionA
		return predictionA
	}
	d2 := b[delayA]
	d1 := int32((uint32(b[delayA]) - uint32(b[delayA-1])) * 2)
	d0 := int32(uint32(b[delayA]) + (uint32(b[delayA-2])-uint32(b[delayA-1]))*8)
	d3 := int32(uint32(b[delayB])*2 - uint32(b[delayB-1]))
	d4 := b[delayB]

	ca := &p.coeffsA[filter]
	predictionA := int32(uint32(d0)*ca[0] + uint32(d1)*ca[1] + uint32(d2)*ca[2])
	sign := apeSign(int32(decoded))
	ca[0] += uint32(((d0>>30)&2 - 1) * sign)
	ca[1] += uint32(((d1>>28)&8 - 4) * sign)
	ca[2] += uint32(((d2>>28)&8 - 4) * sign)

	cb := &p.coeffsB[filter]
	predictionB := int32(uint32(d3)*cb[0] - uint32(d4)*cb[1])
	p.lastA[filter] = int32(decoded + uint32(predictionA>>11))
	sign = apeSign(p.lastA[filter])
	cb[0] += uint32(((d3>>29)&4 - 2) * sign)
	cb[1] -= uint32(((d4>>30)&2 - 1) * sign)

	p.filterB[filter] = int32(uint32(p.lastA[filter]) + uint32(predictionB>>shift))
	p.filterA[filter] = int32(uint32(p.filterB[filter]) + uint32(int32(uint32(p.filterA[filter])*31)>>5))
	return p.filterA[filter]
}

func longFilterHigh3800(buf []int32, order int, shift uint) {
	length := len(buf)
	if order >= length {
		return
	}
	coeffs := make([]int32, order)
	var delay [256 + 256]int32
	copy(delay[:order], buf[:order])
	dp := 0
	for i := order; i < length; i++ {
		var dot int32
		sign := apeSign(buf[i])
		for j := range order {
			dot += int32(uint32(delay[dp+j]) * uint32(coeffs[j]))
			switch sign {
			case 1:
				coeffs[j] += delay[dp+j]>>31 | 1
			case -1:
				coeffs[j] -= delay[dp+j]>>31 | 1
			}
		}
		buf[i] = int32(uint32(buf[i]) - uint32(dot>>shift))
		dp++
		delay[dp+order-1] = buf[i]
		if dp == 256 {
			copy(delay[:256], delay[256:])
			dp = 0
		}
	}
}

func longFilterEHigh3830(buf []int32) {
	var delay [8]int32
	var coeffs [8]uint32
	for i := range buf {
		var dot int32
		sign := apeSign(buf[i])
		for j := 7; j >= 0; j-- {
			dot += int32(uint32(delay[j]) * coeffs[j])
			coeffs[j] += uint32((delay[j]>>31 | 1) * sign)
		}
		copy(delay[1:], delay[:7])
		delay[0] = buf[i]
		buf[i] = int32(uint32(buf[i]) - uint32(dot>>9))
	}
}

func (p *predictor) advance() {
	p.buf++
	if p.buf == historySize {
		copy(p.history[:predictorSize], p.history[historySize:historySize+predictorSize])
		p.buf = 0
	}
}

func (d *decoder) longFilters3800(chans [][]int32, count int) (start uint32, shift uint) {
	start, shift = 4, 10
	switch d.level {
	case levelHigh:
		start = 16
		for _, c := range chans {
			longFilterHigh3800(c[:count], 16, 9)
		}
	case levelExtraHigh:
		order, shift2 := 128, uint(11)
		if d.version >= 3830 {
			order <<= 1
			shift++
			shift2++
			for _, c := range chans {
				if count > order {
					longFilterEHigh3830(c[order:count])
				}
			}
		}
		start = uint32(order)
		for _, c := range chans {
			longFilterHigh3800(c[:count], order, shift2)
		}
	}
	return start, shift
}

func (d *decoder) predictorStereo3800(count int) {
	p := &d.p
	d0, d1 := d.decoded[0], d.decoded[1]
	start, shift := d.longFilters3800([][]int32{d0, d1}, count)
	for i := range count {
		x, y := d0[i], d1[i]
		if d.level == levelFast {
			d0[i] = p.fast3320(y, 0, yDelayA)
			d1[i] = p.fast3320(x, 1, xDelayA)
		} else {
			d0[i] = p.filter3800(uint32(y), 0, yDelayA, yDelayB, start, shift)
			d1[i] = p.filter3800(uint32(x), 1, xDelayA, xDelayB, start, shift)
		}
		p.samplePo++
		p.advance()
	}
}

func (d *decoder) predictorMono3800(count int) {
	p := &d.p
	d0 := d.decoded[0]
	start, shift := d.longFilters3800([][]int32{d0}, count)
	for i := range count {
		if d.level == levelFast {
			d0[i] = p.fast3320(d0[i], 0, yDelayA)
		} else {
			d0[i] = p.filter3800(uint32(d0[i]), 0, yDelayA, yDelayB, start, shift)
		}
		p.samplePo++
		p.advance()
	}
}

// --- predictors 3.93 to 3.94 ---

func (p *predictor) update3930(decoded int32, filter, delayA int) int32 {
	b := p.history[p.buf:]
	b[delayA] = p.lastA[filter]
	d0 := uint32(b[delayA])
	d1 := uint32(b[delayA]) - uint32(b[delayA-1])
	d2 := uint32(b[delayA-1]) - uint32(b[delayA-2])
	d3 := uint32(b[delayA-2]) - uint32(b[delayA-3])
	ca := &p.coeffsA[filter]
	predictionA := int32(d0*ca[0] + d1*ca[1] + d2*ca[2] + d3*ca[3])
	p.lastA[filter] = decoded + predictionA>>9
	p.filterA[filter] = p.lastA[filter] + int32(uint32(p.filterA[filter])*31)>>5

	sign := apeSign(decoded)
	neg := func(v uint32) int32 {
		if int32(v) < 0 {
			return 1
		}
		return -1
	}
	ca[0] += uint32(neg(d0) * sign)
	ca[1] += uint32(neg(d1) * sign)
	ca[2] += uint32(neg(d2) * sign)
	ca[3] += uint32(neg(d3) * sign)
	return p.filterA[filter]
}

func (d *decoder) predictorStereo3930(count int) {
	p := &d.p
	d0, d1 := d.decoded[0], d.decoded[1]
	d.applyFilters(d0[:count], d1[:count])
	for i := range count {
		y, x := d1[i], d0[i]
		d0[i] = p.update3930(y, 0, yDelayA)
		d1[i] = p.update3930(x, 1, xDelayA)
		p.advance()
	}
}

func (d *decoder) predictorMono3930(count int) {
	p := &d.p
	d0 := d.decoded[0]
	d.applyFilters(d0[:count], nil)
	for i := range count {
		d0[i] = p.update3930(d0[i], 0, yDelayA)
		p.advance()
	}
}

// --- predictors from 3.95 ---

func (p *predictor64) advance() {
	p.buf++
	if p.buf == historySize {
		copy(p.history[:predictorSize], p.history[historySize:historySize+predictorSize])
		p.buf = 0
	}
}

func (p *predictor64) updateFilter(decoded int32, filter, delayA, delayB, adaptA, adaptB int, interim bool) int32 {
	b := p.history[p.buf:]
	b[delayA] = p.lastA[filter]
	b[adaptA] = int64(apeSign(int32(b[delayA])))
	b[delayA-1] = int64(uint64(b[delayA]) - uint64(b[delayA-1]))
	b[adaptA-1] = int64(apeSign(int32(b[delayA-1])))

	ca := &p.coeffsA[filter]
	predictionA := int64(uint64(b[delayA])*ca[0] + uint64(b[delayA-1])*ca[1] +
		uint64(b[delayA-2])*ca[2] + uint64(b[delayA-3])*ca[3])

	b[delayB] = int64(uint64(p.filterA[filter^1]) - uint64(int64(uint64(p.filterB[filter])*31)>>5))
	b[adaptB] = int64(apeSign(int32(b[delayB])))
	b[delayB-1] = int64(uint64(b[delayB]) - uint64(b[delayB-1]))
	b[adaptB-1] = int64(apeSign(int32(b[delayB-1])))
	p.filterB[filter] = p.filterA[filter^1]

	cb := &p.coeffsB[filter]
	predictionB := int64(uint64(b[delayB])*cb[0] + uint64(b[delayB-1])*cb[1] + uint64(b[delayB-2])*cb[2] +
		uint64(b[delayB-3])*cb[3] + uint64(b[delayB-4])*cb[4])

	if !interim {
		pa := int64(int32(predictionA))
		pb := int64(int32(predictionB))
		p.lastA[filter] = int64(int32(uint32(decoded) + uint32(int32(pa+pb>>1)>>10)))
	} else {
		p.lastA[filter] = int64(decoded) + int64(uint64(predictionA)+uint64(predictionB>>1))>>10
	}
	p.filterA[filter] = int64(uint64(p.lastA[filter]) + uint64(int64(uint64(p.filterA[filter])*31)>>5))

	sign := int64(apeSign(decoded))
	ca[0] += uint64(b[adaptA] * sign)
	ca[1] += uint64(b[adaptA-1] * sign)
	ca[2] += uint64(b[adaptA-2] * sign)
	ca[3] += uint64(b[adaptA-3] * sign)
	cb[0] += uint64(b[adaptB] * sign)
	cb[1] += uint64(b[adaptB-1] * sign)
	cb[2] += uint64(b[adaptB-2] * sign)
	cb[3] += uint64(b[adaptB-3] * sign)
	cb[4] += uint64(b[adaptB-4] * sign)
	return int32(p.filterA[filter])
}

func (d *decoder) predictorStereo3950(count int) {
	d.applyFilters(d.decoded[0][:count], d.decoded[1][:count])
	passes := 1
	var alt predictor64
	if d.interim == -1 {
		alt = d.p64
		passes = 2
		copy(d.inter[0][:count], d.decoded[0][:count])
		copy(d.inter[1][:count], d.decoded[1][:count])
	}
	for pass := range passes {
		interim := d.interim > 0 || pass > 0
		p, d0, d1 := &d.p64, d.decoded[0], d.decoded[1]
		if pass > 0 {
			p, d0, d1 = &alt, d.inter[0], d.inter[1]
		}
		p.buf = 0
		for i := range count {
			a0 := p.updateFilter(d0[i], 0, yDelayA, yDelayB, yAdaptA, yAdaptB, interim)
			a1 := p.updateFilter(d1[i], 1, xDelayA, xDelayB, xAdaptA, xAdaptB, interim)
			d0[i], d1[i] = a0, a1
			if passes > 1 {
				left := int32(uint32(a1) - uint32(a0/2))
				right := int32(uint32(left) + uint32(a0))
				if min(nabs(left), nabs(right)) < -(1 << 23) {
					if interim {
						d.interim = 0
					} else {
						d.interim = 1
					}
					break
				}
			}
			p.advance()
		}
	}
	if passes > 1 && d.interim > 0 {
		copy(d.decoded[0][:count], d.inter[0][:count])
		copy(d.decoded[1][:count], d.inter[1][:count])
		d.p64 = alt
		d.p64.buf = 0
	}
}

// nabs is FFNABS: minus the absolute value, which cannot overflow.
func nabs(x int32) int32 {
	if x > 0 {
		return -x
	}
	return x
}

func (d *decoder) predictorMono3950(count int) {
	p := &d.p64
	d0 := d.decoded[0]
	d.applyFilters(d0[:count], nil)
	currentA := int32(p.lastA[0])
	for i := range count {
		a := d0[i]
		b := p.history[p.buf:]
		b[yDelayA] = int64(currentA)
		b[yDelayA-1] = int64(uint64(b[yDelayA]) - uint64(b[yDelayA-1]))
		ca := &p.coeffsA[0]
		predictionA := int32(uint64(b[yDelayA])*ca[0] + uint64(b[yDelayA-1])*ca[1] +
			uint64(b[yDelayA-2])*ca[2] + uint64(b[yDelayA-3])*ca[3])
		currentA = int32(uint64(int64(a)) + uint64(int64(predictionA>>10)))
		b[yAdaptA] = int64(apeSign(int32(b[yDelayA])))
		b[yAdaptA-1] = int64(apeSign(int32(b[yDelayA-1])))
		sign := int64(apeSign(a))
		ca[0] += uint64(b[yAdaptA] * sign)
		ca[1] += uint64(b[yAdaptA-1] * sign)
		ca[2] += uint64(b[yAdaptA-2] * sign)
		ca[3] += uint64(b[yAdaptA-3] * sign)
		p.advance()
		p.filterA[0] = int64(uint64(int64(currentA)) + uint64(int64(uint64(p.filterA[0])*31)>>5))
		d0[i] = int32(p.filterA[0])
	}
	p.lastA[0] = int64(currentA)
}

// --- filters ---

func (d *decoder) applyFilters(d0, d1 []int32) {
	for i := range 3 {
		order := filterOrders[d.fset][i]
		if order == 0 {
			break
		}
		frac := uint(filterFracBits[d.fset][i])
		d.filters[i][0].apply(d.version, d0, order, frac)
		if d1 != nil {
			d.filters[i][1].apply(d.version, d1, order, frac)
		}
	}
}

func (f *filter) apply(version int, data []int32, order int, frac uint) {
	for k := range data {
		// scalarproduct_and_madd_int16
		mul := int16(apeSign(data[k]))
		dl, ad := f.hist[f.delay-order:f.delay], f.hist[f.adapt-order:f.adapt]
		var res int32
		for j := range order {
			res += int32(f.coeffs[j]) * int32(dl[j])
			f.coeffs[j] += mul * ad[j]
		}
		res = int32((int64(res) + 1<<(frac-1)) >> frac)
		res = int32(uint32(res) + uint32(data[k]))
		data[k] = res

		f.hist[f.delay] = clip16(res)
		f.delay++

		a := f.hist[f.adapt-8 : f.adapt+1] // a[8] is adaptcoeffs[0]
		if version < 3980 {
			switch res {
			case 0:
				a[8] = 0
			default:
				a[8] = int16((res>>28)&8 - 4)
			}
			a[4] >>= 1
			a[0] >>= 1
		} else {
			absres := uint32(res)
			if res < 0 {
				absres = -uint32(res)
			}
			if absres != 0 {
				sh := 0
				if int64(absres) > int64(f.avg)*3 {
					sh++
				}
				if absres > f.avg+f.avg/3 {
					sh++
				}
				a[8] = int16(apeSign(res) * (8 << sh))
			} else {
				a[8] = 0
			}
			f.avg += uint32(int32(absres-f.avg) / 16)
			a[7] >>= 1
			a[6] >>= 1
			a[0] >>= 1
		}
		f.adapt++
		if f.delay == historySize+order*2 {
			copy(f.hist[:order*2], f.hist[f.delay-order*2:f.delay])
			f.delay, f.adapt = order*2, order
		}
	}
}

func clip16(v int32) int16 {
	switch {
	case v > 32767:
		return 32767
	case v < -32768:
		return -32768
	}
	return int16(v)
}

// --- unpacking ---

func (d *decoder) unpackMono(n int) {
	if d.frameFlags&frameStereoSilence != 0 {
		return
	}
	d.entropyMono(n)
	if d.err {
		return
	}
	switch {
	case d.version < 3930:
		d.predictorMono3800(n)
	case d.version < 3950:
		d.predictorMono3930(n)
	default:
		d.predictorMono3950(n)
	}
	if d.channels == 2 {
		copy(d.decoded[1][:n], d.decoded[0][:n])
	}
}

func (d *decoder) unpackStereo(n int) {
	if d.frameFlags&frameStereoSilence == frameStereoSilence {
		return
	}
	d.entropyStereo(n)
	if d.err {
		return
	}
	switch {
	case d.version < 3930:
		d.predictorStereo3800(n)
	case d.version < 3950:
		d.predictorStereo3930(n)
	default:
		d.predictorStereo3950(n)
	}
	d0, d1 := d.decoded[0], d.decoded[1]
	for i := range n {
		left := uint32(d1[i]) - uint32(d0[i]/2)
		right := left + uint32(d0[i])
		d0[i], d1[i] = int32(left), int32(right)
	}
}

// --- bits, for files before 3.90 ---

// bitReader reads bits from the most significant down, zeros past the end.
type bitReader struct {
	b []byte
	i int
}

func (g *bitReader) left() int { return len(g.b)*8 - g.i }

func (g *bitReader) bit() uint32 {
	i := g.i
	g.i++
	if i >= len(g.b)*8 {
		return 0
	}
	return uint32(g.b[i>>3]>>(7-i&7)) & 1
}

func (g *bitReader) read(n int) uint32 {
	var v uint32
	for range n {
		v = v<<1 | g.bit()
	}
	return v
}

// unary counts zero bits up to a one, which it takes too, at most limit.
func (g *bitReader) unary(limit int) uint32 {
	n := 0
	for n < limit && g.bit() != 1 {
		n++
	}
	return uint32(n)
}

func (g *bitReader) riceOOK(k uint32) uint32 {
	x := g.unary(g.left())
	if k != 0 {
		x = x<<k | g.read(int(k))
	}
	return x
}
