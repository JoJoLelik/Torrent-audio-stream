package server

import (
	"log/slog"
	"time"

	"torrent-audio-stream/internal/domain"
)

// The track playing comes before everything else. A peer serves our
// requests in the order they were made, and the library never withdraws
// one; on a slow swarm the piece the player waits for then comes after all
// that was asked for before it: the next tracks, the tracks skipped through,
// sheets and headers of a discography. AIMP gives up after 5 s without data
// and goes on to the next track, which waits the same way.
//
// So while the player plays a track not yet on disk, only its file is
// downloaded (the scheduler's focus). Once it is, the starts of the next
// tracks are; background reads of other files — headers, sheets, cutting
// other images — wait for both, as a reader's piece comes before any file's.
//
// Withdrawing the requests already made when the player waits (the
// library's DisallowDataDownload, then AllowDataDownload) was tried and made
// it worse: the player's own requests go too, and a piece cannot be asked
// for again until the peer acknowledges; one track waited 19 s more for it.
const (
	// focusEvery is how often whether the track playing is on disk is
	// looked at.
	focusEvery = time.Second
	// activeFor is how long after the player last opened or read a track
	// it counts as playing: a paused or stopped player lets the rest be
	// downloaded.
	activeFor = 30 * time.Second
)

// watchFocus keeps the focus up to date until the service closes.
func (s *Service) watchFocus() {
	defer s.wg.Done()
	t := time.NewTicker(focusEvery)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
			s.updateFocus()
		}
	}
}

// updateFocus turns the focus on while the player plays a track not on disk
// yet, and off otherwise; background reads of other files wait while the
// player plays and its track or the starts of the next ones are not on disk.
func (s *Service) updateFocus() {
	ref, number, ok := s.sched.Current()
	active := ok && s.playerActive()
	on := active && !s.onDisk(ref, number)
	hold := on || active && !s.nextOnDisk()
	if active {
		s.eng.Narrow(ref.InfoHash)
	}
	s.play.mu.Lock()
	if hold {
		s.play.focus = &ref
	} else {
		s.play.focus = nil
	}
	s.play.mu.Unlock()
	if s.sched.Focus(on) {
		slog.Debug("focus on the track playing", "on", on, "torrent", ref.InfoHash, "file", ref.FileIndex, "part", number)
		s.reschedule()
	}
}

// nextOnDisk tells whether the starts of the tracks after the current one
// are on disk, those whose start is known.
func (s *Service) nextOnDisk() bool {
	s.mu.Lock()
	tracks := s.queue.Tracks()
	s.mu.Unlock()
	next, n := s.sched.Next(tracks)
	for _, t := range next {
		off, ok := s.trackStart(t)
		if !ok {
			continue
		}
		if have, err := s.eng.Have(t.InfoHash, t.FileIndex, off, n); err == nil && !have {
			return false
		}
	}
	return true
}

// playerActive tells whether the player opened or read a track lately, or
// waits for data now.
func (s *Service) playerActive() bool {
	s.play.mu.Lock()
	stalled := len(s.play.stalled) > 0
	s.play.mu.Unlock()
	s.listen.mu.Lock()
	last := s.listen.active
	s.listen.mu.Unlock()
	return stalled || s.opts.Now().Sub(last) < activeFor
}

// onDisk tells whether a track is all on disk: a whole file, or a part of an
// album image from its first frame to the next part's (to the end of the
// image while the next part is not cut).
func (s *Service) onDisk(ref domain.TrackRef, number int) bool {
	var t domain.Track
	var err error
	if number > 0 {
		t, err = s.part(ref.InfoHash, ref.FileIndex, number)
	} else {
		t, err = s.Track(ref.InfoHash, ref.FileIndex)
	}
	if err != nil {
		return true // gone: nothing to wait for
	}
	from, end := int64(0), t.Size
	if t.IsPart() {
		if off, ok := s.trackStart(t); ok {
			from = off
		}
		next := t
		next.Number++
		next.Start = max(t.End, t.Start+1)
		if off, ok := s.trackStart(next); ok && off > from {
			end = off
		}
	}
	have, err := s.eng.Have(ref.InfoHash, ref.FileIndex, from, end-from)
	return err != nil || have
}
