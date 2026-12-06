package server

import (
	"io"
	"sync"
	"time"

	"torrent-audio-stream/internal/domain"
)

// What the player plays now, and how far into it, as far as the daemon can
// tell from the player's reads: a track starts playing when the player
// starts reading it and goes on in real time from there. A read that starts
// where the player stopped reading a moment before goes on the same play (AIMP
// reconnects when it waits too long); one that starts elsewhere is a seek,
// placed in time in proportion to the bytes. A pause is not seen: the
// player has its buffer to read from and stops reading anyway.
const (
	// playedAfter is how much a read must have brought for its track to
	// count as playing: less is a look at the header.
	playedAfter = 256 << 10
	// sameWithin is how soon a read that goes on where another stopped
	// counts as the same play.
	sameWithin = 30 * time.Second
	// idleAfter is how long after the player last read a track whose length
	// is unknown it no longer counts as playing.
	idleAfter = 30 * time.Second
)

type listening struct {
	mu    sync.Mutex
	plays []*play // the latest last, a few
	// active is when the player last opened or read a track.
	active time.Time
}

type play struct {
	hash string
	t    domain.Track
	// tracks are those of the same file, for a whole album image played
	// from one URL: which plays is found by the position.
	tracks []domain.Track
	size   int64

	base    time.Duration // position when it started
	started time.Time
	end     int64 // offset past the last byte read
	last    time.Time
	bytes   int64
}

func (p *play) length() time.Duration { return p.t.Length() }

// position at now, within the track as far as its length is known.
func (p *play) position(now time.Time) time.Duration {
	pos := p.base + now.Sub(p.started)
	if l := p.length(); l > 0 && pos > l {
		pos = l
	}
	return pos
}

func (p *play) live(now time.Time) bool {
	if l := p.length(); l > 0 {
		return p.base+now.Sub(p.started) < l+5*time.Second
	}
	return now.Sub(p.last) < idleAfter
}

// listenReader is a track's reader for the player that tells listening
// what is read.
type listenReader struct {
	io.ReadSeekCloser
	s      *Service
	hash   string
	t      domain.Track
	tracks []domain.Track
	size   int64

	off int64 // where the next read starts
	p   *play // nil until the first read after a seek
}

func (s *Service) listened(rc io.ReadSeekCloser, hash string, t domain.Track, tracks []domain.Track, size int64) io.ReadSeekCloser {
	s.listen.mu.Lock()
	s.listen.active = s.opts.Now()
	s.listen.mu.Unlock()
	return &listenReader{ReadSeekCloser: rc, s: s, hash: hash, t: t, tracks: tracks, size: size}
}

func (r *listenReader) Seek(off int64, whence int) (int64, error) {
	n, err := r.ReadSeekCloser.Seek(off, whence)
	if err == nil && n != r.off {
		r.off, r.p = n, nil
	}
	return n, err
}

func (r *listenReader) Read(b []byte) (int, error) {
	n, err := r.ReadSeekCloser.Read(b)
	if n > 0 {
		r.s.heard(r, n)
	}
	return n, err
}

// heard records n bytes read at r.off.
func (s *Service) heard(r *listenReader, n int) {
	now := s.opts.Now()
	l := &s.listen
	l.mu.Lock()
	defer l.mu.Unlock()
	if r.p == nil {
		r.p = l.begin(r, now)
	}
	r.off += int64(n)
	r.p.end, r.p.last = r.off, now
	l.active = now
	r.p.bytes += int64(n)
}

// begin finds the play a read at r.off goes on, or starts one.
func (l *listening) begin(r *listenReader, now time.Time) *play {
	for _, p := range l.plays {
		if p.hash == r.hash && p.t.Ref() == r.t.Ref() && p.t.Number == r.t.Number && p.end == r.off && now.Sub(p.last) < sameWithin {
			return p
		}
	}
	p := &play{hash: r.hash, t: r.t, tracks: r.tracks, size: r.size, started: now, last: now, end: r.off}
	if r.off > 0 && r.size > 0 {
		if length := p.length(); length > 0 {
			p.base = time.Duration(float64(length) * float64(r.off) / float64(r.size))
		}
	}
	l.plays = append(l.plays, p)
	if len(l.plays) > 8 {
		l.plays = l.plays[1:]
	}
	return p
}

// Playing returns what the player plays now: of the plays that have
// brought it enough to be playing, the one started last, if it has not
// ended. False when nothing plays.
func (s *Service) Playing() (domain.Playing, bool) {
	now := s.opts.Now()
	l := &s.listen
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.plays) - 1; i >= 0; i-- {
		p := l.plays[i]
		if p.bytes < playedAfter {
			continue
		}
		if !p.live(now) {
			return domain.Playing{}, false
		}
		t, pos := p.t, p.position(now)
		// A whole album image: the part the position is in.
		for _, pt := range p.tracks {
			if pt.Start <= pos && (pt.End == 0 || pos < pt.End) {
				t, pos = pt, pos-pt.Start
				break
			}
		}
		return domain.Playing{InfoHash: p.hash, Track: t, Position: pos, Since: now.Sub(p.started)}, true
	}
	return domain.Playing{}, false
}
