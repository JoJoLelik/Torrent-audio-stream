// Package flacenc writes FLAC: fixed blocks of samples, each channel coded
// with the best of FLAC's fixed predictors and partitioned Rice codes, stereo
// as left/side, right/side or mid/side where that is smaller. Simple, and
// lossless; the files come out a little larger than the reference
// encoder's, which also tries linear prediction.
package flacenc

import (
	"crypto/md5"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"math/bits"
)

// BlockSize is the samples per channel in a frame, as the reference encoder
// uses by default.
const BlockSize = 4096

// Encoder writes a FLAC stream: the marker and STREAMINFO first, then frames
// as samples come. Close writes the last frame and, if the writer is an
// io.WriterAt, the final STREAMINFO with the MD5 of the samples and the
// frame sizes.
type Encoder struct {
	w        io.Writer
	rate     int
	channels int
	bits     int
	total    uint64

	buf     [][]int32 // samples not yet in a frame
	frameNo uint64
	written uint64 // samples written
	md5     hash.Hash
	minF    int
	maxF    int
	bw      bitWriter
	tmp     []byte
}

// New starts a stream of channels (1 to 8) of bits (4 to 32) per sample at
// rate Hz; total is the number of samples per channel to come, 0 if not
// known.
func New(w io.Writer, rate, channels, bits int, total uint64) (*Encoder, error) {
	if channels < 1 || channels > 8 || bits < 4 || bits > 32 || rate <= 0 || rate >= 1<<20 {
		return nil, fmt.Errorf("flacenc: %d channels of %d bits at %d Hz", channels, bits, rate)
	}
	e := &Encoder{w: w, rate: rate, channels: channels, bits: bits, total: total, md5: md5.New(), minF: math.MaxInt32}
	e.buf = make([][]int32, channels)
	if _, err := w.Write(append([]byte("fLaC"), e.streamInfo()...)); err != nil {
		return nil, err
	}
	return e, nil
}

// streamInfo is the STREAMINFO block, header included, marked as the last
// metadata block.
func (e *Encoder) streamInfo() []byte {
	b := make([]byte, 4+34)
	b[0] = 0x80 // last block, type 0
	b[3] = 34
	s := b[4:]
	binary.BigEndian.PutUint16(s[0:], BlockSize)
	binary.BigEndian.PutUint16(s[2:], BlockSize)
	minF, maxF := e.minF, e.maxF
	if minF == math.MaxInt32 {
		minF = 0
	}
	put24(s[4:], uint32(minF))
	put24(s[7:], uint32(maxF))
	// 20 bits rate, 3 bits channels-1, 5 bits bits-1, 36 bits total.
	v := uint64(e.rate)<<44 | uint64(e.channels-1)<<41 | uint64(e.bits-1)<<36 | e.total&(1<<36-1)
	binary.BigEndian.PutUint64(s[10:], v)
	if e.frameNo > 0 && e.written == e.total {
		copy(s[18:], e.md5.Sum(nil))
	}
	return b
}

func put24(b []byte, v uint32) { b[0], b[1], b[2] = byte(v>>16), byte(v>>8), byte(v) }

// Write adds samples, a slice per channel, all of one length.
func (e *Encoder) Write(samples [][]int32) error {
	if len(samples) != e.channels {
		return fmt.Errorf("flacenc: %d channels, want %d", len(samples), e.channels)
	}
	n := len(samples[0])
	for c := range samples {
		if len(samples[c]) != n {
			return errors.New("flacenc: channels of different lengths")
		}
	}
	for off := 0; off < n; {
		take := min(BlockSize-len(e.buf[0]), n-off)
		for c := range samples {
			e.buf[c] = append(e.buf[c], samples[c][off:off+take]...)
		}
		off += take
		if len(e.buf[0]) == BlockSize {
			if err := e.flush(); err != nil {
				return err
			}
		}
	}
	return nil
}

