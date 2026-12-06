package server

import (
	"slices"

	"torrent-audio-stream/internal/domain"
)

// Downloads is what is being downloaded now: the files wanted and not on
// disk whole yet, those for the player first, then tracks being saved into
// playlists, then releases being saved whole; and the releases still
// waiting for their metadata.
func (s *Service) Downloads() domain.Downloads {
	out := domain.Downloads{Files: []domain.Download{}, Metadata: []domain.Pending{}}
	rels := s.Releases()
	byHash := map[string]domain.Release{}
	for _, r := range rels {
		byHash[r.InfoHash] = r
		if r.State == domain.StateMetadata {
			out.Metadata = append(out.Metadata, domain.Pending{InfoHash: r.InfoHash, Name: r.Name})
		}
	}
	seen := map[domain.TrackRef]bool{}
	add := func(r domain.Release, idx int, path string, size int64, why string) {
		ref := domain.TrackRef{InfoHash: r.InfoHash, FileIndex: idx}
		if seen[ref] {
			return
		}
		seen[ref] = true
		done := s.eng.FileCompleted(r.InfoHash, idx)
		if done >= size {
			return
		}
		out.Files = append(out.Files, domain.Download{InfoHash: r.InfoHash, Release: r.Name, FileIndex: idx, Path: path, Size: size, Completed: done, Why: why})
	}
	addTrack := func(ref domain.TrackRef, why string) {
		r, ok := byHash[ref.InfoHash]
		if !ok {
			return
		}
		if i := slices.IndexFunc(r.Tracks, func(t domain.Track) bool { return t.FileIndex == ref.FileIndex }); i >= 0 {
			add(r, ref.FileIndex, r.Tracks[i].Path, r.Tracks[i].Size, why)
		}
	}
	for _, ref := range s.sched.Wanted() {
		addTrack(ref, domain.DownloadPlay)
	}
	s.saved.mu.Lock()
	var saving []domain.TrackRef
	for _, t := range s.saved.tracks {
		if t.State == domain.TrackSaving {
			saving = append(saving, domain.TrackRef{InfoHash: t.InfoHash, FileIndex: t.FileIndex})
		}
	}
	s.saved.mu.Unlock()
	for _, ref := range saving {
		addTrack(ref, domain.DownloadTrack)
	}
	for _, r := range rels {
		if !r.Saving() || r.State != domain.StateReady {
			continue
		}
		files, err := s.eng.Files(r.InfoHash)
		if err != nil {
			continue
		}
		for _, f := range files {
			if !f.Pad {
				add(r, f.Index, f.Path, f.Length, domain.DownloadRelease)
			}
		}
	}
	return out
}
