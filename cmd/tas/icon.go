package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
)

// trayIcon is the program's icon as an .ico file: a blue disc, the colour
// of the web UI's bars, with a white play triangle; drawn here, at the
// sizes the notification area asks for, so that no image file is needed.
func trayIcon() []byte {
	sizes := []int{16, 20, 24, 32, 48, 64}
	pngs := make([][]byte, len(sizes))
	for i, n := range sizes {
		var b bytes.Buffer
		if err := png.Encode(&b, drawIcon(n)); err != nil {
			panic(err) // an image drawn here always encodes
		}
		pngs[i] = b.Bytes()
	}
	// ICONDIR, one ICONDIRENTRY per size, then the images: PNG inside an
	// .ico is what Windows takes since Vista.
	var out bytes.Buffer
	binary.Write(&out, binary.LittleEndian, [3]uint16{0, 1, uint16(len(sizes))}) //nolint:gosec // six sizes
	offset := 6 + 16*len(sizes)
	for i, n := range sizes {
		dim := byte(n % 256) //nolint:gosec // 256 is written as 0
		out.Write([]byte{dim, dim, 0, 0})
		binary.Write(&out, binary.LittleEndian, [2]uint16{1, 32})
		binary.Write(&out, binary.LittleEndian, [2]uint32{uint32(len(pngs[i])), uint32(offset)}) //nolint:gosec // a few kilobytes
		offset += len(pngs[i])
	}
	for _, p := range pngs {
		out.Write(p)
	}
	return out.Bytes()
}

// drawIcon draws the icon n pixels wide, each pixel the mean of 4x4
// samples for smooth edges.
func drawIcon(n int) *image.NRGBA {
	disc := color.NRGBA{0x3d, 0x7b, 0xe0, 0xff}
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	const ss = 4
	r := float64(n) / 2
	// The triangle, pointing right, its weight a little right of centre.
	ax, ay := r*0.72, r*0.52
	bx, by := r*0.72, r*1.48
	cx, cy := r*1.52, r
	inTri := func(x, y float64) bool {
		s := func(x1, y1, x2, y2 float64) float64 { return (x-x2)*(y1-y2) - (x1-x2)*(y-y2) }
		d1, d2, d3 := s(ax, ay, bx, by), s(bx, by, cx, cy), s(cx, cy, ax, ay)
		neg := d1 < 0 || d2 < 0 || d3 < 0
		pos := d1 > 0 || d2 > 0 || d3 > 0
		return !neg || !pos
	}
	for py := 0; py < n; py++ {
		for px := 0; px < n; px++ {
			var a, w float64 // coverage of the disc, of the white in it
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := float64(px) + (float64(sx)+0.5)/ss
					y := float64(py) + (float64(sy)+0.5)/ss
					if math.Hypot(x-r, y-r) > r-0.25 {
						continue
					}
					a++
					if inTri(x, y) {
						w++
					}
				}
			}
			if a == 0 {
				continue
			}
			mix := func(c uint8) uint8 { return uint8((float64(c)*(a-w) + 255*w) / a) }
			img.SetNRGBA(px, py, color.NRGBA{mix(disc.R), mix(disc.G), mix(disc.B), uint8(255 * a / (ss * ss))})
		}
	}
	return img
}
