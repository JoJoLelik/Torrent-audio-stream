package main

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"testing"
)

func TestTrayIconIsAnIco(t *testing.T) {
	ico := trayIcon()
	var head [3]uint16
	if err := binary.Read(bytes.NewReader(ico), binary.LittleEndian, &head); err != nil {
		t.Fatal(err)
	}
	if head[0] != 0 || head[1] != 1 || head[2] == 0 {
		t.Fatalf("header %v", head)
	}
	for i := range int(head[2]) {
		e := ico[6+16*i:]
		size := binary.LittleEndian.Uint32(e[8:])
		off := binary.LittleEndian.Uint32(e[12:])
		img, err := png.Decode(bytes.NewReader(ico[off : off+size]))
		if err != nil {
			t.Fatalf("image %d: %v", i, err)
		}
		if n := img.Bounds().Dx(); n != int(e[0]) {
			t.Errorf("image %d is %d wide, entry says %d", i, n, e[0])
		}
	}
}
