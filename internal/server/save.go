package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/flactag"
	"torrent-audio-stream/internal/library"
)

// ErrSaveOff: there is no folder for saved releases.
var ErrSaveOff = fmt.Errorf("%w: no folder for saved releases (-saved-dir)", domain.ErrDisabled)

// Save marks a release to be kept: it is downloaded whole and copied to
// Options.SavedDir. Saving a release already saved does nothing, unless its
// copy is gone; then it is copied again.
func (s *Service) Save(hash string) error {
	if s.opts.SavedDir == "" {
		return ErrSaveOff
	}
	s.mu.Lock()
	r := s.queue.Get(hash)
	if r == nil {
		s.mu.Unlock()
		return domain.ErrNotFound
	}
	if r.State == domain.StateFailed {
		s.mu.Unlock()
		return fmt.Errorf("%w: the release failed: %s", domain.ErrNotReady, r.Error)
	}
	if r.SavedTo != "" {
		if _, err := os.Stat(r.SavedTo); err == nil {
			s.mu.Unlock()
			return nil
		}
		r.SavedTo = ""
	}
	r.Save, r.SaveError = true, ""
	ready := r.State == domain.StateReady
	name := r.Name
	s.mu.Unlock()

	slog.Info("release to be saved", "torrent", hash, "name", name)
	if ready {
		s.downloadToSave(hash)
	}
	s.persist()
	return nil
}

// Unsave takes the mark off. A release not yet copied stops being downloaded
// beyond what the queue asks for; a copy already made stays where it is, it
// is the user's.
func (s *Service) Unsave(hash string) error {
	s.mu.Lock()
	r := s.queue.Get(hash)
	if r == nil {
		s.mu.Unlock()
		return domain.ErrNotFound
	}
	saving := r.Saving()
	r.Save, r.SavedTo, r.SaveError = false, "", ""
	queued, ready := r.Queued, r.State == domain.StateReady
	s.mu.Unlock()

	if saving && ready {
		s.sched.Keep(hash, false)
		if err := s.eng.StopDownload(hash); err != nil {
			slog.Warn("stop download", "torrent", hash, "err", err)
		}
		if queued {
			s.reschedule()
		}
	}
	s.persist()
	slog.Info("release no longer to be saved", "torrent", hash)
	return nil
}

// downloadToSave asks for every file of a ready release and copies it at
// once if it is all on disk already.
func (s *Service) downloadToSave(hash string) {
	if err := s.eng.DownloadAll(hash); err != nil {
		slog.Warn("download all", "torrent", hash, "err", err)
	}
	s.sched.Keep(hash, true)
	s.reschedule()
	s.copySaved()
}

// copySaved starts copying the releases to be saved that are complete.
func (s *Service) copySaved() {
	if s.opts.SavedDir == "" {
		return
	}
	s.mu.Lock()
	rels := s.queue.Releases()
	s.mu.Unlock()
	for _, r := range rels {
		// After a failure the release waits for the user to ask again.
		if !r.Saving() || r.State != domain.StateReady || r.SaveError != "" {
			continue
		}
		st, err := s.eng.Status(r.InfoHash)
		if err != nil || st.Length == 0 || st.Completed < st.Length {
			continue
		}
		s.mu.Lock()
		busy := s.copying[r.InfoHash]
		s.copying[r.InfoHash] = true
		s.mu.Unlock()
		if !busy {
			s.wg.Add(1)
			go s.copyOut(r.InfoHash, r.Name)
		}
	}
}

func (s *Service) copyOut(hash, name string) {
	defer s.wg.Done()
	start := time.Now()
	dest, size, err := s.copyRelease(hash, name)

	s.mu.Lock()
	delete(s.copying, hash)
	r := s.queue.Get(hash)
	wanted := r != nil && r.Save
	switch {
	case err != nil:
		if r != nil && s.ctx.Err() == nil {
			r.SaveError = err.Error()
		}
	case wanted:
		r.SavedTo = dest
	}
	s.mu.Unlock()

	switch {
	case err != nil:
		if s.ctx.Err() == nil {
			slog.Warn("save release", "torrent", hash, "name", name, "err", err)
		}
		return
	case !wanted:
		// Unsaved or deleted while it was being copied.
		if err := os.RemoveAll(dest); err != nil {
			slog.Warn("remove unwanted copy", "torrent", hash, "path", dest, "err", err)
		}
		return
	}
	s.sched.Keep(hash, false)
	s.persist()
	slog.Info("release saved", "torrent", hash, "name", name, "to", dest, "bytes", size,
		"took", time.Since(start).Round(time.Millisecond))
}

