package meta

import (
	"encoding/binary"
	"errors"
	"path"
	"strings"
	"time"

	"torrent-audio-stream/internal/domain"
)

// HeadInfo is what the header of an audio file says about the track.
type HeadInfo struct {
	Duration time.Duration // zero if the encoder did not know the length
	Title    string
	Artist   string
	Album    string
	Bits     int // bits per sample; zero if unknown
	Rate     int // sample rate, Hz; zero if unknown

	// Frame is the length of a frame when players can only start and stop
	// on frames, as with APE; zero otherwise.
	Frame time.Duration
}

var ErrNotFLAC = errors.New("not a FLAC stream")

// HeadSize is how much of a file's start ReadHead is given. The stream info
// and the tags are a few kilobytes; cover art written before the tags can
// push them further, and then only the duration is found.
const HeadSize = 256 << 10

// HasHead reports whether ReadHead understands a file of this name.
func HasHead(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".flac", ".ape":
		return true
	}
	return false
}

// ReadHead reads the start of a file whose name HasHead accepts.
func ReadHead(p string, head []byte) (HeadInfo, error) {
	if strings.EqualFold(path.Ext(p), ".ape") {
		return ReadAPE(head)
	}
	return ReadFLAC(head)
}

// ReadFLAC reads the stream info and the Vorbis comment from the start of a
// FLAC file. head may be only a prefix of the file: blocks that do not fit
// are skipped, so a prefix that holds the stream info is enough for the
// duration. An ID3v2 tag in front of the stream is skipped.
func ReadFLAC(head []byte) (HeadInfo, error) {
	b := skipID3(head)
	if len(b) < 4 || string(b[:4]) != "fLaC" {
		return HeadInfo{}, ErrNotFLAC
	}
	b = b[4:]
	var (
		info HeadInfo
		seen bool
	)
	for len(b) >= 4 {
		last := b[0]&0x80 != 0
		typ := b[0] & 0x7f
		n := int(b[1])<<16 | int(b[2])<<8 | int(b[3])
		b = b[4:]
		if n > len(b) {
			break // the rest of the header is not in head
		}
		switch typ {
		case 0:
			if n != 34 {
				return HeadInfo{}, ErrNotFLAC
			}
			rate := uint64(b[10])<<12 | uint64(b[11])<<4 | uint64(b[12])>>4
			total := uint64(b[13]&0x0f)<<32 | uint64(binary.BigEndian.Uint32(b[14:18]))
			if rate > 0 {
				info.Duration = time.Duration(total * uint64(time.Second) / rate)
			}
			info.Rate = int(rate)
			info.Bits = int(b[12]&1)<<4 | int(b[13]>>4) + 1
			seen = true
		case 4:
			readVorbis(b[:n], &info)
		}
		b = b[n:]
		if last {
			break
		}
	}
	if !seen {
		return HeadInfo{}, ErrNotFLAC
	}
	return info, nil
}

// skipID3 returns b past an ID3v2 tag at its start, or b itself.
func skipID3(b []byte) []byte {
	if len(b) < 10 || string(b[:3]) != "ID3" {
		return b
	}
	n := int(b[6]&0x7f)<<21 | int(b[7]&0x7f)<<14 | int(b[8]&0x7f)<<7 | int(b[9]&0x7f)
	n += 10
	if b[5]&0x10 != 0 { // footer
		n += 10
	}
	if n > len(b) {
		return nil
	}
	return b[n:]
}

// readVorbis fills info from a Vorbis comment block: little-endian lengths,
// a vendor string, then "KEY=value" fields with case-insensitive keys.
func readVorbis(b []byte, info *HeadInfo) {
	next := func() (string, bool) {
		if len(b) < 4 {
			return "", false
		}
		n := binary.LittleEndian.Uint32(b)
		if uint64(n) > uint64(len(b)-4) {
			return "", false
		}
		s := string(b[4 : 4+n])
		b = b[4+n:]
		return s, true
	}
	if _, ok := next(); !ok { // vendor
		return
	}
	if len(b) < 4 {
		return
	}
	count := binary.LittleEndian.Uint32(b)
	b = b[4:]
	var albumArtist string
	for range count {
		f, ok := next()
		if !ok {
			break
		}
		k, v, ok := strings.Cut(f, "=")
		v = strings.TrimSpace(v)
		if !ok || v == "" {
			continue
		}
		// The first value of a repeated field wins.
		switch strings.ToUpper(k) {
		case "TITLE":
			info.Title = first(info.Title, v)
		case "ARTIST":
			info.Artist = first(info.Artist, v)
		case "ALBUMARTIST", "ALBUM ARTIST":
			albumArtist = first(albumArtist, v)
		case "ALBUM":
			info.Album = first(info.Album, v)
		}
	}
	if info.Artist == "" {
		info.Artist = albumArtist
	}
}

// WithHead returns the track with what its file's header says. The title and
// artist from the header replace those guessed from the path; the album stays
// the one from the directory, so that an album whose headers arrive one by
// one does not fall apart into two. A part of an album image keeps
// the names from its sheet and gets its share of the image's duration, which
// is how the last part of an image learns where it ends.
func WithHead(t domain.Track, info HeadInfo) domain.Track {
	t.SeekUnit = info.Frame
	t.Bits, t.Rate = info.Bits, info.Rate
	if t.IsPart() {
		end := t.End
		if end == 0 {
			end = info.Duration
		}
		if end > t.Start {
			t.Duration = end - t.Start
		}
		if t.Album == "" {
			t.Album = info.Album
		}
		return t
	}
	t.Duration = info.Duration
	if info.Title != "" {
		t.Title = info.Title
	}
	if info.Artist != "" {
		t.Artist = info.Artist
	}
	if t.Album == "" {
		t.Album = info.Album
	}
	return t
}

func first(have, v string) string {
	if have != "" {
		return have
	}
	return v
}
