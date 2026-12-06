package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/flacsplit"
)

// Tracks cut from FLAC album images are served as FLAC files of their own
// (see flacsplit). Parsing an image and finding where a track lies in it
// reads the image around the track's ends, so both are kept for the life of
// the process.

type partKey struct {
	ref    domain.TrackRef
	number int
}

type parts struct {
	mu     sync.Mutex
	images map[domain.TrackRef]*flacsplit.Image
	cuts   map[partKey]*flacsplit.Part
	precut map[domain.TrackRef]bool // images whose tracks are cut in the background
}

// OpenPart opens a track cut from a FLAC album image and makes its file the
// current one for the scheduler. It returns the track file and its size.
func (s *Service) OpenPart(ctx context.Context, hash string, file, number int) (io.ReadSeekCloser, int64, domain.Track, error) {
	t, err := s.part(hash, file, number)
	if err != nil {
		return nil, 0, domain.Track{}, err
	}
	// Before the cut: if the player gives up waiting, the cut goes on.
	s.precut(hash, file, number)
	rc, size, err := s.openPlayer(ctx, hash, file)
	if err != nil {
		return nil, 0, domain.Track{}, fmt.Errorf("open %s/%d: %w", hash, file, err)
	}
	p, err := s.cut(&engineAt{s: s, ctx: ctx, hash: hash, file: file}, size, t)
	if err != nil {
		rc.Close()
		return nil, 0, domain.Track{}, err
	}
	s.mu.Lock()
	if r := s.queue.Get(hash); r != nil {
		r.PlayedAt = s.opts.Now()
	}
	s.mu.Unlock()
	s.sched.Opened(t)
	s.reschedule()
	return s.listened(struct {
		io.ReadSeeker
		io.Closer
	}{p.NewReader(&readerAt{rs: rc}), rc}, hash, t, nil, p.Size()), p.Size(), t, nil
}

func (s *Service) part(hash string, file, number int) (domain.Track, error) {
	s.mu.Lock()
	r := s.queue.Get(hash)
	if r == nil {
		s.mu.Unlock()
		return domain.Track{}, domain.ErrNotFound
	}
	state, tracks := r.State, r.Tracks
	s.mu.Unlock()
	if state != domain.StateReady {
		return domain.Track{}, domain.ErrNotReady
	}
	for _, t := range tracks {
		if t.FileIndex == file && t.Number == number && t.IsPart() {
			return t, nil
		}
	}
	return domain.Track{}, domain.ErrNotFound
}

func (s *Service) cut(src io.ReaderAt, size int64, t domain.Track) (*flacsplit.Part, error) {
	key := partKey{t.Ref(), t.Number}
	s.parts.mu.Lock()
	if p, ok := s.parts.cuts[key]; ok {
		s.parts.mu.Unlock()
		return p, nil
	}
	img := s.parts.images[t.Ref()]
	s.parts.mu.Unlock()

	// Two requests for one track may cut it twice; the results are equal.
	var err error
	if img == nil {
		if img, err = flacsplit.Open(src, size); err != nil {
			if errors.Is(err, flacsplit.ErrUnsupported) {
				err = fmt.Errorf("%w: %w", domain.ErrUnsupported, err)
			}
			return nil, err
		}
	}
	rate := int64(img.Rate())
	sample := func(d time.Duration) uint64 {
		return uint64((int64(d)*rate + int64(time.Second)/2) / int64(time.Second)) //nolint:gosec // a position in the image, not negative
	}
	p, err := img.Cut(src, sample(t.Start), sample(t.End), flacsplit.Tags{
		Title: t.Title, Artist: t.Artist, Album: t.Album, Number: t.Number,
	})
	if err != nil {
		return nil, err
	}

	s.parts.mu.Lock()
	defer s.parts.mu.Unlock()
	if s.parts.images == nil {
		s.parts.images = map[domain.TrackRef]*flacsplit.Image{}
		s.parts.cuts = map[partKey]*flacsplit.Part{}
	}
	s.parts.images[t.Ref()] = img
	s.parts.cuts[key] = p
	return p, nil
}

// trackStart is where a track starts in its file, for the scheduler to fetch
// it ahead: a part of an image starts at its first frame, known once the
// part is cut (precut does that for the rest of an image as soon as one of
// its tracks plays). The first part starts with the image's audio, which is
// the start of the file as far as pieces go.
func (s *Service) trackStart(t domain.Track) (int64, bool) {
	if !t.IsPart() || t.Start == 0 {
		return 0, true
	}
	s.parts.mu.Lock()
	defer s.parts.mu.Unlock()
	p := s.parts.cuts[partKey{t.Ref(), t.Number}]
	if p == nil {
		return 0, false
	}
	return p.Begin(), true
}

// forgetParts drops what is known about a release's images.
func (s *Service) forgetParts(hash string) {
	s.parts.mu.Lock()
	defer s.parts.mu.Unlock()
	for ref := range s.parts.images {
		if ref.InfoHash == hash {
			delete(s.parts.images, ref)
		}
	}
	for k := range s.parts.cuts {
		if k.ref.InfoHash == hash {
			delete(s.parts.cuts, k)
		}
	}
	for ref := range s.parts.precut {
		if ref.InfoHash == hash {
			delete(s.parts.precut, ref)
		}
	}
}

// engineAt reads a torrent file at random places, each read with a reader of
// its own, so that reads can run at the same time: cutting a track looks for
// both its ends at once. Reads block until the data has been downloaded.
type engineAt struct {
	s    *Service
	ctx  context.Context
	hash string
	file int
	// background reads are not the player's: waiting for data does not
	// hold back other reads.
	background bool
}

func (e *engineAt) ReadAt(b []byte, off int64) (int, error) {
	// Short reads around a track's ends: no readahead, which would share
	// the bandwidth between the piece wanted and the one after it.
	open := e.s.openPlayerNear
	if e.background {
		open = e.s.eng.OpenNear
	}
	rc, _, err := open(e.ctx, e.hash, e.file)
	if err != nil {
		return 0, err
	}
	defer rc.Close()
	return (&readerAt{rs: rc}).ReadAt(b, off)
}

// readerAt turns one torrent file reader into the random access flacsplit
// needs; playing a track reads on from where it was, which keeps the
// reader's readahead useful. Reads block until the data has been downloaded.
type readerAt struct {
	mu sync.Mutex
	rs io.ReadSeeker
}

func (r *readerAt) ReadAt(b []byte, off int64) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, err := r.rs.Seek(off, io.SeekStart); err != nil {
		return 0, err
	}
	return io.ReadFull(r.rs, b)
}
