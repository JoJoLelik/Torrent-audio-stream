package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"torrent-audio-stream/internal/catalog"
	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/library"
	"torrent-audio-stream/internal/playlistimport"
	"torrent-audio-stream/internal/search"
	"torrent-audio-stream/internal/store"
)

// Searcher finds releases on torrent indexes; the import of playlists
// looks albums up with it.
type Searcher interface {
	Search(ctx context.Context, query string, lossless bool) (search.Answer, error)
}

// SongFinder finds a song by its artist and title in the online library.
type SongFinder interface {
	FindSongs(ctx context.Context, q string) ([]library.Song, error)
}

// ErrImportOff: the import needs the library and the search.
var ErrImportOff = fmt.Errorf("%w: the import of playlists needs the library (-library) and the search (-search)", domain.ErrDisabled)

// importMetaWait is how long the releases of an album get to bring their
// metadata. Of those that do, about as many come in each quarter of a
// minute, so a short wait loses many.
const importMetaWait = 90 * time.Second

// importReleases is how many releases of one album are tried, at once.
const importReleases = 3

// importSongWait is how long one song is looked for at most: one no
// release brings would hold the import up for many tries of releases.
const importSongWait = 5 * time.Minute

// importArtistRounds is how many times importReleases of the artist's own
// releases are tried when none of the song's albums brought it.
const importArtistRounds = 2

type importJob struct {
	playlistimport.Job
	tracks []playlistimport.Track
	cancel context.CancelFunc
	// closing is set once the job ran out of songs: an import into the
	// playlist then starts a job of its own.
	closing bool
	// tries are those of the songs looked up again on their own.
	tries map[playlistimport.Track]int
}

type imports struct {
	mu   sync.Mutex
	jobs []*importJob
	seq  int
	run  sync.Mutex // one job at a time: the library and the indexes are shared
	fill sync.Mutex // one release at a time puts songs not found into playlists
}

// Import looks the songs of a list up one by one, in the background, and
// puts those found into the playlist name, made if it is not there. The
// job's progress is read with Imports.
func (s *Service) Import(name string, tracks []playlistimport.Track) (playlistimport.Job, error) {
	if s.opts.SavedDir == "" {
		return playlistimport.Job{}, ErrSaveOff
	}
	if s.opts.Search == nil || s.opts.Songs == nil {
		return playlistimport.Job{}, ErrImportOff
	}
	if len(tracks) == 0 {
		return playlistimport.Job{}, fmt.Errorf("%w: nothing to import", domain.ErrBadName)
	}
	name, err := s.playlistName(name)
	if err != nil {
		return playlistimport.Job{}, err
	}
	if err := s.CreatePlaylist(name); err != nil && !errors.Is(err, domain.ErrExists) {
		return playlistimport.Job{}, err
	}
	return s.startImport(name, tracks, "", false)
}

// startImport starts the job of an import, or of a replace of the track
// replace; keep keeps that track in the playlist.
func (s *Service) startImport(name string, tracks []playlistimport.Track, replace string, keep bool) (playlistimport.Job, error) {
	s.imports.mu.Lock()
	// An import into the playlist under way takes the songs it has not
	// got: one job for a playlist, not one more with each import again.
	if i := slices.IndexFunc(s.imports.jobs, func(j *importJob) bool {
		return j.Playlist == name && j.Replace == replace && !over(j) && !j.closing
	}); i >= 0 {
		job := s.imports.jobs[i]
		added := 0
		for _, tr := range tracks {
			if !slices.ContainsFunc(job.tracks, func(have playlistimport.Track) bool { return sameSong(have, tr) }) {
				job.tracks = append(job.tracks, tr)
				added++
			}
		}
		job.Total = len(job.tracks)
		s.persistImports()
		snap := job.snapshot()
		s.imports.mu.Unlock()
		slog.Info("import joined", "job", job.ID, "playlist", name, "tracks", len(tracks), "added", added)
		return snap, nil
	}
	ctx, cancel := context.WithCancel(s.ctx)
	// What an earlier import into the playlist left, or an earlier look
	// for the track: the new one says it.
	s.imports.jobs = slices.DeleteFunc(s.imports.jobs, func(j *importJob) bool {
		return j.Playlist == name && j.Replace == replace && over(j)
	})
	s.imports.seq++
	job := &importJob{
		Job: playlistimport.Job{ID: strconv.Itoa(s.imports.seq), Playlist: name, Replace: replace, Keep: keep, Total: len(tracks),
			State: playlistimport.JobWaiting, Missing: []playlistimport.Missing{}, Started: s.opts.Now()},
		tracks: slices.Clone(tracks),
		cancel: cancel,
	}
	s.imports.jobs = append(s.imports.jobs, job)
	s.persistImports()
	snap := job.snapshot()
	s.imports.mu.Unlock()
	slog.Info("import started", "job", job.ID, "playlist", name, "tracks", len(tracks), "replace", replace)
	s.wg.Add(1)
	go s.runImport(ctx, job)
	return snap, nil
}

