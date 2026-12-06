package meta

import (
	"encoding/binary"
	"errors"
	"time"
)

var ErrNotAPE = errors.New("not a Monkey's Audio stream")

// ReadAPE reads the header of a Monkey's Audio (APE) file: its duration and
// the length of its frames. Tags live at the end of an APE file and are not
// read.
func ReadAPE(head []byte) (HeadInfo, error) {
	b := skipID3(head)
	if len(b) < 6 || string(b[:4]) != "MAC " {
		return HeadInfo{}, ErrNotAPE
	}
	le := binary.LittleEndian
	version := int(le.Uint16(b[4:]))
	var (
		blocksPerFrame, finalBlocks, frames, rate uint32
		bits                                      = 16
	)
	if version >= 3980 {
		// A descriptor, then the header at its end.
		if len(b) < 52 {
			return HeadInfo{}, ErrNotAPE
		}
		h := int(le.Uint32(b[8:]))
		if h < 52 || len(b) < h+24 {
			return HeadInfo{}, ErrNotAPE
		}
		hd := b[h:]
		blocksPerFrame = le.Uint32(hd[4:])
		finalBlocks = le.Uint32(hd[8:])
		frames = le.Uint32(hd[12:])
		bits = int(le.Uint16(hd[16:]))
		rate = le.Uint32(hd[20:])
	} else {
		if len(b) < 32 {
			return HeadInfo{}, ErrNotAPE
		}
		compression := le.Uint16(b[6:])
		switch flags := le.Uint16(b[8:]); {
		case flags&1 != 0:
			bits = 8
		case flags&8 != 0:
			bits = 24
		}
		rate = le.Uint32(b[12:])
		frames = le.Uint32(b[24:])
		finalBlocks = le.Uint32(b[28:])
		switch {
		case version >= 3950:
			blocksPerFrame = 73728 * 4
		case version >= 3900 || version >= 3800 && compression == 4000:
			blocksPerFrame = 73728
		default:
			blocksPerFrame = 9216
		}
	}
	if rate == 0 || blocksPerFrame == 0 || frames == 0 {
		return HeadInfo{}, ErrNotAPE
	}
	samples := uint64(frames-1)*uint64(blocksPerFrame) + uint64(finalBlocks)
	return HeadInfo{
		Duration: time.Duration(samples * uint64(time.Second) / uint64(rate)),
		Frame:    time.Duration(uint64(blocksPerFrame) * uint64(time.Second) / uint64(rate)),
		Bits:     bits,
		Rate:     int(rate),
	}, nil
}
