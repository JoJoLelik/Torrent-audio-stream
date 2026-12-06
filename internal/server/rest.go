package server

import (
	"errors"
	"log/slog"
	"math/rand/v2"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine"
)

// A release in the torrent client costs a few megabytes and its share of
// connections and announces whether anything moves or not (engine.Rest).
// So a release is in the client only while it is of use there: something
// reads it, it is being saved, or it has data to fetch or upload to pay
// back, and bytes move. Otherwise it rests:
//
//   - nothing to fetch and its upload paid back (the seed policy): it rests
//     until something needs it, a reader or a plan asking for a piece;
//   - stalled, data to fetch or upload owed but nothing moved for a while:
//     it rests too, and is woken after a random while to try again, longer
//     each time it is found stalled, as a torrent client puts a stalled
//     download behind the others.
const (
	restUnused  = 10 * time.Minute // no reader this long: the release may rest
	restStalled = 15 * time.Minute // nothing moved this long: stalled
	stallMax    = 4 * time.Hour    // the longest a stalled release rests
)

type restState struct {
	moved   time.Time     // bytes last moved, either way
	wakeAt  time.Time     // a stalled release is woken then; zero: on demand only
	backoff time.Duration // the last rest of a stalled release
}

// restStateLocked is the rest state of a release. Caller holds mu.
func (s *Service) restStateLocked(hash string, now time.Time) *restState {
	rs := s.rests[hash]
	if rs == nil {
		rs = &restState{moved: now}
		s.rests[hash] = rs
	}
	return rs
}

// moved notes that bytes of a release moved. Caller holds mu.
func (s *Service) movedLocked(hash string, now time.Time) {
	rs := s.restStateLocked(hash, now)
	rs.moved, rs.backoff = now, 0
}

// rest puts to rest the releases of no use in the client and wakes the
// stalled ones whose time has come.
func (s *Service) rest(now time.Time) {
	s.mu.Lock()
	rels := s.queue.Releases()
	s.mu.Unlock()
	for _, r := range rels {
		if r.State != domain.StateReady {
			continue
		}
		h := r.InfoHash
		s.mu.Lock()
		rs := s.restStateLocked(h, now)
		wakeAt := rs.wakeAt
		moved := rs.moved
		s.mu.Unlock()
		if s.eng.Resting(h) {
			if wakeAt.IsZero() || now.Before(wakeAt) {
				continue
			}
			s.mu.Lock()
			rs.wakeAt, rs.moved = time.Time{}, now
			s.mu.Unlock()
			if err := s.eng.Wake(h); err != nil {
				slog.Warn("wake", "torrent", h, "err", err)
				continue
			}
			slog.Info("release woken to try again", "torrent", h, "name", r.Name)
			continue
		}
		if r.Saving() || s.tracksSaving(h) || now.Sub(s.eng.LastUsed(h)) < restUnused {
			continue
		}
		wants := s.eng.Wants(h)
		owes := !s.opts.Policy.Verdict(r, now).Done()
		var wake time.Time
		stalled := wants || owes
		if stalled {
			if now.Sub(moved) < restStalled {
				continue
			}
			s.mu.Lock()
			rs.backoff = min(max(rs.backoff*2, restStalled), stallMax)
			wake = now.Add(rs.backoff/2 + rand.N(rs.backoff/2))
			s.mu.Unlock()
		}
		// A stalled release's readers wait for what does not come: they
		// end with an error, and the next wake reads again.
		if err := s.eng.Rest(h, stalled); err != nil {
			if !errors.Is(err, engine.ErrBusy) {
				slog.Warn("rest", "torrent", h, "err", err)
			}
			continue
		}
		s.mu.Lock()
		rs.wakeAt = wake
		s.mu.Unlock()
		if wake.IsZero() {
			slog.Info("release resting", "torrent", h, "name", r.Name)
		} else {
			slog.Info("release stalled, resting", "torrent", h, "name", r.Name,
				"wants", wants, "owes", owes, "wake", wake.Format(time.DateTime))
		}
	}
}
