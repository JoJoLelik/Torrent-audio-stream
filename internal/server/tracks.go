package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/flactag"
	"torrent-audio-stream/internal/library"
	"torrent-audio-stream/internal/store"
)

// DownloadsName is the playlist of every saved track. Taking a track out of
// it deletes the copy.
const DownloadsName = "Скачанные треки"

// DownloadsFile is the downloads playlist's file. Names the program makes are
// English, with _ for spaces; a user's playlist is named as the user wrote.
const DownloadsFile = "Downloaded_tracks.m3u8"

// oldDownloadsFile is its name before 0.27.0, removed when seen.
const oldDownloadsFile = "Скачанные треки.m3u8"

// unknownGenre is the genre folder of an artist the library knows no genre of.
const unknownGenre = "Unknown"

// saved is the saved tracks and the playlists. Its lock is taken after
// s.mu, never before.
type saved struct {
	mu      sync.Mutex
	tracks  []domain.SavedTrack
	lists   []store.SavedPlaylist
	copying map[string]bool   // track IDs being copied
	genres  map[string]string // artist name, folded: genre folder
}

func (s *Service) restoreSaved() {
	if s.opts.Store == nil {
		return
	}
	v, err := s.opts.Store.LoadSaved()
	if err != nil {
		slog.Warn("saved tracks", "err", err)
		return
	}
	s.saved.mu.Lock()
	s.saved.tracks, s.saved.lists = v.Tracks, v.Playlists
	if s.opts.SavedDir != "" && exists(filepath.Join(s.opts.SavedDir, oldDownloadsFile)) {
		s.removeFile(filepath.Join(s.opts.SavedDir, oldDownloadsFile))
		s.writePlaylists()
	}
	s.saved.mu.Unlock()
}

// persistSaved stores the saved tracks and playlists and writes the .m3u8
// files. Caller holds s.saved.mu.
func (s *Service) persistSaved() {
	if s.opts.Store != nil {
		if err := s.opts.Store.SaveSaved(store.Saved{Tracks: s.saved.tracks, Playlists: s.saved.lists}); err != nil {
			slog.Warn("save saved tracks", "err", err)
		}
	}
	s.writePlaylists()
}

// Playlists returns the user's playlists, the last listened to first (one
// never played by when it was made), then the downloads playlist, always.
func (s *Service) Playlists() []domain.Playlist {
	s.saved.mu.Lock()
	defer s.saved.mu.Unlock()
	lists := slices.Clone(s.saved.lists)
	slices.SortStableFunc(lists, func(a, b store.SavedPlaylist) int { return recent(b).Compare(recent(a)) })
	var out []domain.Playlist
	for _, l := range lists {
		p := domain.Playlist{Name: l.Name, Tracks: []domain.SavedTrack{}, File: s.playlistFile(l.Name), PlayedAt: l.Played, Fix: s.fixOf(l.Name)}
		for _, id := range l.Tracks {
			if t, ok := s.savedTrack(id); ok {
				p.Tracks = append(p.Tracks, t)
			}
		}
		out = append(out, p)
	}
	d := domain.Playlist{Name: DownloadsName, Downloads: true, Tracks: slices.Clone(s.saved.tracks), File: s.playlistFile(DownloadsName), Fix: s.fixOf(DownloadsName)}
	if d.Tracks == nil {
		d.Tracks = []domain.SavedTrack{}
	}
	return append(out, d)
}

// recent is when a playlist was last cared about: played, else made.
func recent(l store.SavedPlaylist) time.Time {
	if l.Played.After(l.Created) {
		return l.Played
	}
	return l.Created
}

// PlaylistPlayed notes that a playlist was opened in the player now.
func (s *Service) PlaylistPlayed(name string) {
	s.saved.mu.Lock()
	defer s.saved.mu.Unlock()
	if i := s.list(name); i >= 0 {
		s.saved.lists[i].Played = time.Now()
		s.persistSaved()
	}
}

// PlaylistFile is the path of a playlist's .m3u8, ErrNotFound if there is
// no such playlist or nothing in it is saved yet.
func (s *Service) PlaylistFile(name string) (string, error) {
	s.saved.mu.Lock()
	defer s.saved.mu.Unlock()
	if name != DownloadsName && s.list(name) < 0 {
		return "", domain.ErrNotFound
	}
	f := s.playlistFile(name)
	if f == "" || !exists(f) {
		return "", fmt.Errorf("%w: nothing saved in %q yet", domain.ErrNotReady, name)
	}
	return f, nil
}

