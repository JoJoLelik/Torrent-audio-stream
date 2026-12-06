package server

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"torrent-audio-stream/internal/ape"
	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/flacenc"
	"torrent-audio-stream/internal/flactag"
)

func isAPE(p string) bool { return strings.EqualFold(path.Ext(p), ".ape") }

// cutAPE decodes a track of an APE image and codes it as FLAC, with the
// tags of the image's sheet: a FLAC file of its own, the same samples. APE
// frames are seconds long and cannot be cut at a sample the way FLAC frames
// can, so the track is decoded. src reads the image (size bytes); only the
// frames of the track are read. The result is a temporary file in dir,
// removed on Close.
func cutAPE(src io.ReaderAt, size int64, t domain.Track, dir string) (io.ReadCloser, int64, error) {
	img, err := ape.Open(src, size)
	if err != nil {
		if errors.Is(err, ape.ErrUnsupported) || errors.Is(err, ape.ErrNotAPE) {
			err = fmt.Errorf("%w: %w", domain.ErrUnsupported, err)
		}
		return nil, 0, err
	}
	rate := int64(img.Rate)
	sample := func(d time.Duration) int64 {
		return (int64(d)*rate + int64(time.Second)/2) / int64(time.Second)
	}
	from, to := sample(t.Start), img.Samples
	if t.End > 0 {
		to = min(sample(t.End), img.Samples)
	}
	if from >= to {
		return nil, 0, fmt.Errorf("%w: the track is past the image's end", domain.ErrNotFound)
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, 0, err
	}
	raw, err := os.CreateTemp(dir, ".tas-cut-*.flac")
	if err != nil {
		return nil, 0, err
	}
	defer func() {
		raw.Close()
		os.Remove(raw.Name())
	}()
	enc, err := flacenc.New(raw, img.Rate, img.Channels, img.Bits, uint64(to-from)) //nolint:gosec // from < to, samples of a track
	if err != nil {
		return nil, 0, err
	}
	if err := img.Decode(src, from, to, enc.Write); err != nil {
		return nil, 0, err
	}
	if err := enc.Close(); err != nil {
		return nil, 0, err
	}
	if _, err := raw.Seek(0, io.SeekStart); err != nil {
		return nil, 0, err
	}

	out, err := os.CreateTemp(dir, ".tas-cut-*.flac")
	if err != nil {
		return nil, 0, err
	}
	tags := [][2]string{{"TITLE", t.Title}, {"ARTIST", t.Artist}, {"ALBUM", t.Album}}
	if t.Number > 0 {
		tags = append(tags, [2]string{"TRACKNUMBER", strconv.Itoa(t.Number)})
	}
	n, err := flactag.Copy(out, raw, flactag.Edit{Tags: nonEmpty(tags)})
	if err == nil {
		_, err = out.Seek(0, io.SeekStart)
	}
	if err != nil {
		out.Close()
		os.Remove(out.Name())
		return nil, 0, err
	}
	return tempFile{out}, n, nil
}

func nonEmpty(tags [][2]string) [][2]string {
	var out [][2]string
	for _, t := range tags {
		if t[1] != "" {
			out = append(out, t)
		}
	}
	return out
}

// tempFile is a file that is removed when closed.
type tempFile struct{ *os.File }

func (f tempFile) Close() error {
	err := f.File.Close()
	os.Remove(f.Name())
	return err
}
