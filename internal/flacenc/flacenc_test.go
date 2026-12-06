package flacenc

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// signal is music enough to predict: two tones, noise, a silent stretch and
// a constant one, clipped to bits.
func signal(n, channels, bits int, seed int64) [][]int32 {
	rnd := rand.New(rand.NewSource(seed))
	peak := float64(int64(1)<<(bits-1) - 1)
	out := make([][]int32, channels)
	for c := range out {
		out[c] = make([]int32, n)
		for i := range n {
			t := float64(i) / 44100
			v := 0.5*math.Sin(2*math.Pi*440*t+float64(c)) + 0.3*math.Sin(2*math.Pi*1234*t) + 0.05*(rnd.Float64()*2-1)
			switch {
			case i > n/3 && i < n/3+5000:
				v = 0
			case i > n/2 && i < n/2+5000:
				v = 0.25
			}
			out[c][i] = int32(math.Max(-peak, math.Min(peak, v*peak)))
		}
	}
	return out
}

func encode(t *testing.T, w *os.File, s [][]int32, rate, bits int, chunk int) {
	t.Helper()
	e, err := New(w, rate, len(s), bits, uint64(len(s[0])))
	if err != nil {
		t.Fatal(err)
	}
	for off := 0; off < len(s[0]); off += chunk {
		end := min(off+chunk, len(s[0]))
		part := make([][]int32, len(s))
		for c := range s {
			part[c] = s[c][off:end]
		}
		if err := e.Write(part); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
}

// A stream decodes back to the samples, here and in ffmpeg, and carries
// their MD5.
func TestRoundTrip(t *testing.T) {
	for _, c := range []struct{ channels, bits, rate, n int }{
		{2, 16, 44100, 3*BlockSize + 1234},
		{2, 24, 96000, 2*BlockSize + 7},
		{1, 16, 44100, BlockSize},
		{2, 8, 22050, 999},
	} {
		t.Run(fmt.Sprintf("%dch_%dbit_%d", c.channels, c.bits, c.n), func(t *testing.T) {
			s := signal(c.n, c.channels, c.bits, int64(c.n))
			p := filepath.Join(t.TempDir(), "out.flac")
			f, err := os.Create(p)
			if err != nil {
				t.Fatal(err)
			}
			encode(t, f, s, c.rate, c.bits, 1000)
			f.Close()
			data, _ := os.ReadFile(p)

			got, info := decode(t, data)
			for ch := range s {
				if !equal(got[ch], s[ch]) {
					t.Fatalf("channel %d differs", ch)
				}
			}
			if info.total != uint64(c.n) || info.rate != c.rate || info.bits != c.bits || info.channels != c.channels {
				t.Errorf("streaminfo %+v", info)
			}
			if want := md5.Sum(pcm(s, c.bits)); info.md5 != want {
				t.Errorf("md5 %x, want %x", info.md5, want)
			}
			raw := c.channels * c.n * (c.bits / 8)
			t.Logf("%d bytes for %d raw (%.0f%%)", len(data), raw, 100*float64(len(data))/float64(raw))

			ff, err := exec.LookPath("ffmpeg")
			if err != nil {
				return
			}
			format := map[int]string{8: "s8", 16: "s16le", 24: "s24le"}[c.bits]
			cmd := exec.CommandContext(t.Context(), ff, "-v", "error", "-i", p, "-f", format, "-")
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("ffmpeg: %v", err)
			}
			if !bytes.Equal(out, pcm(s, c.bits)) {
				t.Errorf("ffmpeg decodes %d bytes, not the samples", len(out))
			}
		})
	}
}

// Frame numbers are written as UTF-8 writes code points, past them too.
func TestFrameNumber(t *testing.T) {
	for _, v := range []uint64{0, 0x7f, 0x80, 0x7ff, 0x800, 0xffff, 0x10000, 0x10ffff} {
		var w bitWriter
		w.utf8(v)
		if want := []byte(string(rune(v))); !bytes.Equal(w.bytes(), want) {
			t.Errorf("%#x: % x, want % x", v, w.bytes(), want)
		}
	}
	var w bitWriter
	w.utf8(1<<36 - 1)
	if want := []byte{0xfe, 0xbf, 0xbf, 0xbf, 0xbf, 0xbf, 0xbf}; !bytes.Equal(w.bytes(), want) {
		t.Errorf("36 bits: % x", w.bytes())
	}
}

