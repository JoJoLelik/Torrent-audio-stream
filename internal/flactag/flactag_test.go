package flactag

import (
	"bufio"
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"torrent-audio-stream/internal/flacsplit/flactest"
	"torrent-audio-stream/internal/meta"
)

func cover(t *testing.T) *Picture {
	img := image.NewRGBA(image.Rect(0, 0, 40, 30))
	img.Set(1, 1, color.RGBA{200, 0, 0, 255})
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	p, err := NewPicture(b.Bytes())
	if err != nil || p.MIME != "image/jpeg" || p.Width != 40 || p.Height != 30 {
		t.Fatalf("picture %+v, %v", p, err)
	}
	return p
}

// audio is the stream past its metadata blocks.
func audio(t *testing.T, b []byte) []byte {
	t.Helper()
	var head bytes.Buffer
	r := bytes.NewReader(b)
	br := bufio.NewReader(r)
	if _, err := readBlocks(br, &head); err != nil {
		t.Fatal(err)
	}
	rest := new(bytes.Buffer)
	if _, err := rest.ReadFrom(br); err != nil {
		t.Fatal(err)
	}
	return rest.Bytes()
}

func blocksOf(t *testing.T, b []byte) []block {
	t.Helper()
	var head bytes.Buffer
	bl, err := readBlocks(bufio.NewReader(bytes.NewReader(b)), &head)
	if err != nil {
		t.Fatal(err)
	}
	return bl
}

func TestCopy(t *testing.T) {
	src := flactest.Tagged(flactest.Image(4000, 16, 100, 1), "TITLE=Ashes Under Ashes", "genre=metal")
	e := Edit{Tags: [][2]string{
		{"TITLE", "ashes_under_ashes"}, // the file has a title: kept
		{"ARTIST", "Iron Lantern"},
		{"GENRE", "space rock"}, // the file has a genre, if in lower case
		{"DATE", "1996"},
		{"LYRICS", "[00:22.65]Ashes, under ashes\n[00:26.68]Ashes, under ashes"},
		{"EMPTY", " "},
	}, Cover: cover(t)}
	var out bytes.Buffer
	n, err := Copy(&out, bytes.NewReader(src), e)
	if err != nil || n != int64(out.Len()) {
		t.Fatalf("copy: %d of %d, %v", n, out.Len(), err)
	}
	if !bytes.Equal(audio(t, out.Bytes()), audio(t, src)) {
		t.Fatal("audio frames changed")
	}
	info, err := meta.ReadFLAC(out.Bytes())
	if err != nil || info.Title != "Ashes Under Ashes" || info.Artist != "Iron Lantern" || info.Duration != 40e9 {
		t.Errorf("read back: %+v, %v", info, err)
	}
	bl := blocksOf(t, out.Bytes())
	var types []byte
	for _, b := range bl {
		types = append(types, b.typ)
	}
	if !bytes.Equal(types, []byte{typeStreamInfo, typeVorbis, typePicture}) {
		t.Errorf("blocks %v", types)
	}
	c, _ := parseComment(bl[1].data)
	got := strings.Join(c.fields, "|")
	if got != "TITLE=Ashes Under Ashes|genre=metal|ARTIST=Iron Lantern|DATE=1996|LYRICS=[00:22.65]Ashes, under ashes\n[00:26.68]Ashes, under ashes" {
		t.Errorf("fields %q", got)
	}

	// Again: nothing more to add, the same bytes.
	var again bytes.Buffer
	if _, err := Copy(&again, bytes.NewReader(out.Bytes()), e); err != nil || !bytes.Equal(again.Bytes(), out.Bytes()) {
		t.Errorf("a second edit changed the file: %v", err)
	}

	// No Vorbis comment: one is made after the stream info.
	bare := flactest.Image(4000, 16, 100, 2)
	out.Reset()
	if _, err := Copy(&out, bytes.NewReader(bare), Edit{Tags: [][2]string{{"ALBUM", "Ashes"}}}); err != nil {
		t.Fatal(err)
	}
	if info, _ := meta.ReadFLAC(out.Bytes()); info.Album != "Ashes" || !bytes.Equal(audio(t, out.Bytes()), audio(t, bare)) {
		t.Errorf("bare file: %+v", info)
	}
}

// The fields the edit names go; the others stay, in their order.
func TestCopyDrop(t *testing.T) {
	src := flactest.Tagged(flactest.Image(4000, 16, 100, 1), "TITLE=Ashes", "comment=https://example.org/ripper", "ARTIST=Iron Lantern")
	drop := func(k, v string) bool { return k == "COMMENT" && strings.Contains(v, "://") }
	var out bytes.Buffer
	if _, err := Copy(&out, bytes.NewReader(src), Edit{Drop: drop}); err != nil {
		t.Fatal(err)
	}
	c, _ := parseComment(blocksOf(t, out.Bytes())[1].data)
	if got := strings.Join(c.fields, "|"); got != "TITLE=Ashes|ARTIST=Iron Lantern" {
		t.Errorf("fields %q", got)
	}
	if !bytes.Equal(audio(t, out.Bytes()), audio(t, src)) {
		t.Error("audio frames changed")
	}
}

// An ID3v2 tag in front stays; a file that is not FLAC is copied as it is.
func TestCopyOther(t *testing.T) {
	id3 := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x05"), "abcde"...)
	src := append(id3, flactest.Image(2000, 16, 100, 3)...)
	var out bytes.Buffer
	if _, err := Copy(&out, bytes.NewReader(src), Edit{Tags: [][2]string{{"ARTIST", "X"}}}); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(out.Bytes(), id3) || !bytes.Contains(out.Bytes(), []byte("ARTIST=X")) {
		t.Errorf("ID3 in front: % x", out.Bytes()[:20])
	}

	mp3 := []byte("\xff\xfb\x90\x00 not flac at all")
	out.Reset()
	n, err := Copy(&out, bytes.NewReader(mp3), Edit{Tags: [][2]string{{"ARTIST", "X"}}})
	if !errors.Is(err, ErrNotFLAC) || n != int64(len(mp3)) || !bytes.Equal(out.Bytes(), mp3) {
		t.Errorf("not FLAC: %d, %v, %q", n, err, out.Bytes())
	}
}

// ffprobe reads what was added, the cover as an attached picture.
func TestFFprobe(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("no ffprobe")
	}
	src := flactest.Tagged(flactest.Image(4000, 16, 100, 1), "TITLE=Ashes")
	var out bytes.Buffer
	if _, err := Copy(&out, bytes.NewReader(src), Edit{Tags: [][2]string{{"ARTIST", "Iron Lantern"}, {"LYRICS", "words"}}, Cover: cover(t)}); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "t.flac")
	if err := os.WriteFile(f, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-show_entries", "format_tags:stream=codec_name,width", "-of", "compact", f).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	s := string(b)
	for _, want := range []string{"codec_name=flac", "codec_name=mjpeg|width=40", "tag:ARTIST=Iron Lantern", "tag:LYRICS=words", "tag:TITLE=Ashes"} {
		if !strings.Contains(s, want) {
			t.Errorf("ffprobe has no %q:\n%s", want, s)
		}
	}
}