func (s *Service) playlistFile(name string) string {
	if s.opts.SavedDir == "" {
		return ""
	}
	if name == DownloadsName {
		return filepath.Join(s.opts.SavedDir, DownloadsFile)
	}
	return filepath.Join(s.opts.SavedDir, safeName(name)+".m3u8")
}

// CreatePlaylist makes an empty playlist.
func (s *Service) CreatePlaylist(name string) error {
	name, err := s.playlistName(name)
	if err != nil {
		return err
	}
	s.saved.mu.Lock()
	defer s.saved.mu.Unlock()
	if s.list(name) >= 0 {
		return fmt.Errorf("%w: playlist %q", domain.ErrExists, name)
	}
	s.saved.lists = append(s.saved.lists, store.SavedPlaylist{Name: name, Tracks: []string{}, Created: time.Now()})
	s.persistSaved()
	slog.Info("playlist made", "name", name)
	return nil
}

// RenamePlaylist renames a playlist and its .m3u8.
func (s *Service) RenamePlaylist(old, name string) error {
	name, err := s.playlistName(name)
	if err != nil {
		return err
	}
	s.saved.mu.Lock()
	defer s.saved.mu.Unlock()
	i := s.list(old)
	if i < 0 {
		return domain.ErrNotFound
	}
	if name == old {
		return nil
	}
	if s.list(name) >= 0 {
		return fmt.Errorf("%w: playlist %q", domain.ErrExists, name)
	}
	s.removeFile(s.playlistFile(old))
	s.saved.lists[i].Name = name
	s.persistSaved()
	slog.Info("playlist renamed", "from", old, "to", name)
	return nil
}

// DeletePlaylist deletes a playlist and its .m3u8; its tracks stay saved.
func (s *Service) DeletePlaylist(name string) error {
	if name == DownloadsName {
		return fmt.Errorf("%w: the downloads playlist stays", domain.ErrBadName)
	}
	s.saved.mu.Lock()
	defer s.saved.mu.Unlock()
	i := s.list(name)
	if i < 0 {
		return domain.ErrNotFound
	}
	s.saved.lists = slices.Delete(s.saved.lists, i, i+1)
	s.removeFile(s.playlistFile(name))
	s.persistSaved()
	slog.Info("playlist deleted", "name", name)
	return nil
}

// OrderPlaylist puts a playlist's tracks in the order of ids, which must be
// the same tracks.
func (s *Service) OrderPlaylist(name string, ids []string) error {
	s.saved.mu.Lock()
	defer s.saved.mu.Unlock()
	if name == DownloadsName {
		if !sameIDs(ids, trackIDs(s.saved.tracks)) {
			return fmt.Errorf("%w: not the playlist's tracks", domain.ErrBadName)
		}
		byID := map[string]domain.SavedTrack{}
		for _, t := range s.saved.tracks {
			byID[t.ID] = t
		}
		for i, id := range ids {
			s.saved.tracks[i] = byID[id]
		}
	} else {
		i := s.list(name)
		if i < 0 {
			return domain.ErrNotFound
		}
		if !sameIDs(ids, s.saved.lists[i].Tracks) {
			return fmt.Errorf("%w: not the playlist's tracks", domain.ErrBadName)
		}
		s.saved.lists[i].Tracks = slices.Clone(ids)
	}
	s.persistSaved()
	return nil
}

// AddTrack saves a track of a release, if it is not saved yet, and puts it
// into a playlist; into the downloads playlist alone when list is it or
// empty. A track that failed to save is tried again.
func (s *Service) AddTrack(list, hash string, file, number int) (domain.SavedTrack, error) {
	if s.opts.SavedDir == "" {
		return domain.SavedTrack{}, ErrSaveOff
	}
	r, ok := s.Release(hash)
	if !ok {
		return domain.SavedTrack{}, domain.ErrNotFound
	}
	i := slices.IndexFunc(r.Tracks, func(t domain.Track) bool {
		return t.FileIndex == file && (!t.IsPart() || t.Number == number)
	})
	if i < 0 {
		return domain.SavedTrack{}, fmt.Errorf("%w: no such track in the release", domain.ErrNotFound)
	}
	t := r.Tracks[i]
	if !t.IsPart() {
		number = 0
	}
	id := domain.TrackID(hash, file, number)

	s.saved.mu.Lock()
	li := -1
	if list != "" && list != DownloadsName {
		if li = s.list(list); li < 0 {
			s.saved.mu.Unlock()
			return domain.SavedTrack{}, domain.ErrNotFound
		}
	}
	st, have := s.savedTrack(id)
	switch {
	case !have:
		st = domain.SavedTrack{ID: id, InfoHash: hash, FileIndex: file, Number: number,
			Title: t.Title, Artist: trackArtist(r, i), Album: t.Album, State: domain.TrackSaving, AddedAt: s.opts.Now()}
		s.saved.tracks = append(s.saved.tracks, st)
	case st.State == domain.TrackFailed:
		st.State, st.Error = domain.TrackSaving, ""
		s.putSaved(st)
	}
	if li >= 0 && !slices.Contains(s.saved.lists[li].Tracks, id) {
		s.saved.lists[li].Tracks = append(s.saved.lists[li].Tracks, id)
	}
	s.persistSaved()
	s.saved.mu.Unlock()
	slog.Info("track to be saved", "torrent", hash, "file", file, "n", number, "title", t.Title, "playlist", list)
	s.copyTracks()
	return st, nil
}

