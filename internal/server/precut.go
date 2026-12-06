package server

import (
	"log/slog"
	"slices"
	"time"

	"torrent-audio-stream/internal/domain"
)

// A player gives a track a few seconds to start (AIMP five) and skips it
// otherwise. A track cut from an album image has no size until both its ends
// are found in the image, and on a slow swarm the pieces there take longer
// than that to arrive. So once a track of an image is opened, it and the
// image's other tracks are cut in the background, the next ones first: a
// player that gave up finds its track cut when it comes back, and moving on,
// or jumping to another track of the album, finds its track cut and the
// start of it downloaded. The search makes way for the player like header
// reads do.

// precut cuts the tracks of an image: the one numbered from, those after it,
// then those before it. Each image is cut once over.
func (s *Service) precut(hash string, file, from int) {
	ref := domain.TrackRef{InfoHash: hash, FileIndex: file}
	s.parts.mu.Lock()
	if s.parts.precut == nil {
		s.parts.precut = map[domain.TrackRef]bool{}
	}
	if s.parts.precut[ref] {
		s.parts.mu.Unlock()
		return
	}
	s.parts.precut[ref] = true
	s.parts.mu.Unlock()

	s.mu.Lock()
	var todo []domain.Track
	if r := s.queue.Get(hash); r != nil {
		for _, t := range r.Tracks {
			if t.FileIndex == file && t.IsPart() {
				todo = append(todo, t)
			}
		}
	}
	s.mu.Unlock()
	// From from on in order, then those before it.
	slices.SortFunc(todo, func(a, b domain.Track) int {
		if (a.Number >= from) != (b.Number >= from) {
			if a.Number >= from {
				return -1
			}
			return 1
		}
		return a.Number - b.Number
	})
	if len(todo) == 0 {
		return
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		start := time.Now()
		done := 0
		for _, t := range todo {
			for s.waitCalm(s.ctx, ref) {
				ctx, preempted := s.headContext(s.ctx, ref)
				_, err := s.cut(&engineAt{s: s, ctx: ctx, hash: hash, file: file, background: true}, t.Size, t)
				if preempted() && s.ctx.Err() == nil {
					continue // the player needed the bandwidth; again
				}
				if err != nil {
					slog.Debug("precut", "torrent", hash, "file", file, "track", t.Number, "err", err)
				} else {
					done++
					// Where it starts is known now: if it plays next,
					// the scheduler fetches its start.
					s.reschedule()
				}
				break
			}
			if s.ctx.Err() != nil {
				return
			}
		}
		slog.Debug("image precut", "torrent", hash, "file", file, "tracks", done, "of", len(todo),
			"took", time.Since(start).Round(time.Millisecond))
	}()
}
