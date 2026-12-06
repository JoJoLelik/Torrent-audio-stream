package server

import (
	"context"
	"io"
	"sync"
	"time"

	"torrent-audio-stream/internal/domain"
)

// The player comes first. Reading headers ahead of playback fetches a piece
// per file, eight at a time, and the engine gives those pieces the same
// priority as the one the player waits for; on a slow swarm with big pieces
// the player then gets no byte for longer than it waits (AIMP gives up after
// 5 s and skips to the next track). So a player read that waits for data
// stops the background reads of other files, and they go on once playback
// has had its data for a while. Background reads of the file the player
// waits for go on: they want the same pieces.
const (
	// stallAfter is how long a player read may wait before background
	// reads make way: a read served from disk returns at once.
	stallAfter = 100 * time.Millisecond
	// calmFor is how long after the last wait background reads resume.
	calmFor = 3 * time.Second
)

type playback struct {
	mu      sync.Mutex
	stalled map[domain.TrackRef]int       // player reads waiting for data now, by file
	last    map[domain.TrackRef]time.Time // when the last of them stopped waiting
	reads   map[int]*headRead
	next    int

	// focus is the file playing while it or the starts of the next tracks
	// are not on disk: background reads of other files wait (focus.go).
	focus *domain.TrackRef
}

// headRead is a background read in flight that a stalled player can cancel.
type headRead struct {
	ref       domain.TrackRef // the file it reads; zero for none in particular
	cancel    context.CancelFunc
	preempted bool
}

// openPlayer opens a file for the player: like eng.Open, but its reads
// that wait for data hold back background reads of other files.
func (s *Service) openPlayer(ctx context.Context, hash string, file int) (io.ReadSeekCloser, int64, error) {
	return s.openWatched(s.eng.Open, ctx, hash, file)
}

// openPlayerNear is openPlayer without readahead; see engine.OpenNear.
func (s *Service) openPlayerNear(ctx context.Context, hash string, file int) (io.ReadSeekCloser, int64, error) {
	return s.openWatched(s.eng.OpenNear, ctx, hash, file)
}

type opener func(ctx context.Context, hash string, file int) (io.ReadSeekCloser, int64, error)

func (s *Service) openWatched(open opener, ctx context.Context, hash string, file int) (io.ReadSeekCloser, int64, error) {
	rc, size, err := open(ctx, hash, file)
	if err != nil {
		return nil, 0, err
	}
	return &playerReader{ReadSeekCloser: rc, s: s, ref: domain.TrackRef{InfoHash: hash, FileIndex: file}}, size, nil
}

type playerReader struct {
	io.ReadSeekCloser
	s   *Service
	ref domain.TrackRef
}

func (r *playerReader) Read(p []byte) (int, error) {
	t := time.AfterFunc(stallAfter, func() { r.s.stall(r.ref) })
	n, err := r.ReadSeekCloser.Read(p)
	if !t.Stop() {
		r.s.unstall(r.ref)
	}
	return n, err
}

// stall marks a player read of a file waiting for data and cancels the
// background reads of other files.
func (s *Service) stall(ref domain.TrackRef) {
	s.play.mu.Lock()
	defer s.play.mu.Unlock()
	if s.play.stalled == nil {
		s.play.stalled = map[domain.TrackRef]int{}
	}
	s.play.stalled[ref]++
	for _, h := range s.play.reads {
		if h.ref != ref && !h.preempted {
			h.preempted = true
			h.cancel()
		}
	}
}

func (s *Service) unstall(ref domain.TrackRef) {
	s.play.mu.Lock()
	defer s.play.mu.Unlock()
	if s.play.stalled[ref]--; s.play.stalled[ref] <= 0 {
		delete(s.play.stalled, ref)
	}
	if s.play.last == nil {
		s.play.last = map[domain.TrackRef]time.Time{}
	}
	s.play.last[ref] = time.Now()
}

// calm reports whether background reads of a file may go on: no player
// read of another file waits for data, and none has for calmFor, and the
// player is not playing another file that is not on disk yet.
func (s *Service) calm(ref domain.TrackRef) bool {
	s.play.mu.Lock()
	defer s.play.mu.Unlock()
	if s.play.focus != nil && *s.play.focus != ref {
		return false
	}
	for r := range s.play.stalled {
		if r != ref {
			return false
		}
	}
	for r, t := range s.play.last {
		if time.Since(t) >= calmFor {
			delete(s.play.last, r)
		} else if r != ref {
			return false
		}
	}
	return true
}

// waitCalm waits until background reads of a file may go on, or ctx ends.
func (s *Service) waitCalm(ctx context.Context, ref domain.TrackRef) bool {
	for !s.calm(ref) {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(200 * time.Millisecond):
		}
	}
	return ctx.Err() == nil
}

// headContext is a context for one background read of a file that a player
// stalled on another file cancels. done unregisters it and tells whether
// the player did.
func (s *Service) headContext(ctx context.Context, ref domain.TrackRef) (context.Context, func() bool) {
	ctx, cancel := context.WithCancel(ctx)
	s.play.mu.Lock()
	defer s.play.mu.Unlock()
	if s.play.reads == nil {
		s.play.reads = map[int]*headRead{}
	}
	id := s.play.next
	s.play.next++
	h := &headRead{ref: ref, cancel: cancel}
	s.play.reads[id] = h
	return ctx, func() bool {
		s.play.mu.Lock()
		defer s.play.mu.Unlock()
		delete(s.play.reads, id)
		cancel()
		return h.preempted
	}
}
