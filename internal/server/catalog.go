package server

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strings"

	"torrent-audio-stream/internal/catalog"
	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/playlistimport"
	"torrent-audio-stream/internal/search"
)

// keptTorrents is how much the .torrent files of releases no longer in the
// cache may take: the catalog adds them again without waiting for their
// metadata. Beyond it the ones used longest ago go; their records stay.
const keptTorrents = 64 << 20

// catalogMisses is how many tries in a row without metadata put a release
// of the catalog behind the others.
const catalogMisses = 2

// catalogRounds is how many times importReleases of the catalog's are
// tried for a song before the indexes are asked.
const catalogRounds = 2

// songKeys are the keys a release's tracks are known by, as titleIs takes
// them: the title without its notes, and each part of "NN - Artist -
// Title"; a version other than the one released marked: a live one, an
// acoustic one, by its title, its album or its folder.
func songKeys(tracks []domain.Track) []string {
	var keys []string
	add := func(k string, live bool) {
		if k == "" {
			return
		}
		if live {
			k = catalog.LiveMark + k
		}
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	for _, t := range tracks {
		live := !(songWant{}).versionIs(t.Title, t.Album, folder(t.Path))
		add(playlistimport.Key(playlistimport.Base(t.Title)), live)
		if strings.Contains(t.Title, " - ") {
			for part := range strings.SplitSeq(t.Title, " - ") {
				add(playlistimport.Key(playlistimport.Base(part)), live)
			}
		}
	}
	return keys
}

// inSongs tells the song is among a release's keys: a version marked
// only when the song names one; which one, the try tells.
func (w songWant) inSongs(keys []string) bool {
	named := !(songWant{}).versionIs(w.own...)
	for _, k := range keys {
		other := strings.HasPrefix(k, catalog.LiveMark)
		if (!other || named) && strings.TrimPrefix(k, catalog.LiveMark) == w.title {
			return true
		}
	}
	return false
}

// songsKnown tells a release's tracks are its songs: none of its album
// images waits for its sheet to be split.
func (s *Service) songsKnown(r domain.Release) bool {
	files, err := s.eng.Files(r.InfoHash)
	if err != nil {
		return false
	}
	return len(cueFiles(files, r.Tracks)) == 0 || slices.ContainsFunc(r.Tracks, domain.Track.IsPart)
}

// fromCatalog tries the releases of the catalog that hold the song, the
// surest first, and puts its track into the playlist; the ID of the track
// when it did, else why not ("" when there was none). The releases known not to hold it
// are marked tried, so that the search does not try them again; known
// gets every record of the artist's.
func (s *Service) fromCatalog(ctx context.Context, list string, w songWant, tried map[string]bool, known map[string]catalog.Record) (string, string) {
	if s.opts.Catalog == nil {
		return "", ""
	}
	var rs []search.Result
	for _, r := range s.opts.Catalog.Find(w.artists) {
		known[r.InfoHash] = r
		if !r.Known || tried[r.InfoHash] {
			continue
		}
		if !w.inSongs(r.Songs) {
			tried[r.InfoHash] = true
			continue
		}
		rs = append(rs, search.Result{InfoHash: r.InfoHash, Title: r.Title, Seeders: r.Seeders, Sources: r.Sources})
	}
	if len(rs) == 0 {
		return "", ""
	}
	slices.SortStableFunc(rs, func(a, b search.Result) int { return b.Seeders - a.Seeders })
	byMisses(rs, known)
	slog.Info("import: releases of the catalog", "song", w.title, "releases", len(rs))
	var why string
	for range catalogRounds {
		id, last := s.tryReleases(ctx, list, rs, w, tried)
		if id != "" {
			return id, ""
		}
		if last == "" || ctx.Err() != nil {
			break
		}
		why = last
	}
	return "", why
}

// byMisses puts the releases that did not bring their metadata the last
// times behind the others, keeping the order otherwise.
func byMisses(rs []search.Result, known map[string]catalog.Record) {
	slices.SortStableFunc(rs, func(a, b search.Result) int {
		ma, mb := known[a.InfoHash].Misses >= catalogMisses, known[b.InfoHash].Misses >= catalogMisses
		if ma != mb {
			if ma {
				return 1
			}
			return -1
		}
		return 0
	})
}

// catalogFound keeps what a search found for the artists: the album it
// was asked for, "" for the artist's.
func (s *Service) catalogFound(rs []search.Result, artists []string, album string) {
	if s.opts.Catalog == nil || len(rs) == 0 {
		return
	}
	by := make(map[string]search.Result, len(rs))
	hashes := make([]string, 0, len(rs))
	for _, r := range rs {
		if r.InfoHash != "" {
			by[r.InfoHash] = r
			hashes = append(hashes, r.InfoHash)
		}
	}
	now := s.opts.Now()
	s.opts.Catalog.Update(artists, hashes, func(rec *catalog.Record) {
		r := by[rec.InfoHash]
		rec.Title = cmp.Or(r.Title, rec.Title)
		rec.Seeders, rec.SeenAt = r.Seeders, now
		for _, src := range r.Sources {
			if !slices.Contains(rec.Sources, src) {
				rec.Sources = append(rec.Sources, src)
			}
		}
		if rec.Album == "" {
			rec.Album = album
		}
	})
}

// catalogTried keeps how the try of a release went: its songs once its
// metadata came, a miss when it did not in time. A try cut short is none.
func (s *Service) catalogTried(r search.Result, c candidate, artists []string, cut bool) {
	if s.opts.Catalog == nil || cut {
		return
	}
	ready := c.rel.State == domain.StateReady
	known := ready && s.songsKnown(c.rel)
	if ready && !known {
		return
	}
	now := s.opts.Now()
	s.opts.Catalog.Update(artists, []string{r.InfoHash}, func(rec *catalog.Record) {
		rec.Title = cmp.Or(rec.Title, r.Title, c.rel.Name)
		rec.TriedAt = now
		switch {
		case known:
			rec.Known, rec.Songs, rec.Misses = true, songKeys(c.rel.Tracks), 0
		case c.why == "none brought its metadata in time":
			rec.Misses++
		}
	})
}

// catalogRelease puts the songs the imports did not find and a release of
// the cache holds into their playlists, and keeps the release with its
// songs in the catalog, under the artists the library found for its
// albums, else those of its tracks: one added by hand is found by an
// import as one the search found.
func (s *Service) catalogRelease(hash string) {
	r, ok := s.Release(hash)
	if !ok || r.State != domain.StateReady || !s.songsKnown(r) {
		return
	}
	s.fillMissing(r)
	if s.opts.Catalog == nil {
		return
	}
	var artists []string
	add := func(name string) {
		for _, k := range artistKeys(name) {
			if !slices.Contains(artists, k) {
				artists = append(artists, k)
			}
		}
	}
	s.albums.mu.Lock()
	for _, a := range s.albums.found[hash] {
		if a != nil {
			add(a.Artist)
		}
	}
	s.albums.mu.Unlock()
	// Without a tag read, a track's artist is guessed from its path, as
	// often a year as a name: those only when the library found none.
	if len(artists) == 0 {
		for _, t := range r.Tracks {
			add(t.Artist)
		}
	}
	if len(artists) == 0 {
		return
	}
	songs := songKeys(r.Tracks)
	s.opts.Catalog.Update(artists, []string{hash}, func(rec *catalog.Record) {
		rec.Title = cmp.Or(rec.Title, r.Name)
		rec.Known, rec.Songs, rec.Misses = true, songs, 0
	})
}

// pruneTorrents keeps the .torrent files of releases gone from the cache
// within keptTorrents.
func (s *Service) pruneTorrents() {
	if s.opts.Catalog == nil || s.opts.Store == nil {
		return
	}
	s.mu.Lock()
	in := map[string]bool{}
	for _, r := range s.queue.Releases() {
		in[r.InfoHash] = true
	}
	s.mu.Unlock()
	n, err := s.opts.Store.PruneTorrents(keptTorrents, func(h string) bool { return in[h] })
	if err != nil {
		slog.Warn("prune torrents", "err", err)
	}
	if n > 0 {
		slog.Info("old torrents deleted", "files", n)
	}
}