// copyRelease copies a complete release into SavedDir under its own name,
// with the torrent's layout and its files byte for byte: a discography in
// its artist's genre folder, an album in the genre's artist folder (see
// releaseFolder). What the library knows goes into a saved release later,
// by a tool of its own, if asked; songs saved one by one get it at once
// (see saveTrack). The copy is made in a hidden temporary folder and moved
// into place whole, so an interrupted copy leaves nothing that looks like
// an album. A name already taken gets the info hash appended.
func (s *Service) copyRelease(hash, name string) (string, int64, error) {
	files, err := s.eng.Files(hash)
	if err != nil {
		return "", 0, err
	}
	root := safeName(name)
	if err := os.MkdirAll(s.opts.SavedDir, 0o755); err != nil {
		return "", 0, err
	}
	tmp, err := os.MkdirTemp(s.opts.SavedDir, ".tas-*")
	if err != nil {
		return "", 0, err
	}
	defer os.RemoveAll(tmp)

	// A single-file torrent is the file itself; otherwise its name is the
	// folder the files are in.
	single := len(files) == 1 && files[0].Path == name
	var total int64
	for _, f := range files {
		if f.Pad {
			continue
		}
		rel := root
		if !single {
			rel = filepath.Join(root, safePath(f.Path))
		}
		if !filepath.IsLocal(rel) {
			return "", 0, fmt.Errorf("file %q: path leaves the folder", f.Path)
		}
		if err := s.copyFile(hash, f, filepath.Join(tmp, rel), nil); err != nil {
			return "", 0, fmt.Errorf("%s: %w", f.Path, err)
		}
		total += f.Length
	}

	parent := filepath.Join(s.opts.SavedDir, filepath.FromSlash(s.releaseFolder(s.ctx, hash)))
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", 0, err
	}
	dest := filepath.Join(parent, root)
	if exists(dest) {
		dest = filepath.Join(parent, root+" ("+hash[:8]+")")
		if exists(dest) {
			return "", 0, fmt.Errorf("%s already exists", dest)
		}
	}
	if err := os.Rename(filepath.Join(tmp, root), dest); err != nil {
		return "", 0, err
	}
	return dest, total, nil
}

// copyFile copies one file through the engine, so that only verified bytes
// get into the copy; with an edit, a FLAC file gets its tags and cover.
func (s *Service) copyFile(hash string, f domain.FileInfo, to string, e *flactag.Edit) error {
	rc, size, err := s.eng.Open(s.ctx, hash, f.Index)
	if err != nil {
		return err
	}
	defer rc.Close()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	// Big reads: each one through the torrent reader has a fixed cost.
	in := &counter{r: bufio.NewReaderSize(rc, copyBuffer)}
	if e != nil {
		_, err = flactag.Copy(out, in, *e)
		if errors.Is(err, flactag.ErrNotFLAC) {
			slog.Warn("save: not FLAC, copied as it is", "torrent", hash, "file", f.Path)
			err = nil
		}
	} else {
		_, err = io.CopyBuffer(out, in, make([]byte, copyBuffer))
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && in.n != size {
		err = fmt.Errorf("copied %d bytes of %d", in.n, size)
	}
	return err
}

// counter counts the bytes read through it.
type counter struct {
	r io.Reader
	n int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

const copyBuffer = 4 << 20

func exists(p string) bool {
	_, err := os.Lstat(p)
	return !errors.Is(err, os.ErrNotExist)
}

// safePath makes a /-separated torrent path usable as a relative path on
// any system: see safeName.
func safePath(p string) string {
	parts := strings.Split(path.Clean("/" + p)[1:], "/")
	for i, el := range parts {
		parts[i] = safeName(el)
	}
	return filepath.Join(parts...)
}

// safeName makes one path element a valid file name on Windows: characters it
// forbids become "_", trailing dots and spaces go, reserved device names get
// a "_" in front. Torrents are made on systems that allow all of these.
func safeName(el string) string {
	el = strings.Map(func(r rune) rune {
		if r < 0x20 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, el)
	el = strings.TrimRight(el, ". ")
	if el == "" {
		return "_"
	}
	base := strings.ToUpper(el)
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch strings.TrimRight(base, " ") {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return "_" + el
	}
	return el
}

// releaseFolder is where in SavedDir a saved release goes, /-separated:
// "Genre" for a discography, many albums by one artist; "Genre/Artist" for
// an album. The genre is the artist's main one (see genreOf).
func (s *Service) releaseFolder(ctx context.Context, hash string) string {
	r, ok := s.Release(hash)
	if !ok {
		return ""
	}
	artist := library.ArtistOf(r.Name)
	if len(r.Albums) > 0 && r.Albums[0].Artist != "" {
		artist = r.Albums[0].Artist
	}
	if artist == "" {
		for i := range r.Tracks {
			if artist = trackArtist(r, i); artist != "" {
				break
			}
		}
	}
	if artist == "" {
		artist = unknownArtist
	}
	genre := safeName(s.genreOf(ctx, artist))
	if isDiscography(r) {
		return genre
	}
	return genre + "/" + safeName(artist)
}

// isDiscography tells a release of many albums: the library found more
// than one, or the tracks are in more than one folder of the torrent's
// top level that is not a disc of one album.
func isDiscography(r domain.Release) bool {
	if len(r.Albums) > 1 {
		return true
	}
	if len(r.Albums) == 1 {
		return false
	}
	tops := map[string]bool{}
	for _, t := range r.Tracks {
		// Paths are from inside the torrent's folder: album/track.
		if parts := strings.Split(t.Path, "/"); len(parts) > 1 {
			tops[parts[0]] = true
		}
	}
	n := 0
	for d := range tops {
		if !discRe.MatchString(d) {
			n++
		}
	}
	return n > 1
}

// discRe matches a folder that is a disc of an album: "CD1", "Disc 2".
var discRe = regexp.MustCompile(`(?i)^(cd|disc|disk|диск)\s*\d+`)