// ReplaceTrack looks, in the background, for another release of the
// song of a track of a playlist, the song as released: on one of its
// albums, EPs or singles, no live version, no compilation. The track found
// takes the place of the old one in the playlist; the old one stays saved.
// With keep the old one stays in the playlist too, the one found right
// after it. With to, the old one is put in that playlist at once.
// The job is read with Imports, its Replace the track's ID.
func (s *Service) ReplaceTrack(list, id string, keep bool, to string) (playlistimport.Job, error) {
	if s.opts.Search == nil || s.opts.Songs == nil {
		return playlistimport.Job{}, ErrImportOff
	}
	if list == DownloadsName {
		return playlistimport.Job{}, fmt.Errorf("%w: the downloads playlist holds every copy", domain.ErrBadName)
	}
	s.saved.mu.Lock()
	li := s.list(list)
	t, ok := s.savedTrack(id)
	in := li >= 0 && slices.Contains(s.saved.lists[li].Tracks, id)
	s.saved.mu.Unlock()
	if !ok || !in {
		return playlistimport.Job{}, domain.ErrNotFound
	}
	s.imports.mu.Lock()
	busy := slices.ContainsFunc(s.imports.jobs, func(j *importJob) bool { return j.Playlist == list && j.Replace == id && !over(j) })
	s.imports.mu.Unlock()
	if busy {
		return playlistimport.Job{}, fmt.Errorf("%w: already looked for", domain.ErrExists)
	}
	if to == list {
		return playlistimport.Job{}, fmt.Errorf("%w: put it in another playlist", domain.ErrBadName)
	}
	if to != "" {
		if err := s.MoveTrack(DownloadsName, id, to); err != nil {
			return playlistimport.Job{}, err
		}
	}
	title := t.Title
	// "NN - Artist - Title" of a file without tags: the title is its last part.
	if t.Artist != "" && strings.Contains(title, " - ") {
		parts := strings.Split(title, " - ")
		title = parts[len(parts)-1]
	}
	return s.startImport(list, []playlistimport.Track{{Artist: t.Artist, Title: title}}, id, keep)
}

// replaceInList puts the track id where old is in a playlist, old out,
// or with keep right after old; id leaves the place it had there, if any.
// With old gone meanwhile, id stays where the import put it.
func (s *Service) replaceInList(list, old, id string, keep bool) {
	s.saved.mu.Lock()
	defer s.saved.mu.Unlock()
	li := s.list(list)
	if li < 0 || old == id {
		return
	}
	ids := s.saved.lists[li].Tracks
	i := slices.Index(ids, old)
	if i < 0 {
		return
	}
	out := make([]string, 0, len(ids))
	for j, x := range ids {
		switch {
		case j == i && keep:
			out = append(out, old, id)
		case j == i:
			out = append(out, id)
		case x != id:
			out = append(out, x)
		}
	}
	s.saved.lists[li].Tracks = out
	s.persistSaved()
	slog.Info("track replaced", "playlist", list, "old", old, "new", id, "keep", keep)
}

// persistImports stores the imports, so that one cut short by a restart
// goes on from where it was. Caller holds imports.mu.
func (s *Service) persistImports() {
	if s.opts.Store == nil {
		return
	}
	out := make([]store.Import, 0, len(s.imports.jobs))
	for _, j := range s.imports.jobs {
		out = append(out, store.Import{Job: j.snapshot(), Tracks: j.tracks})
	}
	if err := s.opts.Store.SaveImports(out); err != nil {
		slog.Warn("save imports", "err", err)
	}
}

// restoreImports brings back the imports of the previous run: those over
// as they were, those cut short going on from the song they were at.
func (s *Service) restoreImports() {
	if s.opts.Store == nil {
		return
	}
	stored, err := s.opts.Store.LoadImports()
	if err != nil {
		slog.Warn("imports", "err", err)
		return
	}
	s.unqueueImported(stored)
	canImport := s.opts.SavedDir != "" && s.opts.Search != nil && s.opts.Songs != nil
	var resume []*importJob
	s.imports.mu.Lock()
	for _, v := range stored {
		if id, err := strconv.Atoi(v.ID); err == nil && id > s.imports.seq {
			s.imports.seq = id
		}
		job := &importJob{Job: v.Job, tracks: v.Tracks, cancel: func() {}}
		if job.Missing == nil {
			job.Missing = []playlistimport.Missing{}
		}
		job.Current = ""
		under := job.State == playlistimport.JobWaiting || job.State == playlistimport.JobRunning
		if under && job.Done >= len(job.tracks) {
			// Every song looked up, the stop came before it was marked.
			job.State = playlistimport.JobDone
			if job.Finished.IsZero() {
				job.Finished = s.opts.Now()
			}
		} else if under && joinStored(s.imports.jobs, job) {
			continue
		} else if under && canImport {
			job.State = playlistimport.JobWaiting
			resume = append(resume, job)
		} else if job.State != playlistimport.JobDone {
			job.State = playlistimport.JobCancelled
		}
		s.imports.jobs = append(s.imports.jobs, job)
	}
	// Of the imports over, the last of each playlist: older versions kept
	// them all, one more with each import again.
	type of struct{ list, replace string }
	last := map[of]string{}
	for _, j := range s.imports.jobs {
		if over(j) {
			last[of{j.Playlist, j.Replace}] = j.ID
		}
	}
	s.imports.jobs = slices.DeleteFunc(s.imports.jobs, func(j *importJob) bool { return over(j) && last[of{j.Playlist, j.Replace}] != j.ID })
	s.persistImports()
	s.imports.mu.Unlock()
	if len(resume) == 0 {
		return
	}
	// One goroutine for all of them: they go on in their order.
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for _, job := range resume {
			if s.ctx.Err() != nil {
				return
			}
			ctx, cancel := context.WithCancel(s.ctx)
			s.imports.mu.Lock()
			job.cancel = cancel
			s.imports.mu.Unlock()
			slog.Info("import resumed", "job", job.ID, "playlist", job.Playlist, "done", job.Done, "of", job.Total)
			s.wg.Add(1)
			s.runImport(ctx, job)
		}
	}()
}

