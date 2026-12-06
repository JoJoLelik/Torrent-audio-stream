// Package flactag adds tags and a cover to a FLAC file as it is copied. The
// audio frames are copied as they are; only the metadata blocks in front of
// them are written anew: the tags the file lacks are added to its Vorbis
// comment, a cover to a file without one, and the fields the edit names
// are dropped. Tags the file has are kept as they are, the rip's own are
// better than any guess.
package flactag

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"slices"
	"strings"
)

// Edit is what to add to a file.
type Edit struct {
	// Tags are key and value; those of a key the file has no field of are
	// added, all of them, so a key may come several times (GENRE).
	Tags [][2]string
	// Cover is added as the front cover when the file has no picture.
	Cover *Picture
	// Drop, if set, tells the file's fields to go without, by the key in
	// upper case and the value.
	Drop func(key, value string) bool
}

// Empty tells whether the edit adds nothing.
func (e Edit) Empty() bool { return len(e.Tags) == 0 && e.Cover == nil && e.Drop == nil }

// Picture is an image for a PICTURE block.
type Picture struct {
	MIME          string
	Width, Height int
	Data          []byte
}

// NewPicture makes a picture of a JPEG or PNG image.
func NewPicture(data []byte) (*Picture, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return &Picture{MIME: "image/" + format, Width: cfg.Width, Height: cfg.Height, Data: data}, nil
}

// ErrNotFLAC: the stream is not FLAC; Copy copied it unchanged.
var ErrNotFLAC = errors.New("not a FLAC stream")

const (
	typeStreamInfo = 0
	typePadding    = 1
	typeVorbis     = 4
	typePicture    = 6

	maxBlock = 1<<24 - 1
)

// vendor names the program in a Vorbis comment it makes.
const vendor = "tas"

type block struct {
	typ  byte
	data []byte
}

// Copy copies the FLAC stream r to w with the edit made, and returns the
// bytes written. A stream that is not FLAC is copied unchanged, and the
// error is ErrNotFLAC.
func Copy(w io.Writer, r io.Reader, e Edit) (int64, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	var head bytes.Buffer // what was read before the blocks: an ID3v2 tag, "fLaC"
	blocks, err := readBlocks(br, &head)
	if errors.Is(err, ErrNotFLAC) {
		n, cerr := io.Copy(w, io.MultiReader(&head, br))
		if cerr != nil {
			return n, cerr
		}
		return n, ErrNotFLAC
	}
	if err != nil {
		return 0, err
	}
	blocks, err = edit(blocks, e)
	if err != nil {
		return 0, err
	}
	n, err := w.Write(head.Bytes())
	written := int64(n)
	if err != nil {
		return written, err
	}
	for i, b := range blocks {
		h := []byte{b.typ, byte(len(b.data) >> 16), byte(len(b.data) >> 8), byte(len(b.data))}
		if i == len(blocks)-1 {
			h[0] |= 0x80
		}
		for _, p := range [][]byte{h, b.data} {
			n, err := w.Write(p)
			written += int64(n)
			if err != nil {
				return written, err
			}
		}
	}
	m, err := io.Copy(w, br)
	return written + m, err
}

// Head reads the front of a FLAC stream: its Vorbis comment fields as
// "KEY=value", and the bytes up to the first audio frame, which
// meta.ReadFLAC reads.
func Head(r io.Reader) (fields []string, head []byte, err error) {
	var front bytes.Buffer
	blocks, err := readBlocks(bufio.NewReaderSize(r, 64<<10), &front)
	if err != nil {
		return nil, nil, err
	}
	for i, b := range blocks {
		h := []byte{b.typ, byte(len(b.data) >> 16), byte(len(b.data) >> 8), byte(len(b.data))}
		if i == len(blocks)-1 {
			h[0] |= 0x80
		}
		front.Write(h)
		front.Write(b.data)
		if b.typ == typeVorbis && fields == nil {
			c, err := parseComment(b.data)
			if err != nil {
				return nil, nil, err
			}
			fields = c.fields
		}
	}
	return fields, front.Bytes(), nil
}

