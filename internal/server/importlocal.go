package server

import (
	"context"
	"log/slog"
	"slices"

	"torrent-audio-stream/internal/catalog"
	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/playlistimport"
)

// importLocal looks a song up here only: the saved tracks, the releases
// in the cache, the releases of the catalog known to hold it. It returns
// the ID of the track put into the playlist, "" when there was none.
func (s *Service) importLocal(ctx context.Context, list string, tr playlistimport.Track) string {
	w := wantOf(tr)
	if w.title == "" {
		return ""
	}
	if id := s.savedMatch(w); id != "" {
		if s.addSavedToList(list, id) != nil {
			return ""
		}
		return id
	}
	if hash, t, ok := s.cachedMatch(w); ok {
		st, err := s.AddTrack(list, hash, t.FileIndex, t.Number)
		if err != nil {
			return ""
		}
		return st.ID
	}
	id, _ := s.fromCatalog(ctx, list, w, map[string]bool{}, map[string]catalog.Record{})
	return id
}

// againLocal looks the songs a job did not find up once more, here only,
// and takes those found off its missing.
func (s *Service) againLocal(ctx context.Context, job *importJob) {
	s.imports.mu.Lock()
	missing := slices.Clone(job.Missing)
	s.imports.mu.Unlock()
	var found []playlistimport.Track
	for _, m := range missing {
		if ctx.Err() != nil {
			break
		}
		if s.importLocal(ctx, job.Playlist, m.Track) != "" {
			found = append(found, m.Track)
		}
	}
	if len(found) == 0 {
		return
	}
	s.imports.mu.Lock()
	s.takeFound(job, found)
	s.persistImports()
	s.imports.mu.Unlock()
	slog.Info("import: found again here", "job", job.ID, "songs", len(found))
}

// takeFound takes the songs found off a job's missing. Caller holds
// imports.mu.
func (s *Service) takeFound(job *importJob, found []playlistimport.Track) {
	for _, tr := range found {
		if i := slices.IndexFunc(job.Missing, func(m playlistimport.Missing) bool { return m.Track == tr }); i >= 0 {
			job.Missing = slices.Delete(job.Missing, i, i+1)
			job.Found++
		}
	}
}

// fillMissing puts the songs the imports that are over did not find, and
// the release holds, into their playlists: a release added by hand, by
// the import of another list, or come back at a start.
func (s *Service) fillMissing(r domain.Release) {
	type ask struct {
		job *importJob
		tr  playlistimport.Track
	}
	keys := songKeys(r.Tracks)
	var asks []ask
	s.imports.mu.Lock()
	for _, j := range s.imports.jobs {
		if !over(j) || j.Replace != "" {
			continue
		}
		for _, m := range j.Missing {
			if w := wantOf(m.Track); w.title != "" && w.inSongs(keys) {
				asks = append(asks, ask{j, m.Track})
			}
		}
	}
	s.imports.mu.Unlock()
	if len(asks) == 0 {
		return
	}
	// One release at a time: two of them holding a song put it in once.
	s.imports.fill.Lock()
	defer s.imports.fill.Unlock()
	found := map[*importJob][]playlistimport.Track{}
	for _, a := range asks {
		s.imports.mu.Lock()
		still := slices.ContainsFunc(a.job.Missing, func(m playlistimport.Missing) bool { return m.Track == a.tr })
		s.imports.mu.Unlock()
		if !still {
			continue
		}
		i := trackOf(r, wantOf(a.tr), "")
		if i < 0 {
			continue
		}
		t := r.Tracks[i]
		if _, err := s.AddTrack(a.job.Playlist, r.InfoHash, t.FileIndex, t.Number); err != nil {
			slog.Info("import: song of a release not put in", "torrent", r.InfoHash, "song", a.tr.String(), "err", err)
			continue
		}
		found[a.job] = append(found[a.job], a.tr)
		slog.Info("import: song found in a release", "torrent", r.InfoHash, "song", a.tr.String(), "playlist", a.job.Playlist)
	}
	if len(found) == 0 {
		return
	}
	s.imports.mu.Lock()
	for j, trs := range found {
		s.takeFound(j, trs)
	}
	s.persistImports()
	s.imports.mu.Unlock()
}