// Imports are the imports started since the daemon started, the oldest
// first.
func (s *Service) Imports() []playlistimport.Job {
	s.imports.mu.Lock()
	defer s.imports.mu.Unlock()
	out := make([]playlistimport.Job, 0, len(s.imports.jobs))
	for _, j := range s.imports.jobs {
		out = append(out, j.snapshot())
	}
	return out
}

// RetryImport looks up again the songs an import that is over did not
// find: all of them, with those a cancelled one did not get to; or with
// song >= 0 the one at that place of its Missing. The job goes on in
// place, in the queue of imports, with what it found kept.
func (s *Service) RetryImport(id string, song int) (playlistimport.Job, error) {
	if s.opts.Search == nil || s.opts.Songs == nil {
		return playlistimport.Job{}, ErrImportOff
	}
	s.imports.mu.Lock()
	i := slices.IndexFunc(s.imports.jobs, func(j *importJob) bool { return j.ID == id })
	if i < 0 {
		s.imports.mu.Unlock()
		return playlistimport.Job{}, domain.ErrNotFound
	}
	job := s.imports.jobs[i]
	if !over(job) {
		s.imports.mu.Unlock()
		return playlistimport.Job{}, fmt.Errorf("%w: the import is under way", domain.ErrExists)
	}
	var queue []playlistimport.Track
	var keep []playlistimport.Missing
	switch {
	case song >= len(job.Missing):
		s.imports.mu.Unlock()
		return playlistimport.Job{}, fmt.Errorf("%w: no such song not found", domain.ErrNotFound)
	case song >= 0:
		queue = []playlistimport.Track{job.Missing[song].Track}
		keep = slices.Delete(slices.Clone(job.Missing), song, song+1)
	default:
		for _, m := range job.Missing {
			queue = append(queue, m.Track)
		}
		queue = append(queue, job.tracks[min(job.Done, len(job.tracks)):]...)
		keep = []playlistimport.Missing{}
	}
	if len(queue) == 0 {
		s.imports.mu.Unlock()
		return playlistimport.Job{}, fmt.Errorf("%w: nothing to look up again", domain.ErrNotFound)
	}
	job.tries = nil // asked for: the count of the looks on their own starts over
	snap := s.again(job, queue, keep)
	s.imports.mu.Unlock()
	return snap, nil
}

// again starts a job that is over again on the songs of queue, keeping
// keep of its missing. Caller holds imports.mu.
func (s *Service) again(job *importJob, queue []playlistimport.Track, keep []playlistimport.Missing) playlistimport.Job {
	// The songs looked up go last, after the rest: the job goes on from
	// there, as after a restart.
	others := slices.Clone(job.tracks)
	for _, q := range queue {
		if k := slices.Index(others, q); k >= 0 {
			others = slices.Delete(others, k, k+1)
		}
	}
	ctx, cancel := context.WithCancel(s.ctx)
	job.tracks = append(others, queue...)
	job.Total, job.Done, job.Missing = len(job.tracks), len(others), keep
	job.State, job.Current, job.Finished, job.cancel = playlistimport.JobWaiting, "", time.Time{}, cancel
	s.persistImports()
	slog.Info("import again", "job", job.ID, "playlist", job.Playlist, "songs", len(queue))
	s.wg.Add(1)
	go s.runImport(ctx, job)
	return job.snapshot()
}

// CancelImport stops an import, or forgets one that is over.
func (s *Service) CancelImport(id string) error {
	s.imports.mu.Lock()
	defer s.imports.mu.Unlock()
	i := slices.IndexFunc(s.imports.jobs, func(j *importJob) bool { return j.ID == id })
	if i < 0 {
		return domain.ErrNotFound
	}
	s.imports.jobs[i].cancel()
	s.imports.jobs = slices.Delete(s.imports.jobs, i, i+1)
	s.persistImports()
	return nil
}

// over tells an import is done or cancelled.
func over(j *importJob) bool {
	return j.State == playlistimport.JobDone || j.State == playlistimport.JobCancelled
}

// snapshot is the job as it is now; caller holds imports.mu.
func (j *importJob) snapshot() playlistimport.Job {
	out := j.Job
	out.Missing = slices.Clone(j.Missing)
	return out
}

