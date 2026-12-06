package server

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/library"
	"torrent-audio-stream/internal/playlistimport"
)

// albums holds what the online library said of the albums of each release,
// by release and album directory. It is not stored: the library client keeps
// its answers on disk, so after a restart they come back without the network.
type albums struct {
	mu     sync.Mutex
	found  map[string]map[string]*domain.Album // nil value: looked up, not there
	failed map[string]time.Time                // releases whose lookup failed, and when
	todo   chan string
	queued map[string]bool
}

// retryAlbums is how long a release whose lookup failed (the network, a
// service down) waits before it is tried again.
const retryAlbums = 10 * time.Minute

// lookupAlbums asks for a release's albums to be looked up in the background.
func (s *Service) lookupAlbums(hash string) {
	if s.opts.Library == nil {
		return
	}
	s.albums.mu.Lock()
	defer s.albums.mu.Unlock()
	if s.albums.queued[hash] {
		return
	}
	select {
	case s.albums.todo <- hash:
		s.albums.queued[hash] = true
	default: // full; the housekeeping tick asks again
	}
}

// albumLoop looks releases up one at a time: MusicBrainz takes a request a
// second from everyone, so there is nothing to win by asking in parallel.
func (s *Service) albumLoop() {
	defer s.wg.Done()
	for {
		select {
		case <-s.ctx.Done():
			return
		case hash := <-s.albums.todo:
			s.albums.mu.Lock()
			delete(s.albums.queued, hash)
			s.albums.mu.Unlock()
			s.findAlbums(hash)
		}
	}
}

func (s *Service) findAlbums(hash string) {
	s.mu.Lock()
	r := s.queue.Get(hash)
	if r == nil || r.State != domain.StateReady {
		s.mu.Unlock()
		return
	}
	queries := library.Queries(r.Name, r.Tracks)
	s.mu.Unlock()

	found, failed := 0, false
	for _, q := range queries {
		s.albums.mu.Lock()
		_, done := s.albums.found[hash][q.Dir]
		s.albums.mu.Unlock()
		if done {
			continue
		}
		ctx, cancel := context.WithTimeout(s.ctx, 2*time.Minute)
		a, err := s.opts.Library.FindAlbum(ctx, q)
		cancel()
		var p *domain.Album
		switch {
		case err == nil:
			p = &a
			found++
		case errors.Is(err, library.ErrNotFound):
			slog.Debug("album not in the library", "torrent", hash, "dir", q.Dir, "artist", q.Artist, "title", q.Title, "year", q.Year)
		default:
			if s.ctx.Err() == nil {
				slog.Warn("album lookup", "torrent", hash, "dir", q.Dir, "err", err)
			}
			failed = true
			continue
		}
		s.albums.mu.Lock()
		if s.albums.found[hash] == nil {
			s.albums.found[hash] = map[string]*domain.Album{}
		}
		s.albums.found[hash][q.Dir] = p
		s.albums.mu.Unlock()
	}
	s.albums.mu.Lock()
	if failed {
		s.albums.failed[hash] = time.Now()
	} else {
		delete(s.albums.failed, hash)
	}
	s.albums.mu.Unlock()
	if found > 0 {
		s.mu.Lock()
		if r := s.queue.Get(hash); r != nil {
			r.Rev++
		}
		s.mu.Unlock()
		slog.Info("albums found", "torrent", hash, "found", found, "albums", len(queries))
	}
	s.catalogRelease(hash)
}

// retryFailedAlbums asks again for releases whose lookup failed a while ago.
func (s *Service) retryFailedAlbums() {
	s.albums.mu.Lock()
	var again []string
	for hash, at := range s.albums.failed {
		if time.Since(at) > retryAlbums {
			again = append(again, hash)
		}
	}
	s.albums.mu.Unlock()
	for _, hash := range again {
		s.lookupAlbums(hash)
	}
}

func (s *Service) forgetAlbums(hash string) {
	s.albums.mu.Lock()
	defer s.albums.mu.Unlock()
	delete(s.albums.found, hash)
	delete(s.albums.failed, hash)
}

// withAlbums returns the release with the albums found for it, and with
// what they know filled into its tracks where the files say nothing: the
// artist, and the length of a whole-file track when the album's edition has
// as many tracks as ours. The tracks are copied, not changed in place.
func (s *Service) withAlbums(r domain.Release) domain.Release {
	if s.opts.Library == nil || r.State != domain.StateReady {
		return r
	}
	s.albums.mu.Lock()
	found := s.albums.found[r.InfoHash]
	s.albums.mu.Unlock()
	if len(found) == 0 {
		return r
	}
	var tracks []domain.Track
	for _, q := range library.Queries(r.Name, r.Tracks) {
		a := found[q.Dir]
		if a == nil {
			continue
		}
		al := *a
		al.Tracks = q.Tracks
		r.Albums = append(r.Albums, al)
		for k, i := range q.Tracks {
			t := r.Tracks[i]
			if t.Artist == "" {
				t.Artist = al.Artist
			}
			if x, ok := listed(r.Tracks, q.Tracks, al.Listing, k); ok && t.Duration == 0 && !t.IsPart() {
				t.Duration = x.Length
			}
			if t != r.Tracks[i] {
				if tracks == nil {
					tracks = slices.Clone(r.Tracks)
				}
				tracks[i] = t
			}
		}
	}
	if tracks != nil {
		r.Tracks = tracks
	}
	return r
}

// Cover returns the front cover of an album found in the library.
func (s *Service) Cover(ctx context.Context, mbid string) ([]byte, error) {
	if s.opts.Library == nil {
		return nil, domain.ErrNotFound
	}
	b, err := s.opts.Library.Cover(ctx, mbid)
	if errors.Is(err, library.ErrNotFound) {
		return nil, domain.ErrNotFound
	}
	return b, err
}

// listed is the entry of an album's listing for its k-th track, tracks[k]
// of the release: the entry of the same title, when the file is titled as
// one of them; else the one in its place, when the numbers agree and no
// other file of the album is titled as that one. A rip in another order
// than the edition's keeps its own titles. False without a listing of as
// many tracks.
func listed(all []domain.Track, tracks []int, l []domain.AlbumTrack, k int) (domain.AlbumTrack, bool) {
	if len(l) != len(tracks) || k < 0 || k >= len(l) {
		return domain.AlbumTrack{}, false
	}
	t := all[tracks[k]]
	if key := playlistimport.Key(t.Title); key != "" {
		if playlistimport.Key(l[k].Title) == key {
			return l[k], true
		}
		for _, x := range l {
			if playlistimport.Key(x.Title) == key {
				return x, true
			}
		}
	}
	if t.Number != 0 && t.Number != l[k].Number {
		return domain.AlbumTrack{}, false
	}
	key := playlistimport.Key(l[k].Title)
	for j, i := range tracks {
		if j != k && playlistimport.Key(all[i].Title) == key {
			return domain.AlbumTrack{}, false
		}
	}
	return l[k], true
}
