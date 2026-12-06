package server

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine"
	"torrent-audio-stream/internal/meta"
)

// heads holds what the headers of audio files said: duration, tags, frame
// length (see meta.ReadHead). A
// header is read only once its data is on disk, so this fills in as tracks
// get downloaded; after a restart it fills in again from the disk.
type heads struct {
	mu   sync.Mutex
	info map[domain.TrackRef]*meta.HeadInfo // nil value: read, not usable
}

// unreadHeads returns the files of ready releases whose header has not
// been read yet, each file once. Caller holds s.mu.
func (s *Service) unreadHeads(hash string) []domain.Track {
	s.heads.mu.Lock()
	defer s.heads.mu.Unlock()
	var out []domain.Track
	seen := map[domain.TrackRef]bool{}
	for _, r := range s.queue.Releases() {
		if r.State != domain.StateReady || hash != "" && r.InfoHash != hash {
			continue
		}
		for _, t := range r.Tracks {
			ref := t.Ref()
			if _, done := s.heads.info[ref]; !done && meta.HasHead(t.Path) && !seen[ref] {
				seen[ref] = true
				out = append(out, t)
			}
		}
	}
	return out
}

// ScanHeads reads the headers of audio files whose start is already on disk
// and has not been read yet, and puts what they say into the tracks. It
// downloads nothing.
func (s *Service) ScanHeads() {
	s.mu.Lock()
	todo := s.unreadHeads("")
	s.mu.Unlock()

	read := map[string]int{}
	for _, t := range todo {
		head, ok := s.eng.Head(t.InfoHash, t.FileIndex, meta.HeadSize)
		if !ok {
			continue
		}
		s.putHead(t, head)
		read[t.InfoHash]++
	}
	for hash, n := range read {
		s.updateHeads(hash)
		slog.Debug("headers read", "torrent", hash, "files", n)
	}
}

// readHead makes sure a track's header has been read, fetching it if not:
// a save names its folder and tags after the artist, so it must not go by
// a guess from the release's name. The release returned has the header
// applied; on a failure it is the one given.
func (s *Service) readHead(ctx context.Context, r domain.Release, t domain.Track) domain.Release {
	ref := t.Ref()
	s.heads.mu.Lock()
	_, done := s.heads.info[ref]
	s.heads.mu.Unlock()
	if done || !meta.HasHead(t.Path) {
		return r
	}
	head, err := s.eng.ReadHead(ctx, r.InfoHash, t.FileIndex, meta.HeadSize)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("header", "torrent", r.InfoHash, "file", t.Path, "err", err)
		}
		return r
	}
	s.putHead(t, head)
	s.updateHeads(r.InfoHash)
	if cur, ok := s.Release(r.InfoHash); ok {
		return cur
	}
	return r
}

func (s *Service) putHead(t domain.Track, head []byte) {
	ref := t.Ref()
	info, err := meta.ReadHead(t.Path, head)
	var p *meta.HeadInfo
	if err == nil {
		p = &info
	} else {
		slog.Debug("header", "torrent", ref.InfoHash, "file", ref.FileIndex, "err", err)
	}
	s.heads.mu.Lock()
	if s.heads.info == nil {
		s.heads.info = map[domain.TrackRef]*meta.HeadInfo{}
	}
	s.heads.info[ref] = p
	s.heads.mu.Unlock()
}

func (s *Service) updateHeads(hash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.queue.Get(hash); r != nil {
		s.applyHeads(r)
		r.Rev++
	}
}

// applyHeads puts the headers read so far into a release's tracks. Caller
// holds s.mu. The track list is replaced, not changed in place: callers may
// still hold the old one.
func (s *Service) applyHeads(r *domain.Release) {
	s.heads.mu.Lock()
	defer s.heads.mu.Unlock()
	var tracks []domain.Track
	for i, t := range r.Tracks {
		info := s.heads.info[t.Ref()]
		if info == nil {
			continue
		}
		if tracks == nil {
			tracks = append([]domain.Track(nil), r.Tracks...)
		}
		tracks[i] = meta.WithHead(t, *info)
	}
	if tracks != nil {
		r.Tracks = tracks
	}
}

func (s *Service) forgetHeads(hash string) {
	s.heads.mu.Lock()
	defer s.heads.mu.Unlock()
	for ref := range s.heads.info {
		if ref.InfoHash == hash {
			delete(s.heads.info, ref)
		}
	}
}

// Fetching every header up front costs a piece per file, less what is
// already on disk (the sheets of a discography bring the starts of their
// images with them). That is a few
// megabytes for an album and gigabytes for a discography with big pieces,
// whose headers are left to arrive with playback. See Options.HeadBudget.
const (
	headBudget     = 64 << 20
	headBudgetPart = 50 // or this fraction of the release, if larger
	headWorkers    = 8

	headInterval = 5 * time.Second
)

// fetchHeads downloads the starts of a release's audio files and reads their
// headers, if that is cheap enough; see Options.HeadBudget.
func (s *Service) fetchHeads(hash string) {
	defer s.wg.Done()
	s.mu.Lock()
	files := s.unreadHeads(hash)
	var size int64
	if r := s.queue.Get(hash); r != nil {
		seen := map[domain.TrackRef]bool{}
		for _, t := range r.Tracks {
			if !seen[t.Ref()] {
				seen[t.Ref()] = true
				size += t.Size
			}
		}
	}
	s.mu.Unlock()
	budget := s.opts.HeadBudget
	if budget == 0 {
		budget = max(headBudget, size/headBudgetPart)
	}
	idxs := make([]int, len(files))
	for i, t := range files {
		idxs[i] = t.FileIndex
	}
	cost := s.eng.HeadsMissing(hash, idxs, meta.HeadSize)
	if len(files) == 0 || cost > budget {
		if len(files) > 0 {
			slog.Info("headers left for playback", "torrent", hash, "files", len(files), "cost", cost, "budget", budget)
		}
		return
	}

	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Minute)
	defer cancel()
	start := time.Now()
	var wg sync.WaitGroup
	next := make(chan domain.Track)
	for range min(len(files), headWorkers) {
		wg.Go(func() {
			for t := range next {
				var head []byte
				var err error
				for s.waitCalm(ctx, domain.TrackRef{}) {
					hctx, done := s.headContext(ctx, domain.TrackRef{})
					head, err = s.eng.ReadHead(hctx, hash, t.FileIndex, meta.HeadSize)
					if !done() || err == nil {
						break
					}
					// The player needs the bandwidth; read this one later.
				}
				if errors.Is(err, engine.ErrRested) {
					// Stalled and put to rest: ScanHeads finds them later.
					cancel()
				}
				if head == nil && err == nil {
					err = ctx.Err()
				}
				if err != nil {
					if ctx.Err() == nil {
						slog.Warn("header", "torrent", hash, "file", t.Path, "err", err)
					}
					continue
				}
				s.putHead(t, head)
			}
		})
	}
	for _, t := range files {
		next <- t
	}
	close(next)
	wg.Wait()
	s.updateHeads(hash)
	slog.Info("headers read", "torrent", hash, "files", len(files), "took", time.Since(start).Round(time.Second))
}