func (s *Service) runImport(ctx context.Context, job *importJob) {
	defer s.wg.Done()
	defer job.cancel()
	s.imports.run.Lock()
	defer s.imports.run.Unlock()
	update := func(f func()) {
		s.imports.mu.Lock()
		f()
		s.imports.mu.Unlock()
	}
	update(func() { job.State = playlistimport.JobRunning })
	// From the song it was at, when it goes on after a restart. The songs
	// are read each time: an import into the same playlist adds to them.
	planned := map[string]bool{}
	hints := map[playlistimport.Track]string{}
	for ctx.Err() == nil {
		var tr playlistimport.Track
		var rest []playlistimport.Track
		update(func() {
			if job.Done < len(job.tracks) {
				rest = slices.Clone(job.tracks[job.Done:])
				tr = rest[0]
				job.Current = tr.String()
			} else {
				job.closing = true
			}
		})
		if rest == nil {
			break
		}
		// At an artist's first song, all of the artist's: one release for
		// the songs of one album, a discography for those of several.
		if k := artistOf(tr); job.Replace == "" && k != "" && !planned[k] {
			planned[k] = true
			if group := sameArtist(rest, k); len(group) > 1 {
				maps.Copy(hints, s.planArtist(ctx, group))
			}
		}
		sctx, scancel := context.WithTimeout(ctx, importSongWait)
		id, why := s.importOne(sctx, job.Playlist, tr, job.Replace, hints[tr])
		late := sctx.Err() != nil
		scancel()
		if ctx.Err() != nil {
			break
		}
		if late && id == "" {
			why = fmt.Sprintf("not found in %v", importSongWait)
		}
		if job.Replace != "" && id != "" {
			s.replaceInList(job.Playlist, job.Replace, id, job.Keep)
		}
		update(func() {
			job.Done++
			if why == "" {
				job.Found++
			} else {
				job.Missing = append(job.Missing, playlistimport.Missing{Track: tr, Why: why, Tries: job.tries[tr]})
			}
			s.persistImports()
		})
		slog.Info("import", "job", job.ID, "track", tr.String(), "found", why == "", "why", why)
	}
	// Once more for the songs not found, here only: a release the import
	// added for a later song may hold one.
	if ctx.Err() == nil && job.Replace == "" {
		s.againLocal(ctx, job)
	}
	update(func() {
		job.Current = ""
		switch {
		case job.Done >= len(job.tracks):
			// Every song looked up: done, even as the daemon stops.
			job.Finished = s.opts.Now()
			job.State = playlistimport.JobDone
		case s.ctx.Err() != nil:
			// The daemon is stopping: the job stays as it is, stored, to
			// go on at the next start.
		case ctx.Err() != nil:
			job.Finished = s.opts.Now()
			job.State = playlistimport.JobCancelled
		default:
			job.Finished = s.opts.Now()
			job.State = playlistimport.JobDone
		}
		// A track replaced is done with: the playlist shows the new one.
		if job.Replace != "" && job.State == playlistimport.JobDone && len(job.Missing) == 0 {
			s.imports.jobs = slices.DeleteFunc(s.imports.jobs, func(j *importJob) bool { return j == job })
		}
		s.persistImports()
	})
	slog.Info("import over", "job", job.ID, "playlist", job.Playlist, "found", job.Found, "of", job.Total, "state", job.State)
}

// importOne finds one song and puts it in the playlist: a saved copy, a
// track of a release in the cache, or a release of one of its albums found
// on the indexes. It returns the ID of the track put in, or why not.
//
// With replace, the ID of a track of the list, it looks for another
// release than that track's, and for the song as released: on one of its
// albums, EPs or singles, no live version, no compilation.
//
// The album, when given, is searched for first: the one the artist's
// other songs of the list share.
// replacement is the song as released, for a track to replace (replace
// names it): what the old track's title adds to it is what was wrong
// with it. want learns the song's studio albums and artists.
func (s *Service) replacement(ctx context.Context, tr playlistimport.Track, want *songWant, replace string) (library.Song, string) {
	want.studio, want.not = true, strings.SplitN(replace, "/", 2)[0]
	want.live, want.own = false, words(playlistimport.Base(tr.Title))
	want.album = "" // the old track's: the one that was wrong
	song, why := s.findSong(ctx, tr, *want)
	if why != "" {
		return song, why
	}
	want.studioAlbums(song.Albums)
	for _, k := range artistKeys(song.Artist) {
		if !slices.Contains(want.artists, k) {
			want.artists = append(want.artists, k)
		}
	}
	return song, ""
}

// importHad adds a song that is saved already, or in the cache, to the
// list; ok tells whether it was either.
func (s *Service) importHad(list string, want songWant) (id, why string, ok bool) {
	if id := s.savedMatch(want); id != "" {
		if err := s.addSavedToList(list, id); err != nil {
			return "", err.Error(), true
		}
		return id, "", true
	}
	if hash, t, ok := s.cachedMatch(want); ok {
		st, err := s.AddTrack(list, hash, t.FileIndex, t.Number)
		if err != nil {
			return "", err.Error(), true
		}
		return st.ID, "", true
	}
	return "", "", false
}

