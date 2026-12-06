package flacsplit

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A real FLAC file from the reference-grade encoder in ffmpeg: a track cut
// from it must decode, without errors, to exactly the samples of its frames
// in the image. Skipped when ffmpeg is not installed.
func TestCutDecodesWithFFmpeg(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found")
	}
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "image.flac")
	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), ffmpeg, append([]string{"-v", "error", "-nostdin"}, args...)...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil || stderr.Len() > 0 {
			t.Fatalf("ffmpeg %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
		}
		return out
	}
	// Three minutes of stereo noise and a tone: incompressible enough that
	// frames vary in size and fake sync codes turn up in the data.
	run("-f", "lavfi", "-i", "anoisesrc=d=180:c=pink:r=44100:a=0.3",
		"-f", "lavfi", "-i", "sine=f=440:d=180:r=44100",
		"-filter_complex", "[0][1]amerge=inputs=2", "-ac", "2", "-sample_fmt", "s16",
		"-c:a", "flac", imgPath)
	data, err := os.ReadFile(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	src := bytes.NewReader(data)
	img, err := Open(src, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if img.Rate() != 44100 || img.Samples() != 180*44100 {
		t.Fatalf("image: rate %d, %d samples", img.Rate(), img.Samples())
	}
	pcm := run("-i", imgPath, "-f", "s16le", "-")

	for _, c := range []struct{ start, end uint64 }{
		{0, 60 * 44100},                   // first track
		{60*44100 + 123, 120*44100 + 777}, // a middle one, cut mid-frame
		{150 * 44100, 0},                  // the last one
	} {
		p, err := img.Cut(src, c.start, c.end, Tags{Title: "Song", Artist: "Band", Number: 2})
		if err != nil {
			t.Fatal(err)
		}
		trackPath := filepath.Join(dir, "track.flac")
		if err := os.WriteFile(trackPath, readAll(t, p.NewReader(src)), 0o644); err != nil {
			t.Fatal(err)
		}
		got := run("-i", trackPath, "-f", "s16le", "-")
		from := p.first * img.block * 4 // 2 channels of 2 bytes
		if int64(len(got)) != int64(p.Samples())*4 {
			t.Fatalf("cut %d..%d: decoded %d samples, header says %d", c.start, c.end, len(got)/4, p.Samples())
		}
		if !bytes.Equal(got, pcm[from:from+int64(len(got))]) {
			t.Fatalf("cut %d..%d: samples differ from the image", c.start, c.end)
		}
		tags := strings.ToLower(string(run("-i", trackPath, "-f", "ffmetadata", "-")))
		if !strings.Contains(tags, "title=song") || !strings.Contains(tags, "artist=band") {
			t.Errorf("tags: %s", tags)
		}
	}
}
