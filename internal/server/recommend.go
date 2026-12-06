package server

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/library"
	"torrent-audio-stream/internal/playlistimport"
)

// maxSeeds is how many of the user's artists recommendations start from:
// in turn, one of the releases, the last listened to first, and one of
// the songs in the playlists, of the most songs first.
const maxSeeds = 16

// recommendFor is how long recommendations are kept for the same artists.
const recommendFor = 30 * time.Minute

type recommendations struct {
	mu   sync.Mutex
	key  string
	at   time.Time
	list []library.Similar
}

// SimilarArtists finds the artists like one.
func (s *Service) SimilarArtists(ctx context.Context, mbid string) ([]library.Similar, error) {
	if s.opts.Library == nil {
		return nil, domain.ErrDisabled
	}
	ss, err := s.opts.Library.SimilarArtists(ctx, mbid)
	if errors.Is(err, library.ErrNotFound) {
		return nil, domain.ErrNotFound
	}
	return ss, err
}

// Recommendations finds artists like those of the releases here and of
// the songs in the playlists, saved or not found by an import, leaving out
// those here already.
func (s *Service) Recommendations(ctx context.Context) ([]library.Similar, error) {
	lib := s.opts.Library
	if lib == nil {
		return nil, domain.ErrDisabled
	}
	rels := s.Releases()
	slices.SortStableFunc(rels, func(x, y domain.Release) int {
		return cmp.Compare(lastUsed(y).UnixNano(), lastUsed(x).UnixNano())
	})
	var ofReleases []string
	for _, r := range rels {
		ofReleases = append(ofReleases, artistsOf(r)...)
	}
	names := inTurn(inTurn(ofReleases, nil), mostSongs(s.songArtists()))
	var mbids []string
	for _, n := range names {
		if len(mbids) == maxSeeds {
			break
		}
		as, err := lib.FindArtists(ctx, n)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		if len(as) > 0 && !slices.Contains(mbids, as[0].MBID) {
			mbids = append(mbids, as[0].MBID)
		}
	}
	if len(mbids) == 0 {
		return []library.Similar{}, nil
	}

	key := strings.Join(mbids, ",")
	rc := &s.recommend
	rc.mu.Lock()
	if rc.key == key && time.Since(rc.at) < recommendFor {
		list := rc.list
		rc.mu.Unlock()
		return list, nil
	}
	rc.mu.Unlock()
	list, err := lib.Recommend(ctx, mbids, names)
	if err != nil {
		return nil, err
	}
	rc.mu.Lock()
	rc.key, rc.at, rc.list = key, time.Now(), list
	rc.mu.Unlock()
	return list, nil
}

// songArtists names the artist of each song the user has in the
// playlists: saved, and not found by an import.
func (s *Service) songArtists() []string {
	var out []string
	s.saved.mu.Lock()
	for _, t := range s.saved.tracks {
		out = append(out, t.Artist)
	}
	s.saved.mu.Unlock()
	s.imports.mu.Lock()
	for _, j := range s.imports.jobs {
		for _, m := range j.Missing {
			out = append(out, m.Track.Artist)
		}
	}
	s.imports.mu.Unlock()
	return out
}

// mostSongs names the main artists of the songs once each, of the most
// songs first.
func mostSongs(artists []string) []string {
	n := map[string]int{}
	var out []string
	for _, a := range artists {
		// A tag may end in a NUL.
		a = playlistimport.Artists(strings.Trim(a, "\x00"))[0]
		if a == "" || strings.EqualFold(a, "Various Artists") {
			continue
		}
		k := strings.ToLower(a)
		if n[k] == 0 {
			out = append(out, a)
		}
		n[k]++
	}
	slices.SortStableFunc(out, func(x, y string) int {
		return cmp.Compare(n[strings.ToLower(y)], n[strings.ToLower(x)])
	})
	return out
}

// inTurn takes a name of each list in turn, each name once, whatever its
// case.
func inTurn(a, b []string) []string {
	var out []string
	add := func(n string) {
		if !slices.ContainsFunc(out, func(m string) bool { return strings.EqualFold(m, n) }) {
			out = append(out, n)
		}
	}
	for i := 0; i < max(len(a), len(b)); i++ {
		if i < len(a) {
			add(a[i])
		}
		if i < len(b) {
			add(b[i])
		}
	}
	return out
}

func lastUsed(r domain.Release) time.Time {
	if r.PlayedAt.After(r.AddedAt) {
		return r.PlayedAt
	}
	return r.AddedAt
}

// artistsOf names the artists of a release: of its albums the library
// found, or as its name says.
func artistsOf(r domain.Release) []string {
	var out []string
	for _, a := range r.Albums {
		if a.Artist != "" && !strings.EqualFold(a.Artist, "Various Artists") && !slices.Contains(out, a.Artist) {
			out = append(out, a.Artist)
		}
	}
	if len(out) == 0 {
		if a := library.ArtistOf(r.Name); a != "" {
			out = append(out, a)
		}
	}
	return out
}