// RemoveTrack takes a track out of a playlist. Out of the downloads
// playlist, the copy is deleted and the track leaves every playlist.
func (s *Service) RemoveTrack(list, id string) error {
	s.saved.mu.Lock()
	defer s.saved.mu.Unlock()
	if list != DownloadsName {
		i := s.list(list)
		if i < 0 {
			return domain.ErrNotFound
		}
		j := slices.Index(s.saved.lists[i].Tracks, id)
		if j < 0 {
			return domain.ErrNotFound
		}
		s.saved.lists[i].Tracks = slices.Delete(s.saved.lists[i].Tracks, j, j+1)
		s.persistSaved()
		return nil
	}
	t, ok := s.savedTrack(id)
	if !ok {
		return domain.ErrNotFound
	}
	if t.Path != "" {
		s.deleteCopy(t.Path)
	}
	s.saved.tracks = slices.DeleteFunc(s.saved.tracks, func(t domain.SavedTrack) bool { return t.ID == id })
	for i := range s.saved.lists {
		s.saved.lists[i].Tracks = slices.DeleteFunc(s.saved.lists[i].Tracks, func(x string) bool { return x == id })
	}
	s.persistSaved()
	slog.Info("saved track deleted", "id", id, "path", t.Path)
	return nil
}

// MoveTrack moves a saved track from one playlist to the end of another;
// from the downloads playlist it is put into the other one, as it stays
// in the downloads anyway. Already in the other one, it only leaves the
// first.
func (s *Service) MoveTrack(from, id, to string) error {
	if to == DownloadsName || to == from {
		return fmt.Errorf("%w: move to another playlist of yours", domain.ErrBadName)
	}
	s.saved.mu.Lock()
	defer s.saved.mu.Unlock()
	ti := s.list(to)
	if _, ok := s.savedTrack(id); !ok || ti < 0 {
		return domain.ErrNotFound
	}
	if from != DownloadsName {
		fi := s.list(from)
		if fi < 0 || !slices.Contains(s.saved.lists[fi].Tracks, id) {
			return domain.ErrNotFound
		}
		s.saved.lists[fi].Tracks = slices.DeleteFunc(s.saved.lists[fi].Tracks, func(x string) bool { return x == id })
	}
	if !slices.Contains(s.saved.lists[ti].Tracks, id) {
		s.saved.lists[ti].Tracks = append(s.saved.lists[ti].Tracks, id)
	}
	s.persistSaved()
	slog.Info("track moved", "id", id, "from", from, "to", to)
	return nil
}

// tracksSaving reports whether a release has tracks still to be copied out
// of it: it is then not evicted.
func (s *Service) tracksSaving(hash string) bool {
	s.saved.mu.Lock()
	defer s.saved.mu.Unlock()
	return slices.ContainsFunc(s.saved.tracks, func(t domain.SavedTrack) bool {
		return t.InfoHash == hash && t.State == domain.TrackSaving
	})
}

// copyTracks starts copying the tracks to be saved whose release is ready.
func (s *Service) copyTracks() {
	if s.opts.SavedDir == "" {
		return
	}
	s.splitSaved()
	s.saved.mu.Lock()
	var todo []domain.SavedTrack
	for _, t := range s.saved.tracks {
		if t.State == domain.TrackSaving && !s.saved.copying[t.ID] {
			todo = append(todo, t)
		}
	}
	s.saved.mu.Unlock()
	for _, t := range todo {
		if r, ok := s.Release(t.InfoHash); !ok || r.State != domain.StateReady {
			continue
		}
		s.saved.mu.Lock()
		if s.saved.copying == nil {
			s.saved.copying = map[string]bool{}
		}
		busy := s.saved.copying[t.ID]
		s.saved.copying[t.ID] = true
		s.saved.mu.Unlock()
		if !busy {
			s.wg.Add(1)
			go s.copyTrack(t)
		}
	}
}