func (s *Service) importOne(ctx context.Context, list string, tr playlistimport.Track, replace, album string) (string, string) {
	want := wantOf(tr)
	if want.title == "" {
		return "", "no title"
	}
	var song library.Song
	if replace != "" {
		var why string
		if song, why = s.replacement(ctx, tr, &want, replace); why != "" {
			return "", why
		}
	}
	if id, why, ok := s.importHad(list, want); ok {
		return id, why
	}

	var searchErr, lastDrop string
	tried := map[string]bool{} // a release found for several albums, or again without lossless, once
	if want.not != "" {
		tried[want.not] = true
	}
	known := map[string]catalog.Record{}
	// The releases of the catalog first: by the artist as the file
	// spells it, and as the library does.
	if id, why := s.fromCatalog(ctx, list, want, tried, known); id != "" {
		return id, ""
	} else if why != "" {
		lastDrop = why
	}
	// A song the library does not know is still looked for on the indexes:
	// by the album the file names, then by the artist.
	var libWhy string
	if replace == "" {
		if song, libWhy = s.findSong(ctx, tr, want); libWhy != "" {
			first := playlistimport.Artists(tr.Artist)[0]
			if first == "" {
				return "", cmp.Or(lastDrop, libWhy)
			}
			song = library.Song{Title: tr.Title, Artist: first}
			if tr.Album != "" {
				song.Albums = []library.SongAlbum{{Title: tr.Album}}
			}
		}
		// The song's artist as the library spells it, for the search and
		// for telling its track in a release.
		if keys := artistKeys(song.Artist); !slices.Equal(keys, want.artists) {
			want.artists = keys
			if id, why := s.fromCatalog(ctx, list, want, tried, known); id != "" {
				return id, ""
			} else if why != "" {
				lastDrop = why
			}
		}
	}
	albums := albumsToSearch(orderAlbums(song.Albums, cmp.Or(album, tr.Album)), want)
	var found string
	try := func(ans search.Answer, err error, live bool, rounds int, album string) bool {
		if err != nil {
			searchErr = err.Error()
			return false
		}
		s.catalogFound(ans.Results, want.artists, album)
		rs := releaseOrder(ans.Results, live)
		byMisses(rs, known)
		for range rounds {
			id, why := s.tryReleases(ctx, list, rs, want, tried)
			if id != "" {
				found = id
				return true
			}
			if why == "" {
				return false // nothing left to try
			}
			lastDrop = why
		}
		return false
	}
	for _, lossless := range []bool{true, false} {
		for _, al := range albums {
			if ctx.Err() != nil {
				return "", "cancelled"
			}
			ans, err := s.opts.Search.Search(ctx, song.Artist+" "+al.Title, lossless)
			if try(ans, err, want.live || isLive(al.Title), 1, al.Title) {
				return found, ""
			}
		}
		// Any release of the artist's then: the album by another name, a
		// reissue, a discography. The song matters, the album does not.
		if ctx.Err() != nil {
			return "", "cancelled"
		}
		if song.Artist != "" {
			ans, err := s.opts.Search.Search(ctx, song.Artist, lossless)
			if try(ans, err, want.live, importArtistRounds, "") {
				return found, ""
			}
		}
	}
	why := "no release of the artist's on the indexes"
	switch {
	case lastDrop != "":
		why = "releases found, but " + lastDrop
	case searchErr != "":
		why = "search: " + searchErr
	}
	if libWhy != "" {
		why = libWhy + "; " + why
	}
	return "", why
}

// liveWords mark a live recording in a title.
var liveWords = []string{"live", "unplugged", "concert", "bootleg", "концерт"}

// otherWords mark the versions of a song other than the one released, a
// live one among them: not wanted unless the song names them itself. A
// remaster or a reissue is as good as the original.
var otherWords = append([]string{"acoustic", "instrumental", "remix", "rmx", "demo", "karaoke", "rehearsal", "acapella", "unreleased"}, liveWords...)