// Close writes what is left and, where it can, the final STREAMINFO.
func (e *Encoder) Close() error {
	if len(e.buf[0]) > 0 {
		if err := e.flush(); err != nil {
			return err
		}
	}
	if e.total != 0 && e.written != e.total {
		return fmt.Errorf("flacenc: %d samples written, %d announced", e.written, e.total)
	}
	if e.total == 0 {
		e.total = e.written
	}
	if wa, ok := e.w.(io.WriterAt); ok {
		if _, err := wa.WriteAt(e.streamInfo(), 4); err != nil {
			return err
		}
	}
	return nil
}

func (e *Encoder) flush() error {
	n := len(e.buf[0])
	// MD5 of the samples: little-endian, interleaved, whole bytes each.
	width := (e.bits + 7) / 8
	e.tmp = e.tmp[:0]
	for i := range n {
		for c := range e.channels {
			v := uint32(e.buf[c][i])
			for k := range width {
				e.tmp = append(e.tmp, byte(v>>(8*k)))
			}
		}
	}
	e.md5.Write(e.tmp)

	frame := e.frame(e.buf)
	if _, err := e.w.Write(frame); err != nil {
		return err
	}
	e.minF = min(e.minF, len(frame))
	e.maxF = max(e.maxF, len(frame))
	e.frameNo++
	e.written += uint64(n)
	for c := range e.buf {
		e.buf[c] = e.buf[c][:0]
	}
	return nil
}

// Channel assignments.
const (
	independent = 0
	leftSide    = 8
	rightSide   = 9
	midSide     = 10
)

func (e *Encoder) frame(ch [][]int32) []byte {
	n := len(ch[0])
	assign := e.channels - 1
	subs := ch
	widths := make([]int, e.channels)
	plans := make([]plan, e.channels)
	for c := range ch {
		widths[c] = e.bits
		plans[c] = best(ch[c], e.bits)
	}
	if e.channels == 2 && e.bits < 32 {
		l, r := ch[0], ch[1]
		side := make([]int32, n)
		mid := make([]int32, n)
		for i := range n {
			side[i] = l[i] - r[i]
			mid[i] = (l[i] + r[i]) >> 1
		}
		pl, pr := plans[0], plans[1]
		ps, pm := best(side, e.bits+1), best(mid, e.bits)
		least := pl.bitsLen + pr.bitsLen
		if c := pl.bitsLen + ps.bitsLen; c < least {
			least, assign, subs, widths, plans = c, leftSide, [][]int32{l, side}, []int{e.bits, e.bits + 1}, []plan{pl, ps}
		}
		if c := ps.bitsLen + pr.bitsLen; c < least {
			least, assign, subs, widths, plans = c, rightSide, [][]int32{side, r}, []int{e.bits + 1, e.bits}, []plan{ps, pr}
		}
		if c := pm.bitsLen + ps.bitsLen; c < least {
			assign, subs, widths, plans = midSide, [][]int32{mid, side}, []int{e.bits, e.bits + 1}, []plan{pm, ps}
		}
	}

	w := &e.bw
	w.reset()
	// Header: sync, fixed block size; block size, rate; channels, sample
	// size; frame number; the block size and rate that do not fit codes.
	w.write(0x3ffe, 14)
	w.write(0, 1)
	w.write(0, 1)
	bsCode, bsExtra, bsBits := blockSizeCode(n)
	w.write(uint64(bsCode), 4)
	rateCode, rateExtra, rateBits := rateCode(e.rate)
	w.write(uint64(rateCode), 4)
	w.write(uint64(assign), 4)
	w.write(uint64(sizeCode(e.bits)), 3)
	w.write(0, 1)
	w.utf8(e.frameNo)
	if bsBits > 0 {
		w.write(uint64(bsExtra), bsBits)
	}
	if rateBits > 0 {
		w.write(uint64(rateExtra), rateBits)
	}
	w.write(uint64(crc8(w.bytes())), 8)

	for c, s := range subs {
		subframe(w, s, widths[c], plans[c])
	}
	w.align()
	w.write(uint64(crc16(w.bytes())), 16)
	return w.bytes()
}