// splitSaved turns a whole file added before its cue sheet cut it into
// tracks into those tracks, in its place in every playlist. A file already
// copied stays as it is.
func (s *Service) splitSaved() {
	s.saved.mu.Lock()
	var whole []domain.SavedTrack
	for _, t := range s.saved.tracks {
		if t.Number == 0 && t.State != domain.TrackSaved && !s.saved.copying[t.ID] {
			whole = append(whole, t)
		}
	}
	s.saved.mu.Unlock()
	for _, st := range whole {
		r, ok := s.Release(st.InfoHash)
		if !ok {
			continue
		}
		var parts []domain.SavedTrack
		for i, t := range r.Tracks {
			if t.FileIndex == st.FileIndex && t.IsPart() {
				parts = append(parts, domain.SavedTrack{ID: domain.TrackID(st.InfoHash, t.FileIndex, t.Number),
					InfoHash: st.InfoHash, FileIndex: t.FileIndex, Number: t.Number, Title: t.Title,
					Artist: trackArtist(r, i), Album: t.Album, State: domain.TrackSaving, AddedAt: st.AddedAt})
			}
		}
		if len(parts) == 0 {
			continue
		}
		s.saved.mu.Lock()
		if s.replaceSaved(st.ID, parts) {
			s.persistSaved()
			slog.Info("saved image split", "id", st.ID, "tracks", len(parts))
		}
		s.saved.mu.Unlock()
	}
}

// replaceSaved puts parts in the place of the saved track id, in the
// downloads and in every playlist, skipping those already there. It reports
// false if the track is gone, copied or being copied. Caller holds
// s.saved.mu.
func (s *Service) replaceSaved(id string, parts []domain.SavedTrack) bool {
	j := slices.IndexFunc(s.saved.tracks, func(t domain.SavedTrack) bool { return t.ID == id })
	if j < 0 || s.saved.tracks[j].State == domain.TrackSaved || s.saved.copying[id] {
		return false
	}
	var add []domain.SavedTrack
	ids := make([]string, 0, len(parts))
	for _, p := range parts {
		ids = append(ids, p.ID)
		cur, have := s.savedTrack(p.ID)
		switch {
		case !have:
			add = append(add, p)
		case cur.State == domain.TrackFailed:
			cur.State, cur.Error = domain.TrackSaving, ""
			s.putSaved(cur)
		}
	}
	s.saved.tracks = slices.Replace(s.saved.tracks, j, j+1, add...)
	for i, l := range s.saved.lists {
		k := slices.Index(l.Tracks, id)
		if k < 0 {
			continue
		}
		var in []string
		for _, x := range ids {
			if !slices.Contains(l.Tracks, x) {
				in = append(in, x)
			}
		}
		s.saved.lists[i].Tracks = slices.Replace(l.Tracks, k, k+1, in...)
	}
	return true
}

func (s *Service) copyTrack(st domain.SavedTrack) {
	defer s.wg.Done()
	start := time.Now()
	rel, size, info, err := s.saveTrack(s.ctx, st)

	s.saved.mu.Lock()
	delete(s.saved.copying, st.ID)
	cur, wanted := s.savedTrack(st.ID)
	switch {
	case !wanted && err == nil:
		// Deleted while it was being copied.
		s.deleteCopy(rel)
	case !wanted:
	case err != nil:
		if s.ctx.Err() == nil {
			cur.State, cur.Error = domain.TrackFailed, err.Error()
			s.putSaved(cur)
			s.persistSaved()
		}
	default:
		// The names as the copy was made: its tags are read by now, where
		// at the add they may have been guessed from the release's name.
		cur.State, cur.Error, cur.Path = domain.TrackSaved, "", rel
		cur.Title, cur.Album = info.title, info.album
		if info.artist != unknownArtist {
			cur.Artist = info.artist
		}
		s.putSaved(cur)
		s.persistSaved()
	}
	s.saved.mu.Unlock()

	switch {
	case err != nil && s.ctx.Err() == nil:
		slog.Warn("save track", "id", st.ID, "title", st.Title, "err", err)
	case err == nil && wanted:
		slog.Info("track saved", "id", st.ID, "to", rel, "bytes", size, "took", time.Since(start).Round(time.Millisecond))
	}
}

// unknownArtist names the folder of tracks whose artist nothing tells.
const unknownArtist = "Unknown Artist"