// words are a title's words, lowered.
func words(title string) []string {
	return strings.FieldsFunc(strings.ToLower(title), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// isLive tells a title names a live recording: "Rain (Live)", "Live at
// the Harbor"; not "Alive".
func isLive(title string) bool {
	return slices.ContainsFunc(words(title), func(w string) bool { return slices.Contains(liveWords, w) })
}

// folder is the name of the folder a file of a release is in, "" for one
// at its root.
func folder(p string) string {
	d := path.Dir(strings.ReplaceAll(p, "\\", "/"))
	if d == "." || d == "/" {
		return ""
	}
	return path.Base(d)
}

// albumsToSearch drops the live albums, unless the song itself is a live
// one. Compilations stay: few indexes carry them, but the artist's own
// releases are asked for after them anyway. For a studio version only its
// albums, EPs and singles stay.
func albumsToSearch(albums []library.SongAlbum, w songWant) []library.SongAlbum {
	return slices.DeleteFunc(slices.Clone(albums), func(a library.SongAlbum) bool {
		if w.studio {
			return !studioKind(a.Kind) || !w.versionIs(a.Title)
		}
		return !w.live && (a.Kind == "live" || isLive(a.Title))
	})
}

// studioKind tells a kind of album holds the songs as released: an album,
// an EP, a single; one from a library that tells no kind too.
func studioKind(kind string) bool {
	return kind == "" || kind == "album" || kind == "ep" || kind == "single"
}

// songWant is a song reduced for matching: the key of its title and the
// keys of its artist, in full and the first of several. Live is set when
// the song itself names a live recording; else those are not taken.
type songWant struct {
	title   string
	artists []string
	live    bool
	// own are the words of the song's title and album: a version they
	// name is the one wanted.
	own []string
	// studio takes no compilation, and a track of one of albums, the keys
	// of the song's albums, EPs and singles, first.
	studio bool
	albums []string
	// not is a release not to take the song from: the one being replaced.
	not string
	// album is the album the list names: a track of it is taken first.
	album string
}

// wantOf is the song wanted for a track of a list.
func wantOf(tr playlistimport.Track) songWant {
	return songWant{
		title:   playlistimport.Key(playlistimport.Base(tr.Title)),
		artists: artistKeys(tr.Artist),
		live:    isLive(tr.Title) || isLive(tr.Album),
		own:     append(words(tr.Title), words(tr.Album)...),
		album:   tr.Album,
	}
}

// versionIs tells the texts (a title, an album, a folder) name no version
// of the song but the one wanted.
func (w songWant) versionIs(texts ...string) bool {
	for _, t := range texts {
		for _, word := range words(t) {
			if !slices.Contains(otherWords, word) || slices.Contains(w.own, word) {
				continue
			}
			if !w.live || !slices.Contains(liveWords, word) {
				return false
			}
		}
	}
	return true
}

// compWords mark a compilation in the name of an album.
var compWords = []string{"compilation", "best", "greatest", "hits", "collection", "anthology", "essential", "retrospective"}

// studioIs tells the texts (an album, a folder, the library's type of the
// album) name no compilation, unless the song names it.
func (w songWant) studioIs(texts ...string) bool {
	for _, t := range texts {
		for _, word := range words(t) {
			if slices.Contains(compWords, word) && !slices.Contains(w.own, word) {
				return false
			}
		}
	}
	return true
}

// onAlbum tells one of the texts (a track's album, its folder, the
// release's name) holds the key of one of the albums a studio version may
// be on.
func (w songWant) onAlbum(texts ...string) bool {
	for _, t := range texts {
		k := playlistimport.Key(t)
		for _, a := range w.albums {
			if a != "" && strings.Contains(k, a) {
				return true
			}
		}
	}
	return false
}

// studioAlbums keeps for a studio version the keys of the song's albums
// it may be on.
func (w *songWant) studioAlbums(albums []library.SongAlbum) {
	w.albums = nil
	for _, a := range albumsToSearch(albums, *w) {
		if k := playlistimport.Key(playlistimport.Base(a.Title)); k != "" && !slices.Contains(w.albums, k) {
			w.albums = append(w.albums, k)
		}
	}
}

func artistKeys(artist string) []string {
	var keys []string
	for _, a := range append([]string{artist}, playlistimport.Artists(artist)...) {
		if k := playlistimport.Key(a); k != "" && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

// artistIs tells an artist's name is one wanted: one holds the other.
// Without a wanted artist any will do.
func (w songWant) artistIs(name string) bool {
	if len(w.artists) == 0 {
		return true
	}
	k := playlistimport.Key(name)
	if k == "" {
		return false
	}
	for _, a := range w.artists {
		if strings.Contains(k, a) || strings.Contains(a, k) {
			return true
		}
	}
	return false
}

// titleIs tells a title is the one wanted, without its notes. A title
// from a file named "NN - Artist - Title" is taken by any of its parts.
// A live recording is not the song wanted, unless a live one is.
func (w songWant) titleIs(title string) bool {
	if !w.versionIs(title) {
		return false
	}
	if playlistimport.Key(playlistimport.Base(title)) == w.title {
		return true
	}
	for part := range strings.SplitSeq(title, " - ") {
		if playlistimport.Key(playlistimport.Base(part)) == w.title {
			return true
		}
	}
	return false
}

// savedMatch is the ID of a saved track that is the song, if one is.
func (s *Service) savedMatch(w songWant) string {
	s.saved.mu.Lock()
	defer s.saved.mu.Unlock()
	for _, t := range s.saved.tracks {
		if t.State == domain.TrackFailed || t.InfoHash == w.not || !w.titleIs(t.Title) || !w.artistIs(t.Artist) ||
			!w.versionIs(t.Album, folder(t.Path)) || w.studio && !w.studioIs(t.Album, folder(t.Path)) {
			continue
		}
		return t.ID
	}
	return ""
}

// cachedMatch is a track of a ready release that is the song, if one is.
func (s *Service) cachedMatch(w songWant) (string, domain.Track, bool) {
	for _, r := range s.Releases() {
		if r.State != domain.StateReady {
			continue
		}
		if i := trackOf(r, w, ""); i >= 0 {
			return r.InfoHash, r.Tracks[i], true
		}
	}
	return "", domain.Track{}, false
}

// trackOf is the index of the release's track that is the song, -1 if
// none: the same title and the same artist. Only the track's tag can say
// the artist is another one. Without a tag (they are read after the
// release is ready, and after a restart), the release's name, the file's
// path, the hint or the album the library found must hold the artist; a
// wrong guess among them is no veto, since a release named "Album" alone
// gets the library's guess of an artist. The hint is what the index
// called the release: often "Artist - Album" where the torrent itself is
// named "Album".
//
// A track of a live album, or in a folder named as one, is not the song,
// unless a live one is wanted. A studio version is not one of a
// compilation; one of the song's albums is taken first, then any: the
// library knows few of them. A track of the album the list names is
// taken before the others: a discography holds a song on several.
func trackOf(r domain.Release, w songWant, hint string) int {
	if r.InfoHash == w.not {
		return -1
	}
	if w.album != "" {
		if i := w.trackIn(r, hint, w.studio, true); i >= 0 {
			return i
		}
	}
	if w.studio {
		if i := w.trackIn(r, hint, true, false); i >= 0 {
			return i
		}
	}
	return w.trackIn(r, hint, false, false)
}

// trackIn is trackOf, of the song's albums alone with onAlbum, of the
// list's album alone with listed.
func (w songWant) trackIn(r domain.Release, hint string, onAlbum, listed bool) int {
	for i, t := range r.Tracks {
		al := releaseAlbum(r, i)
		// A file at the root is in the folder of the release's name.
		dir := cmp.Or(folder(t.Path), r.Name)
		if !w.titleIs(t.Title) || !w.versionIs(t.Album, dir, al.Type) {
			continue
		}
		if listed && !albumLike(w.album, t.Album) && !albumLike(w.album, dir) && !albumLike(w.album, al.Title) {
			continue
		}
		if w.studio && (!w.studioIs(t.Album, dir, al.Type) || onAlbum && !w.onAlbum(t.Album, dir, al.Title, r.Name, hint)) {
			continue
		}
		if t.Artist != "" {
			if w.artistIs(t.Artist) {
				return i
			}
			continue
		}
		if len(w.artists) == 0 {
			return i
		}
		k := playlistimport.Key(r.Name + " " + t.Path + " " + hint + " " + al.Artist)
		for _, a := range w.artists {
			if strings.Contains(k, a) {
				return i
			}
		}
	}
	return -1
}

// releaseAlbum is the album the library found a track on, none when it
// found none.
func releaseAlbum(r domain.Release, i int) domain.Album {
	for _, a := range r.Albums {
		if slices.Contains(a.Tracks, i) {
			return a
		}
	}
	return domain.Album{}
}

// addSavedToList puts a track already saved into a playlist.
func (s *Service) addSavedToList(list, id string) error {
	s.saved.mu.Lock()
	defer s.saved.mu.Unlock()
	li := s.list(list)
	if li < 0 {
		return domain.ErrNotFound
	}
	if !slices.Contains(s.saved.lists[li].Tracks, id) {
		s.saved.lists[li].Tracks = append(s.saved.lists[li].Tracks, id)
		s.persistSaved()
	}
	return nil
}

// findSong asks the library for the song: by its artist and title, then
// by its first artist of several, then by the title alone when the file
// names no artist.
func (s *Service) findSong(ctx context.Context, tr playlistimport.Track, w songWant) (library.Song, string) {
	title := playlistimport.Base(tr.Title)
	queries := []string{strings.TrimSpace(tr.Artist + " " + title)}
	if first := playlistimport.Artists(tr.Artist)[0]; first != "" && first != tr.Artist {
		queries = append(queries, first+" "+title)
	}
	var lastErr error
	for _, q := range queries {
		songs, err := s.opts.Songs.FindSongs(ctx, q)
		if err != nil {
			lastErr = err
			continue
		}
		for _, song := range songs {
			if w.titleIs(song.Title) && w.artistIs(song.Artist) {
				return song, ""
			}
		}
	}
	if lastErr != nil {
		return library.Song{}, "library: " + lastErr.Error()
	}
	return library.Song{}, "the library does not know the song"
}

// orderAlbums puts the album the file names first, then the rest as the
// library orders them: studio albums first, the earliest first.
func orderAlbums(albums []library.SongAlbum, named string) []library.SongAlbum {
	out := slices.Clone(albums)
	if k := playlistimport.Key(playlistimport.Base(named)); k != "" {
		slices.SortStableFunc(out, func(a, b library.SongAlbum) int {
			ak, bk := playlistimport.Key(playlistimport.Base(a.Title)) == k, playlistimport.Key(playlistimport.Base(b.Title)) == k
			if ak == bk {
				return 0
			}
			if ak {
				return -1
			}
			return 1
		})
	}
	return out
}

// releaseOrder is the releases worth trying, the best first: with
// seeders, not live recordings unless live is set, CD quality preferred,
// discographies first: the surest to have the song.
func releaseOrder(rs []search.Result, live bool) []search.Result {
	rs = search.Order(slices.Clone(rs), search.PreferCD)
	rs = slices.DeleteFunc(rs, func(r search.Result) bool { return r.Seeders == 0 || !live && isLive(r.Title) })
	slices.SortStableFunc(rs, func(a, b search.Result) int {
		if a.Discography == b.Discography {
			return 0
		}
		if a.Discography {
			return -1
		}
		return 1
	})
	return rs
}

// tryReleases adds up to importReleases of the releases not tried yet, all
// at once, and puts the song's track of the first ready with it into the
// playlist; the ID of the track put in when it did, else why not (""
// when there was nothing to try). The others, and one found without the song, are deleted again
// unless they were in the cache before. At once, as most of them never
// bring their metadata: one wait for an album, not one for each.
func (s *Service) tryReleases(ctx context.Context, list string, rs []search.Result, w songWant, tried map[string]bool) (string, string) {
	var pick []search.Result
	for _, r := range rs {
		if len(pick) == importReleases {
			break
		}
		if !tried[r.InfoHash] {
			tried[r.InfoHash] = true
			pick = append(pick, r)
		}
	}
	if len(pick) == 0 {
		return "", ""
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := make(chan candidate, len(pick))
	for _, r := range pick {
		go func() {
			c := s.readyRelease(ctx, r, w)
			s.catalogTried(r, c, w.artists, ctx.Err() != nil)
			ch <- c
		}()
	}
	var chosen *candidate
	var why string
	for range pick {
		c := <-ch
		if chosen == nil && c.track >= 0 {
			chosen = &c
			cancel() // the rest need not come in
			continue
		}
		if chosen == nil {
			slog.Info("import: release passed over", "torrent", c.hash, "title", c.title, "why", c.why)
			// The most telling: a release that had no song over ones that
			// never came in.
			if why != "the song is not in them" {
				why = c.why
			}
		}
		switch {
		case !c.had:
			s.dropTried(c.hash)
		case !c.queued:
			// Out of the queue before the try, out again.
			s.unqueueTried(c.hash)
		}
	}
	if chosen == nil {
		return "", why
	}
	t := chosen.rel.Tracks[chosen.track]
	st, err := s.AddTrack(list, chosen.rel.InfoHash, t.FileIndex, t.Number)
	if err != nil {
		if !chosen.had {
			s.dropTried(chosen.hash)
		}
		return "", "add track: " + err.Error()
	}
	// The song is copied out; the release itself is not for listening to
	// whole. Out of the queue it seeds by the general rules and gives way
	// when the cache is full, and nothing is fetched of it in advance.
	if !chosen.queued {
		s.unqueueTried(chosen.hash)
	}
	return st.ID, ""
}

// dropTried deletes a release added to try it for a song: it was not
// there before.
func (s *Service) dropTried(hash string) {
	if err := s.Delete(hash); err != nil && !errors.Is(err, domain.ErrNotFound) {
		slog.Warn("import: delete a release tried", "torrent", hash, "err", err)
	}
}

// unqueueTried takes a release tried for a song out of the queue again.
func (s *Service) unqueueTried(hash string) {
	if err := s.Remove(hash); err != nil && !errors.Is(err, domain.ErrNotFound) {
		slog.Warn("import: release tried out of the queue", "torrent", hash, "err", err)
	}
}

// candidate is a release tried for a song: ready with the song's track,
// or why not.
type candidate struct {
	hash, title string
	had         bool // in the cache before the try: not ours to delete
	queued      bool // in the queue before the try: not ours to take out
	rel         domain.Release
	track       int // index in rel.Tracks; -1 without
	why         string
}

// readyRelease adds a release and waits for its metadata, importMetaWait
// at most, and looks the song up in it.
func (s *Service) readyRelease(ctx context.Context, r search.Result, w songWant) candidate {
	c := candidate{hash: r.InfoHash, title: r.Title, track: -1}
	before, had := s.Release(r.InfoHash)
	c.had, c.queued = had, had && before.Queued
	src, err := s.sourceOf(r)
	if err != nil {
		c.why = err.Error()
		return c
	}
	actx, cancel := context.WithTimeout(ctx, importMetaWait)
	rel, err := s.Add(actx, src)
	cancel()
	switch {
	case err != nil:
		c.why = err.Error()
	case rel.State != domain.StateReady:
		c.why = "none brought its metadata in time"
	default:
		c.rel = rel
		if c.track = trackOf(rel, w, r.Title); c.track < 0 {
			c.why = "the song is not in them"
		}
	}
	return c
}

// sourceOf is what a release is added from: its .torrent when one is
// kept, which needs no wait for the metadata, else its magnet.
func (s *Service) sourceOf(r search.Result) (domain.Source, error) {
	if s.opts.Store != nil {
		if data, err := s.opts.Store.Torrent(r.InfoHash); err == nil {
			if src, err := domain.TorrentSource(data); err == nil {
				return src, nil
			}
		}
	}
	magnet := r.Magnet
	if magnet == "" {
		magnet = search.Magnet(r.InfoHash, r.Title)
	}
	return domain.MagnetSource(magnet)
}

// unqueueImported takes out of the queue the releases imports of earlier
// versions left in it: added while an import ran, never played, not to be
// saved whole, with a song saved out of them. Out of the queue they seed by
// the general rules and give way when the cache is full.
func (s *Service) unqueueImported(jobs []store.Import) {
	type span struct{ from, to time.Time }
	var spans []span
	for _, j := range jobs {
		if j.Started.IsZero() {
			continue
		}
		to := j.Finished
		if to.IsZero() {
			to = s.opts.Now()
		}
		spans = append(spans, span{j.Started, to})
	}
	if len(spans) == 0 {
		return
	}
	saved := map[string]bool{}
	s.saved.mu.Lock()
	for _, t := range s.saved.tracks {
		saved[t.InfoHash] = true
	}
	s.saved.mu.Unlock()
	var out []string
	s.mu.Lock()
	for _, r := range s.queue.Releases() {
		if !r.Queued || r.Save || !r.PlayedAt.IsZero() || !saved[r.InfoHash] {
			continue
		}
		if slices.ContainsFunc(spans, func(sp span) bool { return !r.AddedAt.Before(sp.from) && !r.AddedAt.After(sp.to) }) {
			out = append(out, r.InfoHash)
		}
	}
	s.mu.Unlock()
	for _, h := range out {
		s.unqueueTried(h)
	}
	if len(out) > 0 {
		slog.Info("releases of imports taken out of the queue", "releases", len(out))
	}
}

// sameSong tells two songs of lists are one: the same artist and title.
func sameSong(a, b playlistimport.Track) bool {
	return playlistimport.Key(a.Artist) == playlistimport.Key(b.Artist) &&
		playlistimport.Key(playlistimport.Base(a.Title)) == playlistimport.Key(playlistimport.Base(b.Title))
}

// joinStored puts the songs of a stored import under way into an earlier
// one under way into the same playlist, the songs it has not got; it tells
// whether there was one. Older versions started a job more with each
// import again.
func joinStored(jobs []*importJob, job *importJob) bool {
	i := slices.IndexFunc(jobs, func(j *importJob) bool {
		return j.Playlist == job.Playlist && j.Replace == job.Replace &&
			(j.State == playlistimport.JobWaiting || j.State == playlistimport.JobRunning)
	})
	if i < 0 {
		return false
	}
	into := jobs[i]
	for _, tr := range job.tracks[min(job.Done, len(job.tracks)):] {
		if !slices.ContainsFunc(into.tracks, func(have playlistimport.Track) bool { return sameSong(have, tr) }) {
			into.tracks = append(into.tracks, tr)
		}
	}
	into.Total = len(into.tracks)
	return true
}

// albumLike tells two names of an album are one: the words of the shorter,
// numbers aside, are all in the longer. "2001 - Racers" is "Racers. Songs
// in a Style"; a year or a disc number in a folder's name does not count.
func albumLike(a, b string) bool {
	wa, wb := nameWords(a), nameWords(b)
	if len(wa) == 0 || len(wb) == 0 {
		return false
	}
	if len(wa) > len(wb) {
		wa, wb = wb, wa
	}
	for _, w := range wa {
		if !slices.Contains(wb, w) {
			return false
		}
	}
	return true
}

// nameWords are the words of a name, lowered, without those of digits
// alone.
func nameWords(name string) []string {
	return slices.DeleteFunc(words(name), func(w string) bool {
		return strings.TrimFunc(w, unicode.IsDigit) == ""
	})
}
