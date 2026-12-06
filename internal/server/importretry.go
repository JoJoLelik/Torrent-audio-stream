package server

import (
	"log/slog"
	"slices"
	"strings"
	"time"

	"torrent-audio-stream/internal/playlistimport"
)

const (
	// importRetryAfter is how long after an import is over the songs it
	// did not find for a passing reason are looked up again on their own.
	importRetryAfter = 24 * time.Hour
	// importRetries is how many times a song is looked up again on its
	// own: a week of days, then it is left to «Искать снова».
	importRetries = 7
)

// passingWhy tells a song was not found for a reason that passes: no
// release brought its metadata (no seeders then), the time ran out, the
// search or the library failed. A release without the song, or none of
// the artist's at all, stays so.
func passingWhy(why string) bool {
	return strings.Contains(why, "none brought its metadata") || strings.Contains(why, "not found in ") ||
		strings.Contains(why, "search: ") || strings.HasPrefix(why, "library: ")
}

// retryLater looks up again, on their own, the songs an import did not
// find for a passing reason, a day after it was over: the one over the
// longest ago first, one at a time, and only while no import is under
// way.
func (s *Service) retryLater() {
	if s.opts.Search == nil || s.opts.Songs == nil || s.opts.SavedDir == "" {
		return
	}
	now := s.opts.Now()
	s.imports.mu.Lock()
	defer s.imports.mu.Unlock()
	if slices.ContainsFunc(s.imports.jobs, func(j *importJob) bool { return !over(j) }) {
		return
	}
	var pick *importJob
	for _, j := range s.imports.jobs {
		if j.State != playlistimport.JobDone || j.Replace != "" || now.Sub(j.Finished) < importRetryAfter {
			continue
		}
		if !slices.ContainsFunc(j.Missing, retryable) {
			continue
		}
		if pick == nil || j.Finished.Before(pick.Finished) {
			pick = j
		}
	}
	if pick == nil {
		return
	}
	var queue []playlistimport.Track
	var keep []playlistimport.Missing
	tries := map[playlistimport.Track]int{}
	for _, m := range pick.Missing {
		if retryable(m) {
			queue = append(queue, m.Track)
			tries[m.Track] = m.Tries + 1
		} else {
			keep = append(keep, m)
		}
	}
	pick.tries = tries
	slog.Info("import: songs not found looked up again on their own", "job", pick.ID, "playlist", pick.Playlist, "songs", len(queue))
	s.again(pick, queue, keep)
}

// retryable tells a song not found is to be looked up again on its own.
func retryable(m playlistimport.Missing) bool {
	return passingWhy(m.Why) && m.Tries < importRetries
}