// trackInfo is what a saved track's path and tags are made of.
type trackInfo struct {
	genre, artist, album, title string
	year, number, disc          int
	mbid                        string // the album's release group
}

// saveTrack copies one track into SavedDir/Genre/Artist/Year - Album/ as
// NN - Title, tagged, with its words beside it and the album's cover. It
// returns the copy's path relative to SavedDir, with slashes, and the
// names it went by.
func (s *Service) saveTrack(ctx context.Context, st domain.SavedTrack) (string, int64, trackInfo, error) {
	r, ok := s.Release(st.InfoHash)
	if !ok {
		return "", 0, trackInfo{}, fmt.Errorf("%w: the release is gone", domain.ErrNotFound)
	}
	isTrack := func(t domain.Track) bool {
		return t.FileIndex == st.FileIndex && (!t.IsPart() || t.Number == st.Number)
	}
	i := slices.IndexFunc(r.Tracks, isTrack)
	if i < 0 {
		return "", 0, trackInfo{}, fmt.Errorf("%w: the track is gone from the release", domain.ErrNotFound)
	}
	// The file is about to be downloaded whole anyway: its header first,
	// so the folder and the tags go by what the file says.
	r = s.readHead(ctx, r, r.Tracks[i])
	if i = slices.IndexFunc(r.Tracks, isTrack); i < 0 {
		return "", 0, trackInfo{}, fmt.Errorf("%w: the track is gone from the release", domain.ErrNotFound)
	}
	t := r.Tracks[i]
	info := s.trackInfo(ctx, r, i)

	ext := strings.ToLower(path.Ext(t.Path))
	if t.IsPart() {
		ext = ".flac"
	}
	dir := path.Join(safeName(info.genre), songName(info.artist), songName(albumFolder(info)))
	name := songName(trackFile(info)) + ext

	rc, size, err := s.openForSave(ctx, r, t)
	if err != nil {
		return "", 0, info, err
	}
	defer rc.Close()
	if err := os.MkdirAll(filepath.Join(s.opts.SavedDir, filepath.FromSlash(dir)), 0o755); err != nil {
		return "", 0, info, err
	}
	tmp, err := os.CreateTemp(filepath.Join(s.opts.SavedDir, filepath.FromSlash(dir)), ".tas-*")
	if err != nil {
		return "", 0, info, err
	}
	defer os.Remove(tmp.Name()) // a no-op once moved into place

	cover, words := s.saveExtras(ctx, r, t, info)
	in := &counter{r: rc}
	err = s.copySong(tmp, in, ext, info, cover, words)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil && in.n != size {
		err = fmt.Errorf("copied %d bytes of %d", in.n, size)
	}
	if err != nil {
		return "", 0, info, err
	}

	rel := uniquePath(s.opts.SavedDir, dir, name)
	if err := os.Rename(tmp.Name(), filepath.Join(s.opts.SavedDir, filepath.FromSlash(rel))); err != nil {
		return "", 0, info, err
	}
	s.writeExtras(rel, dir, cover, words)
	return rel, size, info, nil
}

// saveExtras is what the library has for a song being saved: the large
// cover and the words. Nothing without the library or with tags off.
func (s *Service) saveExtras(ctx context.Context, r domain.Release, t domain.Track, info trackInfo) ([]byte, library.Lyrics) {
	lib := s.opts.Library
	if lib == nil || !s.opts.SaveTags {
		return nil, library.Lyrics{}
	}
	var cover []byte
	if info.mbid != "" {
		cover, _ = lib.CoverLarge(ctx, info.mbid)
	}
	number := 0
	if t.IsPart() {
		number = t.Number
	}
	words, _ := s.Lyrics(ctx, r.InfoHash, t.FileIndex, number)
	return cover, words
}

// copySong copies a song into its file: a FLAC with the tags, words and
// cover added, anything else byte for byte.
func (s *Service) copySong(w io.Writer, in io.Reader, ext string, info trackInfo, cover []byte, words library.Lyrics) error {
	if ext != ".flac" || !s.opts.SaveTags {
		_, err := io.CopyBuffer(w, in, make([]byte, copyBuffer))
		return err
	}
	e := flactag.Edit{Tags: trackTags(info), Drop: hasLink}
	if text := lyricsText(words); text != "" {
		e.Tags = append(e.Tags, [2]string{"LYRICS", text})
	}
	if cover != nil {
		if p, err := flactag.NewPicture(cover); err == nil {
			e.Cover = p
		}
	}
	_, err := flactag.Copy(w, in, e)
	if errors.Is(err, flactag.ErrNotFLAC) {
		err = fmt.Errorf("not a FLAC file: %w", err)
	}
	return err
}