// readBlocks reads the metadata blocks; what comes before them goes to head.
func readBlocks(r *bufio.Reader, head *bytes.Buffer) ([]block, error) {
	// An ID3v2 tag in front: kept as it is.
	if p, err := r.Peek(10); err == nil && string(p[:3]) == "ID3" {
		size := int64(p[6]&0x7f)<<21 | int64(p[7]&0x7f)<<14 | int64(p[8]&0x7f)<<7 | int64(p[9]&0x7f)
		size += 10
		if p[5]&0x10 != 0 {
			size += 10 // a footer
		}
		if _, err := io.CopyN(head, r, size); err != nil {
			return nil, ErrNotFLAC
		}
	}
	magic := make([]byte, 4)
	n, _ := io.ReadFull(r, magic)
	head.Write(magic[:n])
	if n < 4 || string(magic) != "fLaC" {
		return nil, ErrNotFLAC
	}
	var blocks []block
	for {
		var h [4]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return nil, fmt.Errorf("metadata block header: %w", err)
		}
		size := int(h[1])<<16 | int(h[2])<<8 | int(h[3])
		data := make([]byte, size)
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, fmt.Errorf("metadata block: %w", err)
		}
		blocks = append(blocks, block{typ: h[0] & 0x7f, data: data})
		if h[0]&0x80 != 0 {
			break
		}
	}
	if len(blocks) == 0 || blocks[0].typ != typeStreamInfo {
		return nil, errors.New("no stream info")
	}
	return blocks, nil
}

// edit drops the fields, adds the tags and the cover. The Vorbis comment stays where it was,
// or a new one goes after the stream info; the cover goes before the
// padding.
func edit(blocks []block, e Edit) ([]block, error) {
	vc := -1
	hasPicture := false
	for i, b := range blocks {
		switch b.typ {
		case typeVorbis:
			if vc < 0 {
				vc = i
			}
		case typePicture:
			hasPicture = true
		}
	}
	if len(e.Tags) > 0 || e.Drop != nil {
		var c comment
		if vc >= 0 {
			var err error
			if c, err = parseComment(blocks[vc].data); err != nil {
				return nil, err
			}
		} else {
			c.vendor = vendor
		}
		dropped := c.drop(e.Drop)
		if c.add(e.Tags) || dropped {
			data := c.bytes()
			if len(data) > maxBlock {
				return nil, errors.New("tags too long for a FLAC block")
			}
			if vc >= 0 {
				blocks[vc].data = data
			} else {
				blocks = append(blocks[:1], append([]block{{typ: typeVorbis, data: data}}, blocks[1:]...)...)
			}
		}
	}
	if e.Cover != nil && !hasPicture {
		if data := e.Cover.bytes(); len(data) <= maxBlock {
			at := len(blocks)
			for at > 1 && blocks[at-1].typ == typePadding {
				at--
			}
			blocks = append(blocks[:at], append([]block{{typ: typePicture, data: data}}, blocks[at:]...)...)
		}
	}
	return blocks, nil
}

type comment struct {
	vendor string
	fields []string // "KEY=value"
}

func parseComment(b []byte) (comment, error) {
	bad := errors.New("broken Vorbis comment")
	read := func() (string, bool) {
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
	var c comment
	var ok bool
	if c.vendor, ok = read(); !ok || len(b) < 4 {
		return c, bad
	}
	count := binary.LittleEndian.Uint32(b)
	b = b[4:]
	for i := uint32(0); i < count; i++ {
		f, ok := read()
		if !ok {
			return c, bad
		}
		c.fields = append(c.fields, f)
	}
	return c, nil
}

// drop removes the fields f tells, and tells whether it removed any.
func (c *comment) drop(f func(key, value string) bool) bool {
	if f == nil {
		return false
	}
	n := len(c.fields)
	c.fields = slices.DeleteFunc(c.fields, func(x string) bool {
		k, v, _ := strings.Cut(x, "=")
		return f(strings.ToUpper(k), v)
	})
	return len(c.fields) < n
}

// add adds the tags whose key has no field yet, and tells whether it added
// any.
func (c *comment) add(tags [][2]string) bool {
	have := map[string]bool{}
	for _, f := range c.fields {
		k, _, _ := strings.Cut(f, "=")
		have[strings.ToUpper(k)] = true
	}
	added := false
	for _, t := range tags {
		k, v := strings.ToUpper(t[0]), strings.TrimSpace(t[1])
		if k == "" || v == "" || have[k] || strings.ContainsRune(k, '=') {
			continue
		}
		c.fields = append(c.fields, k+"="+v)
		added = true
	}
	return added
}

func (c comment) bytes() []byte {
	var b bytes.Buffer
	put := func(s string) {
		binary.Write(&b, binary.LittleEndian, uint32(len(s)))
		b.WriteString(s)
	}
	put(c.vendor)
	binary.Write(&b, binary.LittleEndian, uint32(len(c.fields)))
	for _, f := range c.fields {
		put(f)
	}
	return b.Bytes()
}

func (p *Picture) bytes() []byte {
	var b bytes.Buffer
	be := func(v int) { binary.Write(&b, binary.BigEndian, uint32(v)) }
	be(3) // front cover
	be(len(p.MIME))
	b.WriteString(p.MIME)
	be(0) // no description
	be(p.Width)
	be(p.Height)
	be(24) // colour depth; 0 would do, but some readers want it
	be(0)  // not indexed
	be(len(p.Data))
	b.Write(p.Data)
	return b.Bytes()
}
