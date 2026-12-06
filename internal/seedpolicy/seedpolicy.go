// Package seedpolicy decides when a release has been seeded enough and which
// releases the cache may delete. Pure logic over counters and timestamps.
package seedpolicy

import (
	"slices"
	"time"

	"torrent-audio-stream/internal/domain"
)

// Policy is "upload as much as was downloaded", with fallbacks so that a
// release nobody wants does not occupy the disk forever.
type Policy struct {
	Ratio   float64       // uploaded/downloaded at which a release is done
	MaxTime time.Duration // a release is done this long after it was added, 0 = never
	Idle    time.Duration // ... or after this long without uploading anything, 0 = never
}

type Verdict string

const (
	Seeding      Verdict = "seeding"       // owes upload, keep
	RatioReached Verdict = "ratio_reached" // paid back, may be evicted
	Expired      Verdict = "expired"       // ratio not reached but a fallback fired, may be evicted
)

// Done reports whether the release may be evicted without breaking the policy.
func (v Verdict) Done() bool { return v != Seeding }

func (p Policy) Verdict(r domain.Release, now time.Time) Verdict {
	s := r.Seed
	if float64(s.Uploaded) >= float64(s.Downloaded)*p.Ratio {
		return RatioReached
	}
	if p.MaxTime > 0 && now.Sub(r.AddedAt) >= p.MaxTime {
		return Expired
	}
	if p.Idle > 0 {
		last := s.LastUploadAt
		if last.Before(r.AddedAt) {
			last = r.AddedAt
		}
		if now.Sub(last) >= p.Idle {
			return Expired
		}
	}
	return Seeding
}

// Candidate is a release as the cache sees it.
type Candidate struct {
	InfoHash string
	Size     int64 // bytes on disk
	Queued   bool
	// Spare is a release never listened to: fetched for a song or two
	// copied out of it, by an import or one by one.
	Spare    bool
	Verdict  Verdict
	LastUsed time.Time
}

// Evict picks releases to delete so that used bytes fit into limit.
//
// Releases in the queue are never evicted: the user is going to listen to
// them. Among the rest, the spare releases go first: a few files of each,
// never listened to. Then releases that are done, least recently used
// first; then, only if that is not enough, releases still owing upload. The
// cache limit wins over the ratio: it is the fallback for swarms that will
// never take back what was downloaded.
//
// limit <= 0 means no limit. The result may still not fit if the queue alone
// is over the limit.
func Evict(cands []Candidate, used, limit int64) []string {
	if limit <= 0 || used <= limit {
		return nil
	}
	var pool []Candidate
	for _, c := range cands {
		if !c.Queued {
			pool = append(pool, c)
		}
	}
	slices.SortStableFunc(pool, func(a, b Candidate) int {
		if a.Spare != b.Spare {
			if a.Spare {
				return -1
			}
			return 1
		}
		if a.Verdict.Done() != b.Verdict.Done() {
			if a.Verdict.Done() {
				return -1
			}
			return 1
		}
		return a.LastUsed.Compare(b.LastUsed)
	})
	var out []string
	for _, c := range pool {
		if used <= limit {
			break
		}
		out = append(out, c.InfoHash)
		used -= c.Size
	}
	return out
}

// Ratio is uploaded/downloaded, 0 when nothing was downloaded.
func Ratio(s domain.SeedStats) float64 {
	if s.Downloaded == 0 {
		return 0
	}
	return float64(s.Uploaded) / float64(s.Downloaded)
}