// writeExtras puts the words, as a .lrc, next to a saved song at rel and
// the cover into its folder dir, unless one is there already.
func (s *Service) writeExtras(rel, dir string, cover []byte, words library.Lyrics) {
	if len(words.Synced) > 0 {
		name := strings.TrimSuffix(rel, path.Ext(rel)) + ".lrc"
		if err := os.WriteFile(filepath.Join(s.opts.SavedDir, filepath.FromSlash(name)), []byte(lrc(words.Synced)), 0o644); err != nil {
			slog.Warn("save words", "path", name, "err", err)
		}
	}
	if cover != nil {
		if c := filepath.Join(s.opts.SavedDir, filepath.FromSlash(dir), "cover.jpg"); !exists(c) {
			if err := os.WriteFile(c, cover, 0o644); err != nil {
				slog.Warn("save cover", "path", c, "err", err)
			}
		}
	}
}

// openForSave reads a track: its file, or a track cut from an album image.
// Unlike a player's read it is not listening: nothing shows as playing.
func (s *Service) openForSave(ctx context.Context, r domain.Release, t domain.Track) (io.ReadCloser, int64, error) {
	rc, size, err := s.eng.Open(ctx, r.InfoHash, t.FileIndex)
	if err != nil {
		return nil, 0, err
	}
	if !t.IsPart() {
		return rc, size, nil
	}
	if isAPE(t.Path) {
		// Read on from where the last frame ended: one reader, its readahead.
		defer rc.Close()
		return cutAPE(&readerAt{rs: rc}, size, t, s.opts.SavedDir)
	}
	if !isFLAC(t.Path) {
		rc.Close()
		return nil, 0, fmt.Errorf("%w: a track of a %s image cannot be cut out", domain.ErrUnsupported, path.Ext(t.Path))
	}
	p, err := s.cut(&engineAt{s: s, ctx: ctx, hash: r.InfoHash, file: t.FileIndex}, size, t)
	if err != nil {
		rc.Close()
		return nil, 0, err
	}
	return struct {
		io.Reader
		io.Closer
	}{p.NewReader(&readerAt{rs: rc}), rc}, p.Size(), nil
}

// trackInfo gathers a track's names: from the album the library found for
// it, else from its tags and folder; the genre is the artist's.
func (s *Service) trackInfo(ctx context.Context, r domain.Release, i int) trackInfo {
	t := r.Tracks[i]
	info := trackInfo{artist: trackArtist(r, i), album: t.Album, title: t.Title, number: t.Number, disc: t.Disc}
	for _, a := range r.Albums {
		k := slices.Index(a.Tracks, i)
		if k < 0 {
			continue
		}
		info.album, info.year, info.mbid = a.Title, a.Year, a.MBID
		if info.artist == "" {
			info.artist = a.Artist
		}
		if x, ok := listed(r.Tracks, a.Tracks, a.Listing, k); ok && !t.IsPart() {
			// The rip's own number, when it has one: its files go in its
			// order. The disc, which a rip often does not tell, the listing's.
			info.title = x.Title
			if t.Number == 0 {
				info.number = x.Number
			}
			if t.Disc == 0 {
				info.disc = x.Disc
			}
		}
		break
	}
	if info.artist == "" {
		info.artist = unknownArtist
	}
	if info.mbid == "" {
		// Not found in the library: the folder's name, or the release's,
		// without the artist and the year in it: "Artist - Album (1994)".
		folder := path.Base(path.Dir(t.Path))
		if folder == "." || folder == "/" {
			folder = r.Name
		}
		name := cmp.Or(info.album, folder)
		title, year, _ := library.ParseAlbum(name, info.artist)
		if year == 0 {
			_, year, _ = library.ParseAlbum(folder, info.artist)
		}
		if title == "" {
			title = name
		}
		info.album = title
		if info.year == 0 {
			info.year = year
		}
	}
	if info.title == "" {
		info.title = strings.TrimSuffix(path.Base(t.Path), path.Ext(t.Path))
	}
	info.genre = s.genreOf(ctx, info.artist)
	return info
}

// trackArtist is the artist of a release's track: its tag, else the artist
// of the album the library found, else the release's name before " - ".
func trackArtist(r domain.Release, i int) string {
	if a := r.Tracks[i].Artist; a != "" {
		return a
	}
	for _, a := range r.Albums {
		if slices.Contains(a.Tracks, i) && a.Artist != "" {
			return a.Artist
		}
	}
	return library.ArtistOf(r.Name)
}