func blockSizeCode(n int) (code, extra, bitsN int) {
	switch n {
	case 192:
		return 1, 0, 0
	case 576, 1152, 2304, 4608:
		return 2 + bits.TrailingZeros(uint(n/576)), 0, 0
	case 256, 512, 1024, 2048, 4096, 8192, 16384, 32768:
		return 8 + bits.TrailingZeros(uint(n/256)), 0, 0
	}
	if n <= 256 {
		return 6, n - 1, 8
	}
	return 7, n - 1, 16
}

func rateCode(rate int) (code, extra, bitsN int) {
	switch rate {
	case 88200:
		return 1, 0, 0
	case 176400:
		return 2, 0, 0
	case 192000:
		return 3, 0, 0
	case 8000:
		return 4, 0, 0
	case 16000:
		return 5, 0, 0
	case 22050:
		return 6, 0, 0
	case 24000:
		return 7, 0, 0
	case 32000:
		return 8, 0, 0
	case 44100:
		return 9, 0, 0
	case 48000:
		return 10, 0, 0
	case 96000:
		return 11, 0, 0
	}
	switch {
	case rate%1000 == 0 && rate/1000 < 256:
		return 12, rate / 1000, 8
	case rate < 1<<16:
		return 13, rate, 16
	case rate%10 == 0 && rate/10 < 1<<16:
		return 14, rate / 10, 16
	}
	return 0, 0, 0 // from STREAMINFO
}

func sizeCode(b int) int {
	switch b {
	case 8:
		return 1
	case 12:
		return 2
	case 16:
		return 4
	case 20:
		return 5
	case 24:
		return 6
	case 32:
		return 7
	}
	return 0 // from STREAMINFO
}

// --- subframes ---

// residual is the residual of fixed predictor order k over s, from s[k].
func residual(s []int32, k int, out []int64) []int64 {
	out = out[:0]
	for i := k; i < len(s); i++ {
		var r int64
		switch k {
		case 0:
			r = int64(s[i])
		case 1:
			r = int64(s[i]) - int64(s[i-1])
		case 2:
			r = int64(s[i]) - 2*int64(s[i-1]) + int64(s[i-2])
		case 3:
			r = int64(s[i]) - 3*int64(s[i-1]) + 3*int64(s[i-2]) - int64(s[i-3])
		case 4:
			r = int64(s[i]) - 4*int64(s[i-1]) + 6*int64(s[i-2]) - 4*int64(s[i-3]) + int64(s[i-4])
		}
		out = append(out, r)
	}
	return out
}

// plan is how a subframe is coded and how many bits it takes.
type plan struct {
	kind    int // 0 constant, 1 verbatim, 2 fixed
	order   int
	porder  int
	params  []int
	bitsLen int
	res     []int64
	wide    bool // 5-bit Rice parameters
}

func best(s []int32, b int) plan {
	n := len(s)
	constant := true
	for _, v := range s[1:] {
		if v != s[0] {
			constant = false
			break
		}
	}
	if constant {
		return plan{kind: 0, bitsLen: 8 + b}
	}
	p := plan{kind: 1, bitsLen: 8 + n*b}
	var buf []int64
	for k := 0; k <= 4 && k < n; k++ {
		buf = residual(s, k, buf)
		po, params, l, wide, ok := riceBest(buf, n, k)
		if !ok {
			continue
		}
		if l += 8 + k*b; l < p.bitsLen {
			p = plan{kind: 2, order: k, porder: po, params: params, bitsLen: l, res: append([]int64(nil), buf...), wide: wide}
		}
	}
	return p
}

func subframe(w *bitWriter, s []int32, b int, p plan) {
	switch p.kind {
	case 0:
		w.write(0, 8)
		w.writeSigned(int64(s[0]), b)
	case 1:
		w.write(1<<1, 8)
		for _, v := range s {
			w.writeSigned(int64(v), b)
		}
	default:
		w.write(uint64(0x08|p.order)<<1, 8)
		for _, v := range s[:p.order] {
			w.writeSigned(int64(v), b)
		}
		pbits := 4
		if p.wide {
			w.write(1, 2)
			pbits = 5
		} else {
			w.write(0, 2)
		}
		w.write(uint64(p.porder), 4)
		parts := 1 << p.porder
		size := len(s) >> p.porder
		at := 0
		for i := range parts {
			cnt := size
			if i == 0 {
				cnt -= p.order
			}
			k := p.params[i]
			w.write(uint64(k), pbits)
			for _, r := range p.res[at : at+cnt] {
				u := zigzag(r)
				w.unary(u >> uint(k))
				w.write(u&(1<<uint(k)-1), k)
			}
			at += cnt
		}
	}
}