func equal(a, b []int32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func pcm(s [][]int32, bits int) []byte {
	var b []byte
	for i := range s[0] {
		for c := range s {
			v := uint32(s[c][i])
			for k := range bits / 8 {
				b = append(b, byte(v>>(8*k)))
			}
		}
	}
	return b
}

// --- a decoder of what the encoder writes ---

type info struct {
	rate, channels, bits int
	total                uint64
	md5                  [16]byte
}

type reader struct {
	b []byte
	i int // bit
}

func (r *reader) read(n int) uint64 {
	var v uint64
	for range n {
		v = v<<1 | uint64(r.b[r.i>>3]>>(7-r.i&7)&1)
		r.i++
	}
	return v
}

func (r *reader) signed(n int) int64 {
	v := r.read(n)
	return int64(v<<(64-n)) >> (64 - n)
}

func decode(t *testing.T, data []byte) ([][]int32, info) {
	t.Helper()
	if string(data[:4]) != "fLaC" || data[4]&0x7f != 0 {
		t.Fatal("no fLaC, STREAMINFO")
	}
	si := data[8:42]
	v := binary.BigEndian.Uint64(si[10:])
	in := info{rate: int(v >> 44), channels: int(v>>41&7) + 1, bits: int(v>>36&31) + 1, total: v & (1<<36 - 1)}
	copy(in.md5[:], si[18:])
	out := make([][]int32, in.channels)
	r := &reader{b: data, i: 42 * 8}
	for frame := uint64(0); uint64(len(out[0])) < in.total; frame++ {
		start := r.i / 8
		if r.read(14) != 0x3ffe || r.read(2) != 0 {
			t.Fatalf("frame %d: no sync", frame)
		}
		bs, rc := r.read(4), r.read(4)
		assign, _ := r.read(4), r.read(4)
		// Frame number, UTF-8 style.
		first := r.read(8)
		num, more := first, 0
		for m := uint64(0x80); first&m != 0; m >>= 1 {
			more++
		}
		if more > 0 {
			num = first & (0xff >> (more + 1))
			for range more - 1 {
				num = num<<6 | r.read(8)&0x3f
			}
		}
		if num != frame {
			t.Fatalf("frame %d numbered %d", frame, num)
		}
		var n int
		switch {
		case bs == 1:
			n = 192
		case bs >= 2 && bs <= 5:
			n = 576 << (bs - 2)
		case bs == 6:
			n = int(r.read(8)) + 1
		case bs == 7:
			n = int(r.read(16)) + 1
		default:
			n = 256 << (bs - 8)
		}
		switch rc {
		case 12:
			r.read(8)
		case 13, 14:
			r.read(16)
		}
		if crc := byte(r.read(8)); crc != crc8(data[start:r.i/8-1]) {
			t.Fatalf("frame %d: header crc", frame)
		}
		subs := make([][]int32, in.channels)
		for c := range subs {
			b := in.bits
			if assign == leftSide && c == 1 || assign == rightSide && c == 0 || assign == midSide && c == 1 {
				b++
			}
			subs[c] = subframeDecode(t, r, n, b)
		}
		switch assign {
		case leftSide:
			for i := range n {
				subs[1][i] = subs[0][i] - subs[1][i]
			}
		case rightSide:
			for i := range n {
				subs[0][i] += subs[1][i]
			}
		case midSide:
			for i := range n {
				m, s := subs[0][i]<<1|subs[1][i]&1, subs[1][i]
				subs[0][i], subs[1][i] = (m+s)>>1, (m-s)>>1
			}
		}
		if r.i%8 != 0 {
			r.read(8 - r.i%8)
		}
		if crc := uint16(r.read(16)); crc != crc16(data[start:r.i/8-2]) {
			t.Fatalf("frame %d: crc", frame)
		}
		for c := range out {
			out[c] = append(out[c], subs[c]...)
		}
	}
	if r.i/8 != len(data) {
		t.Errorf("%d bytes after the frames", len(data)-r.i/8)
	}
	return out, in
}

func subframeDecode(t *testing.T, r *reader, n, b int) []int32 {
	t.Helper()
	h := r.read(8)
	kind := h >> 1 & 0x3f
	s := make([]int32, n)
	switch {
	case kind == 0:
		v := int32(r.signed(b))
		for i := range s {
			s[i] = v
		}
	case kind == 1:
		for i := range s {
			s[i] = int32(r.signed(b))
		}
	case kind >= 8 && kind <= 12:
		k := int(kind - 8)
		for i := range k {
			s[i] = int32(r.signed(b))
		}
		pbits := 4
		if r.read(2) == 1 {
			pbits = 5
		}
		po := int(r.read(4))
		res := make([]int64, 0, n)
		for p := range 1 << po {
			cnt := n >> po
			if p == 0 {
				cnt -= k
			}
			param := int(r.read(pbits))
			for range cnt {
				q := 0
				for r.read(1) == 0 {
					q++
				}
				u := uint64(q)<<param | r.read(param)
				res = append(res, int64(u>>1)^-int64(u&1))
			}
		}
		for i := k; i < n; i++ {
			e := res[i-k]
			var p int64
			switch k {
			case 1:
				p = int64(s[i-1])
			case 2:
				p = 2*int64(s[i-1]) - int64(s[i-2])
			case 3:
				p = 3*int64(s[i-1]) - 3*int64(s[i-2]) + int64(s[i-3])
			case 4:
				p = 4*int64(s[i-1]) - 6*int64(s[i-2]) + 4*int64(s[i-3]) - int64(s[i-4])
			}
			s[i] = int32(p + e)
		}
	default:
		t.Fatalf("subframe type %d", kind)
	}
	return s
}