// genreOf is the folder of an artist's main genre: the most voted for in
// MusicBrainz, in title case; unknownGenre when there is none or no library.
func (s *Service) genreOf(ctx context.Context, artist string) string {
	key := strings.ToLower(strings.TrimSpace(artist))
	s.saved.mu.Lock()
	g, ok := s.saved.genres[key]
	s.saved.mu.Unlock()
	if ok {
		return g
	}
	g = unknownGenre
	lib := s.opts.Library
	if lib != nil {
		as, err := lib.FindArtists(ctx, artist)
		if err != nil {
			// Not remembered: the library may answer next time.
			return g
		}
		for _, a := range as {
			if len(a.Genres) > 0 {
				g = titleCase(a.Genres[0])
				break
			}
		}
	}
	s.saved.mu.Lock()
	if s.saved.genres == nil {
		s.saved.genres = map[string]string{}
	}
	s.saved.genres[key] = g
	s.saved.mu.Unlock()
	return g
}

// titleCase capitalises each word: "dream pop" is "Dream Pop".
func titleCase(s string) string {
	rs := []rune(s)
	for i, r := range rs {
		if i == 0 || !unicode.IsLetter(rs[i-1]) && rs[i-1] != '\'' {
			rs[i] = unicode.ToUpper(r)
		}
	}
	return string(rs)
}

// albumFolder is "1994 - The Glass Orchard", or the album alone without a
// year.
// songName is a name made of tags as a file name: what Windows forbids and
// a title has as punctuation goes or becomes its like, the rest as
// safeName makes it. "Am I the Tide?" is "Am I the Tide".
func songName(s string) string {
	return safeName(strings.TrimSpace(tagPunct.Replace(s)))
}

var tagPunct = strings.NewReplacer("?", "", "*", "", `"`, "'")

func albumFolder(i trackInfo) string {
	if i.year > 0 {
		return strconv.Itoa(i.year) + " - " + i.album
	}
	return i.album
}

// trackFile is "14 - Ember", "1-14 - Ember" on a second disc of an album or
// more, "Ember" without a number.
func trackFile(i trackInfo) string {
	switch {
	case i.number > 0 && i.disc > 1:
		return fmt.Sprintf("%d-%02d - %s", i.disc, i.number, i.title)
	case i.number > 0:
		return fmt.Sprintf("%02d - %s", i.number, i.title)
	}
	return i.title
}

// lyricsText is the words for a LYRICS tag: with their times if they
// have them; none for an instrumental.
func lyricsText(l library.Lyrics) string {
	switch {
	case l.Instrumental:
		return ""
	case len(l.Synced) > 0:
		return lrc(l.Synced)
	}
	return l.Plain
}

// hasLink tells a field of the rip with a link in its value or its key, a
// field the copy goes without: an address is the ripper's ad, not a tag
// of the song. The words are kept whatever they say.
func hasLink(key, value string) bool {
	if key == "LYRICS" || key == "UNSYNCEDLYRICS" {
		return false
	}
	for _, x := range []string{key, value} {
		x = strings.ToLower(x)
		if strings.Contains(x, "://") || strings.Contains(x, "www.") {
			return true
		}
	}
	return false
}

// trackTags are the tags a saved track gets where its file has none.
func trackTags(i trackInfo) [][2]string {
	tags := [][2]string{{"TITLE", i.title}, {"ARTIST", i.artist}, {"ALBUM", i.album}}
	if i.year > 0 {
		tags = append(tags, [2]string{"DATE", strconv.Itoa(i.year)})
	}
	if i.number > 0 {
		tags = append(tags, [2]string{"TRACKNUMBER", strconv.Itoa(i.number)})
	}
	if i.disc > 0 {
		tags = append(tags, [2]string{"DISCNUMBER", strconv.Itoa(i.disc)})
	}
	if i.genre != unknownGenre {
		tags = append(tags, [2]string{"GENRE", i.genre})
	}
	if i.mbid != "" {
		tags = append(tags, [2]string{"MUSICBRAINZ_RELEASEGROUPID", i.mbid})
	}
	return tags
}

// uniquePath is dir/name, or dir/name (2)… when taken; /-separated.
func uniquePath(root, dir, name string) string {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for n := 1; ; n++ {
		p := path.Join(dir, name)
		if n > 1 {
			p = path.Join(dir, fmt.Sprintf("%s (%d)%s", base, n, ext))
		}
		if !exists(filepath.Join(root, filepath.FromSlash(p))) {
			return p
		}
	}
}

