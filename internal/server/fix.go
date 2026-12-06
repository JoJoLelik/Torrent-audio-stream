package server

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/flactag"
	"torrent-audio-stream/internal/library"
	"torrent-audio-stream/internal/meta"
)

// fixer is the one fixing of saved songs at a time. Its lock is taken
// last, after every other.
type fixer struct {
	mu   sync.Mutex
	list string // the playlist it is of
	job  domain.FixJob
}

// fixOf is the fixing of a playlist, if it is the last one started.
func (s *Service) fixOf(name string) *domain.FixJob {
	s.fix.mu.Lock()
	defer s.fix.mu.Unlock()
	if s.fix.list != name {
		return nil
	}
	j := s.fix.job
	return &j
}

// FixPlaylist goes over a playlist's saved FLAC songs in the background and
// brings their files to what saving does now: the words found for a song
// go into its tags and beside it as .lrc, the rip's notes with links come
// out. Only what changes is written; the audio stays as it is.
func (s *Service) FixPlaylist(name string) error {
	if s.opts.SavedDir == "" {
		return ErrSaveOff
	}
	s.saved.mu.Lock()
	var ids []string
	switch {
	case name == DownloadsName:
		ids = trackIDs(s.saved.tracks)
	case s.list(name) >= 0:
		ids = s.saved.lists[s.list(name)].Tracks
	default:
		s.saved.mu.Unlock()
		return domain.ErrNotFound
	}
	var todo []domain.SavedTrack
	for _, id := range ids {
		if t, ok := s.savedTrack(id); ok && t.State == domain.TrackSaved && isFLAC(t.Path) {
			todo = append(todo, t)
		}
	}
	s.saved.mu.Unlock()

	s.fix.mu.Lock()
	if s.fix.job.Running {
		s.fix.mu.Unlock()
		return fmt.Errorf("%w: the songs of %q are being fixed", domain.ErrExists, s.fix.list)
	}
	s.fix.list, s.fix.job = name, domain.FixJob{Running: true, Total: len(todo)}
	s.fix.mu.Unlock()

	slog.Info("fixing saved songs", "playlist", name, "songs", len(todo))
	s.wg.Add(1)
	go s.fixSongs(name, todo)
	return nil
}

func (s *Service) fixSongs(name string, todo []domain.SavedTrack) {
	defer s.wg.Done()
	start := time.Now()
	for _, st := range todo {
		if s.ctx.Err() != nil {
			break
		}
		changed, err := s.fixSong(s.ctx, st)
		if err != nil && s.ctx.Err() == nil {
			slog.Warn("fix saved song", "path", st.Path, "err", err)
		}
		s.fix.mu.Lock()
		s.fix.job.Done++
		switch {
		case err != nil:
			s.fix.job.Failed++
		case changed:
			s.fix.job.Fixed++
		}
		s.fix.mu.Unlock()
	}
	s.fix.mu.Lock()
	s.fix.job.Running = false
	j := s.fix.job
	s.fix.mu.Unlock()
	slog.Info("saved songs fixed", "playlist", name, "of", j.Total, "fixed", j.Fixed, "failed", j.Failed,
		"took", time.Since(start).Round(time.Millisecond))
}

// fixSong fixes one saved song's file, and tells whether it changed it.
func (s *Service) fixSong(ctx context.Context, st domain.SavedTrack) (bool, error) {
	p := filepath.Join(s.opts.SavedDir, filepath.FromSlash(st.Path))
	f, err := os.Open(p)
	if err != nil {
		return false, err
	}
	fields, head, err := flactag.Head(f)
	f.Close()
	if err != nil {
		return false, err
	}
	link, words := false, false
	for _, x := range fields {
		k, v, _ := strings.Cut(x, "=")
		k = strings.ToUpper(k)
		link = link || hasLink(k, v)
		words = words || k == "LYRICS" || k == "UNSYNCEDLYRICS"
	}
	lrcPath := strings.TrimSuffix(p, filepath.Ext(p)) + ".lrc"
	var l library.Lyrics
	if lib := s.opts.Library; lib != nil && (!words || !exists(lrcPath)) {
		info, _ := meta.ReadFLAC(head)
		q := library.LyricsQuery{Artist: cmp.Or(st.Artist, info.Artist), Title: cmp.Or(st.Title, info.Title),
			Album: cmp.Or(st.Album, info.Album), Duration: info.Duration}
		l, _ = lib.Lyrics(ctx, q)
	}
	changed := false
	if len(l.Synced) > 0 && !exists(lrcPath) {
		if err := os.WriteFile(lrcPath, []byte(lrc(l.Synced)), 0o644); err != nil {
			return false, err
		}
		changed = true
	}
	e := flactag.Edit{Drop: hasLink}
	if text := lyricsText(l); !words && text != "" {
		e.Tags = [][2]string{{"LYRICS", text}}
	}
	if len(e.Tags) == 0 && !link {
		return changed, nil
	}
	if err := s.rewrite(st, p, e); err != nil {
		return changed, err
	}
	return true, nil
}

// rewrite puts a copy of the file with the edit made in its place, unless
// the song was deleted meanwhile.
func (s *Service) rewrite(st domain.SavedTrack, p string, e flactag.Edit) error {
	in, err := os.Open(p)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tas-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op once moved into place
	_, err = flactag.Copy(tmp, in, e)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	in.Close()
	if err != nil {
		return err
	}
	s.saved.mu.Lock()
	defer s.saved.mu.Unlock()
	if cur, ok := s.savedTrack(st.ID); !ok || cur.Path != st.Path {
		return nil
	}
	return os.Rename(tmp.Name(), p)
}