func zigzag(r int64) uint64 { return uint64(r<<1) ^ uint64(r>>63) }

// riceBest finds the partition order and parameters coding res, the
// residual of an order k predictor over n samples, in the fewest bits, by
// the sums of each partition: a parameter p takes cnt*(p+1) + sum>>p bits,
// near enough.
func riceBest(res []int64, n, k int) (porder int, params []int, length int, wide, ok bool) {
	top := 0
	for po := 1; po <= 8; po++ {
		if n%(1<<po) != 0 || n>>po <= k {
			break
		}
		top = po
	}
	sums := make([]uint64, 1<<top)
	size := n >> top
	at := 0
	for i := range sums {
		cnt := size
		if i == 0 {
			cnt -= k
		}
		for _, r := range res[at : at+cnt] {
			sums[i] += zigzag(r)
		}
		at += cnt
	}
	length = math.MaxInt
	for po := top; po >= 0; po-- {
		if po < top {
			for i := range 1 << po {
				sums[i] = sums[2*i] + sums[2*i+1]
			}
		}
		parts, size := 1<<po, n>>po
		ps := make([]int, parts)
		total, w := 6+parts*4, false
		for i := range parts {
			cnt := size
			if i == 0 {
				cnt -= k
			}
			p, l := riceParam(sums[i], cnt)
			ps[i] = p
			total += l
			if p > 14 {
				w = true
			}
		}
		if w {
			total += parts // 5-bit parameters
		}
		if total < length {
			porder, params, length, wide, ok = po, ps, total, w, true
		}
	}
	return
}

func riceParam(sum uint64, cnt int) (param, length int) {
	if cnt <= 0 {
		return 0, 0
	}
	length = math.MaxInt
	for p := range 31 {
		l := uint64(cnt)*uint64(p+1) + sum>>uint(p)
		if l < uint64(length) {
			param, length = p, int(l)
		}
	}
	return param, length
}

// --- bits ---

type bitWriter struct {
	b    []byte
	acc  uint64
	nacc int
}

func (w *bitWriter) reset() { w.b, w.acc, w.nacc = w.b[:0], 0, 0 }

func (w *bitWriter) write(v uint64, n int) {
	for n > 0 {
		take := min(n, 56-w.nacc)
		w.acc = w.acc<<take | (v>>(n-take))&(1<<take-1)
		w.nacc += take
		n -= take
		for w.nacc >= 8 {
			w.nacc -= 8
			w.b = append(w.b, byte(w.acc>>w.nacc))
		}
	}
}

func (w *bitWriter) writeSigned(v int64, n int) { w.write(uint64(v)&(1<<n-1), n) }

func (w *bitWriter) unary(q uint64) {
	for q >= 32 {
		w.write(0, 32)
		q -= 32
	}
	w.write(1, int(q)+1)
}

func (w *bitWriter) align() {
	if w.nacc > 0 {
		w.write(0, 8-w.nacc)
	}
}

// bytes is what is written so far, whole bytes only.
func (w *bitWriter) bytes() []byte { return w.b }

func (w *bitWriter) utf8(v uint64) {
	switch {
	case v < 0x80:
		w.write(v, 8)
		return
	case v < 0x800:
		w.write(0xc0|v>>6, 8)
		w.write(0x80|v&0x3f, 8)
		return
	}
	n := 2
	for v >= 1<<(5*n+6) && n < 6 {
		n++
	}
	w.write(uint64(0xff<<(7-n))&0xff|v>>(6*n), 8)
	for i := n - 1; i >= 0; i-- {
		w.write(0x80|v>>(6*i)&0x3f, 8)
	}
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