// deleteCopy deletes a saved track's file and its words, and the folders
// left with nothing but a cover. Caller holds s.saved.mu.
func (s *Service) deleteCopy(rel string) {
	full := filepath.Join(s.opts.SavedDir, filepath.FromSlash(rel))
	if !filepath.IsLocal(filepath.FromSlash(rel)) {
		slog.Warn("saved track outside the saved folder, kept", "path", rel)
		return
	}
	s.removeFile(full)
	s.removeFile(strings.TrimSuffix(full, filepath.Ext(full)) + ".lrc")
	root := filepath.Clean(s.opts.SavedDir)
	for dir := filepath.Dir(full); dir != root && strings.HasPrefix(dir, root); dir = filepath.Dir(dir) {
		es, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		if len(es) == 1 && strings.EqualFold(es[0].Name(), "cover.jpg") {
			s.removeFile(filepath.Join(dir, es[0].Name()))
		} else if len(es) > 0 {
			return
		}
		if err := os.Remove(dir); err != nil {
			return
		}
	}
}

func (s *Service) removeFile(p string) {
	if p == "" {
		return
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("remove", "path", p, "err", err)
	}
}

// writePlaylists writes each playlist as an .m3u8 in SavedDir, its saved
// tracks by paths relative to it, so that any player opens it, wherever the
// folder is moved. Caller holds s.saved.mu.
func (s *Service) writePlaylists() {
	if s.opts.SavedDir == "" {
		return
	}
	lists := []store.SavedPlaylist{{Name: DownloadsName, Tracks: trackIDs(s.saved.tracks)}}
	lists = append(lists, s.saved.lists...)
	for _, l := range lists {
		var b strings.Builder
		b.WriteString("#EXTM3U\n")
		n := 0
		for _, id := range l.Tracks {
			t, ok := s.savedTrack(id)
			if !ok || t.State != domain.TrackSaved || t.Path == "" {
				continue
			}
			who := t.Title
			if t.Artist != "" {
				who = t.Artist + " - " + t.Title
			}
			fmt.Fprintf(&b, "#EXTINF:-1,%s\n%s\n", strings.ReplaceAll(who, "\n", " "), filepath.FromSlash(t.Path))
			n++
		}
		f := s.playlistFile(l.Name)
		if n == 0 {
			s.removeFile(f)
			continue
		}
		if err := os.MkdirAll(s.opts.SavedDir, 0o755); err != nil {
			slog.Warn("playlist", "name", l.Name, "err", err)
			continue
		}
		if err := writeFileAtomic(f, []byte(b.String())); err != nil {
			slog.Warn("playlist", "name", l.Name, "err", err)
		}
	}
}

func writeFileAtomic(p string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tas-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// playlistName checks a name for a playlist: it becomes a file name.
func (s *Service) playlistName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	switch {
	case s.opts.SavedDir == "":
		return "", ErrSaveOff
	case name == "" || strings.HasPrefix(name, "."):
		return "", fmt.Errorf("%w: empty", domain.ErrBadName)
	case strings.EqualFold(name, DownloadsName) || strings.EqualFold(name+".m3u8", DownloadsFile):
		return "", fmt.Errorf("%w: %q is the downloads playlist", domain.ErrBadName, name)
	case safeName(name) != name:
		return "", fmt.Errorf("%w: %q: no \\ / : * ? \" < > | in a playlist's name", domain.ErrBadName, name)
	case len(name) > 120:
		return "", fmt.Errorf("%w: too long", domain.ErrBadName)
	}
	return name, nil
}

// list is the index of a user's playlist by name, -1 if none. Caller holds
// s.saved.mu.
func (s *Service) list(name string) int {
	return slices.IndexFunc(s.saved.lists, func(l store.SavedPlaylist) bool { return l.Name == name })
}

// savedTrack is a saved track by ID. Caller holds s.saved.mu.
func (s *Service) savedTrack(id string) (domain.SavedTrack, bool) {
	i := slices.IndexFunc(s.saved.tracks, func(t domain.SavedTrack) bool { return t.ID == id })
	if i < 0 {
		return domain.SavedTrack{}, false
	}
	return s.saved.tracks[i], true
}

// putSaved replaces a saved track by its ID. Caller holds s.saved.mu.
func (s *Service) putSaved(t domain.SavedTrack) {
	if i := slices.IndexFunc(s.saved.tracks, func(x domain.SavedTrack) bool { return x.ID == t.ID }); i >= 0 {
		s.saved.tracks[i] = t
	}
}

func trackIDs(ts []domain.SavedTrack) []string {
	ids := make([]string, len(ts))
	for i, t := range ts {
		ids[i] = t.ID
	}
	return ids
}

func sameIDs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}
