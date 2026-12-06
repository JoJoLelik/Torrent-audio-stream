// Package server ties the queue, the torrent engine, the scheduler, the seed
// policy and the state store together. It is the backend the HTTP API talks to.
package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"torrent-audio-stream/internal/catalog"
	"torrent-audio-stream/internal/cue"
	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine"
	"torrent-audio-stream/internal/library"
	"torrent-audio-stream/internal/meta"
	"torrent-audio-stream/internal/scheduler"
	"torrent-audio-stream/internal/search"
	"torrent-audio-stream/internal/seedpolicy"
	"torrent-audio-stream/internal/store"
)

type Options struct {
	Store *store.Store // nil: nothing survives a restart
	// Restored is set at the start that put a backup in place: the saved
	// songs whose files are not there are saved again, from their
	// releases added back.
	Restored bool
	// Catalog keeps the releases found and added, for the import to look
	// a song up among them first; nil: none is kept, and a release's
	// .torrent goes with it.
	Catalog    *catalog.Catalog
	Policy     seedpolicy.Policy
	CacheLimit int64 // bytes on disk for all releases, 0 = no limit

	// Interval between housekeeping runs: seed counters, eviction, saving
	// state. 0 means 30 s; negative disables the timer (tests call Housekeep).
	Interval time.Duration
	Now      func() time.Time

	// HeadBudget is how much a release may download up front to read the
	// headers of its FLAC files: a piece per file. 0 means 64 MiB or 2% of
	// the release, whichever is larger; negative never fetches, and headers
	// are read only as tracks are downloaded for playback.
	HeadBudget int64

	// SavedDir is where saved releases are copied. Empty: saving is off.
	SavedDir string

	// Library looks albums up online; nil: never.
	Library *library.Client
	// Search and Songs find releases and songs for the import of
	// playlists; without both, Import is off.
	Search Searcher
	Songs  SongFinder
	// SaveTags adds to the copy of a saved release what Library knows:
	// tags and a cover in its FLAC files, the words as .lrc files, a
	// cover.jpg. Without it the copy is the torrent's files byte for byte.
	SaveTags bool
}

type Service struct {
	eng   *engine.Engine
	sched *scheduler.Scheduler
	opts  Options

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu       sync.Mutex
	queue    domain.Queue
	resolved map[string]chan struct{} // closed when a release leaves StateMetadata
	magnets  map[string]string        // source of releases still without metadata
	session  map[string]counters      // engine counters already added to Release.Seed
	rests    map[string]*restState    // see rest
	// stats are the engine's statuses as collect last saw them, for the
	// readers of the list: one pass over the engine serves a whole poll.
	stats       map[string]domain.TransferStats
	collectedAt time.Time // real time, see collect
	prunedAt    time.Time // of the kept .torrent files, under mu

	saveMu sync.Mutex // serialises writes of the state file

	parts parts // tracks cut from FLAC album images
	saved saved // saved tracks and playlists
	fix   fixer // the fixing of saved songs
	heads heads // durations and tags from FLAC headers

	copying map[string]bool // releases being copied to SavedDir, under mu

	albums albums // what the online library knows of the albums

	play playback // player reads waiting for data hold back header reads

	listen listening // what the player plays now

	recommend recommendations // the last ones found, for the same artists

	imports imports // playlists being imported
}

// counters are a torrent's session payload counters as last seen.
type counters struct{ down, up int64 }

// seedConns is how many peers a release out of the queue keeps: it only
// seeds, and whoever wants it comes by themselves.
const seedConns = 8

// setMaxConns is engine.SetMaxConns; a release deleted meanwhile is no
// matter.
func (s *Service) setMaxConns(hash string, n int) {
	if _, err := s.eng.SetMaxConns(hash, n); err != nil && !errors.Is(err, engine.ErrUnknownTorrent) {
		slog.Warn("max conns", "torrent", hash, "err", err)
	}
}

func NewService(eng *engine.Engine, sched *scheduler.Scheduler, opts Options) *Service {
	if opts.Interval == 0 {
		opts.Interval = 30 * time.Second
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		eng:      eng,
		sched:    sched,
		opts:     opts,
		ctx:      ctx,
		cancel:   cancel,
		resolved: map[string]chan struct{}{},
		magnets:  map[string]string{},
		session:  map[string]counters{},
		rests:    map[string]*restState{},
		stats:    map[string]domain.TransferStats{},
		copying:  map[string]bool{},
		albums: albums{
			found:  map[string]map[string]*domain.Album{},
			failed: map[string]time.Time{},
			todo:   make(chan string, 1024),
			queued: map[string]bool{},
		},
	}
	if opts.Library != nil {
		s.wg.Add(1)
		go s.albumLoop()
	}
	if opts.Interval > 0 {
		s.wg.Add(1)
		go s.loop()
	}
	s.wg.Add(1)
	go s.watchFocus()
	return s
}

func (s *Service) loop() {
	defer s.wg.Done()
	tick := time.NewTicker(s.opts.Interval)
	defer tick.Stop()
	// Headers are cheap to look for and show up in the playlist as soon as
	// a track's start arrives, so they are looked for more often; so are
	// releases to be saved that have just been completed.
	headTick := time.NewTicker(min(s.opts.Interval, headInterval))
	defer headTick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
			s.Housekeep()
		case <-headTick.C:
			s.ScanHeads()
			s.copySaved()
		}
	}
}

// Close stops background work and saves the state one last time. The engine
// is closed by its owner, after this.
func (s *Service) Close() {
	s.cancel()
	s.wg.Wait()
	s.collect(s.opts.Now())
	s.persist()
}

// Restore brings back the releases saved by a previous run, in their order,
// with their seed counters. A release comes back from its stored .torrent; one
// that never got metadata comes back from its magnet.
func (s *Service) Restore() error {
	if s.opts.Store == nil {
		return nil
	}
	s.restoreSaved()
	defer s.restoreImports()
	recs, err := s.opts.Store.Load()
	if err != nil {
		return err
	}
	for _, rec := range recs {
		src, err := s.storedSource(rec)
		if err != nil {
			slog.Warn("restore: skipped", "torrent", rec.InfoHash, "name", rec.Name, "err", err)
			continue
		}
		add := s.eng.Add
		if s.opts.Policy.Verdict(domain.Release{AddedAt: rec.AddedAt, Seed: rec.Seed}, s.opts.Now()).Done() {
			// It owes no upload: it rests until something needs it, see rest.
			add = s.eng.AddResting
		}
		hash, err := add(src)
		if err != nil {
			slog.Warn("restore: skipped", "torrent", rec.InfoHash, "name", rec.Name, "err", err)
			continue
		}
		s.mu.Lock()
		if _, known := s.resolved[hash]; !known {
			s.track(&domain.Release{
				InfoHash: hash,
				Name:     rec.Name,
				State:    domain.StateMetadata,
				Queued:   rec.Queued,
				AddedAt:  rec.AddedAt,
				PlayedAt: rec.PlayedAt,
				Seed:     rec.Seed,
				Save:     rec.Save,
				SavedTo:  rec.SavedTo,
			}, src)
		}
		s.mu.Unlock()
	}
	slog.Info("state restored", "releases", len(recs))
	if s.opts.Restored {
		s.saveMissing()
	}
	return nil
}

// saveMissing saves again the saved songs whose files are not in the
// saved folder, after a backup is put in place: their releases, gone from
// the cache, are added back out of the queue, from their .torrent when
// one is kept.
func (s *Service) saveMissing() {
	if s.opts.SavedDir == "" {
		return
	}
	var hashes []string
	n := 0
	s.saved.mu.Lock()
	for i, t := range s.saved.tracks {
		if t.State != domain.TrackSaved || t.Path != "" && exists(filepath.Join(s.opts.SavedDir, filepath.FromSlash(t.Path))) {
			continue
		}
		s.saved.tracks[i].State, s.saved.tracks[i].Error = domain.TrackSaving, ""
		n++
		if !slices.Contains(hashes, t.InfoHash) {
			hashes = append(hashes, t.InfoHash)
		}
	}
	if n > 0 {
		s.persistSaved()
	}
	s.saved.mu.Unlock()
	added := 0
	for _, h := range hashes {
		s.mu.Lock()
		_, known := s.resolved[h]
		s.mu.Unlock()
		if known {
			continue
		}
		src, err := s.storedSource(store.Record{InfoHash: h, Magnet: search.Magnet(h, "")})
		if err != nil {
			slog.Warn("restore: release of saved songs", "torrent", h, "err", err)
			continue
		}
		hash, err := s.eng.Add(src)
		if err != nil {
			slog.Warn("restore: release of saved songs", "torrent", h, "err", err)
			continue
		}
		s.mu.Lock()
		if _, known := s.resolved[hash]; !known {
			s.track(&domain.Release{InfoHash: hash, State: domain.StateMetadata, AddedAt: s.opts.Now()}, src)
			added++
		}
		s.mu.Unlock()
	}
	slog.Info("restore: saved songs to save again", "songs", n, "releases", len(hashes), "added", added)
}

func (s *Service) storedSource(rec store.Record) (domain.Source, error) {
	data, err := s.opts.Store.Torrent(rec.InfoHash)
	switch {
	case err == nil:
		return domain.TorrentSource(data)
	case errors.Is(err, os.ErrNotExist) && rec.Magnet != "":
		return domain.MagnetSource(rec.Magnet)
	default:
		return domain.Source{}, fmt.Errorf("no stored torrent and no magnet: %w", err)
	}
}

// track registers a release and starts resolving its metadata. Caller holds mu.
func (s *Service) track(r *domain.Release, src domain.Source) {
	done := make(chan struct{})
	s.resolved[r.InfoHash] = done
	if src.Kind == domain.SourceMagnet {
		s.magnets[r.InfoHash] = src.Magnet
	}
	s.queue.Add(r)
	s.wg.Add(1)
	go s.resolve(r.InfoHash, done)
}

// Add puts a source at the end of the queue and waits, up to ctx, for its
// metadata. A release still waiting for metadata is returned in StateMetadata
// and keeps resolving in the background. Adding a release that is already
// known and was taken out of the queue puts it back at the end.
func (s *Service) Add(ctx context.Context, src domain.Source) (domain.Release, error) {
	hash, err := s.eng.Add(src)
	if err != nil {
		return domain.Release{}, err
	}

	s.mu.Lock()
	done, known := s.resolved[hash]
	requeued := false
	if !known {
		s.track(&domain.Release{InfoHash: hash, State: domain.StateMetadata, Queued: true, AddedAt: s.opts.Now()}, src)
		done = s.resolved[hash]
		slog.Info("release added", "torrent", hash, "source", src.Kind)
	} else if r := s.queue.Get(hash); r != nil && !r.Queued {
		r.Queued = true
		s.queue.Remove(hash)
		s.queue.Add(r)
		requeued = r.State == domain.StateReady
		if r.Saving() {
			s.sched.Keep(hash, true)
		}
		slog.Info("release queued again", "torrent", hash)
	}
	s.mu.Unlock()
	if requeued {
		s.setMaxConns(hash, 0)
		s.reschedule()
	}
	s.persist()

	select {
	case <-done:
	case <-ctx.Done():
	}
	r, ok := s.Release(hash)
	if !ok {
		return domain.Release{}, domain.ErrNotFound
	}
	return r, nil
}

func (s *Service) resolve(hash string, done chan struct{}) {
	defer s.wg.Done()
	defer close(done)

	if err := s.eng.WaitInfo(s.ctx, hash); err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, engine.ErrUnknownTorrent) {
			s.fail(hash, err)
		}
		return
	}
	name := s.eng.Name(hash)
	files, err := s.eng.Files(hash)
	if err != nil {
		s.fail(hash, err)
		return
	}
	tracks := meta.BuildTracks(hash, name, files)

	s.mu.Lock()
	r := s.queue.Get(hash)
	if r == nil { // deleted while resolving
		s.mu.Unlock()
		return
	}
	r.Name = name
	if len(tracks) == 0 {
		r.State = domain.StateFailed
		r.Error = "no audio files in the torrent"
		s.mu.Unlock()
		s.eng.Drop(hash)
		slog.Warn("release has no audio", "torrent", hash, "name", name)
		s.persist()
		return
	}
	r.Tracks = tracks
	r.State = domain.StateReady
	r.Rev++
	queued, saving := r.Queued, r.Saving()
	delete(s.magnets, hash)
	s.mu.Unlock()

	if s.opts.Store != nil {
		if mi, err := s.eng.MetaInfo(hash); err != nil {
			slog.Warn("metainfo", "torrent", hash, "err", err)
		} else if err := s.opts.Store.SaveTorrent(hash, mi); err != nil {
			slog.Warn("save torrent", "torrent", hash, "err", err)
		}
	}
	slog.Info("release ready", "torrent", hash, "name", name, "tracks", len(tracks), "queued", queued)
	// Two of its pieces under way from the start: its headers are read
	// now, and its tracks are likely played next.
	s.eng.Narrow(hash)
	if cues := cueFiles(files, tracks); len(cues) > 0 {
		// In path order, which is roughly play order: the first albums split first.
		slices.SortFunc(cues, func(a, b domain.FileInfo) int { return strings.Compare(a.Path, b.Path) })
		s.wg.Add(1)
		go s.loadCues(hash, cues)
	}
	if queued {
		s.wg.Add(1)
		go s.fetchHeads(hash)
		s.reschedule()
	} else {
		if err := s.eng.StopDownload(hash); err != nil {
			slog.Warn("stop download", "torrent", hash, "err", err)
		}
		s.setMaxConns(hash, seedConns)
	}
	if saving {
		s.downloadToSave(hash)
	}
	s.lookupAlbums(hash)
	if s.opts.Library == nil {
		// Without the library's albums, at once: the catalog and the
		// songs the imports did not find.
		s.wg.Go(func() { s.catalogRelease(hash) })
	}
	s.persist()
}

// maxCueSize bounds what is read as a sheet; real ones are a few kilobytes.
const maxCueSize = 1 << 20

// cueFiles returns the sheets that sit next to audio files.
func cueFiles(files []domain.FileInfo, tracks []domain.Track) []domain.FileInfo {
	dirs := map[string]bool{}
	for _, t := range tracks {
		dirs[path.Dir(t.Path)] = true
	}
	var out []domain.FileInfo
	for _, f := range files {
		if meta.IsCue(f.Path) && f.Length <= maxCueSize && dirs[path.Dir(f.Path)] {
			out = append(out, f)
		}
	}
	return out
}

// loadCues downloads and reads a release's sheets and splits the album
// images they describe into tracks. The release is playable before this
// finishes, its images as single tracks. A sheet is a few kilobytes, but it
// arrives only with its whole piece, and in a discography every sheet sits in
// a different one, so they are read several at a time.
func (s *Service) loadCues(hash string, cues []domain.FileInfo) {
	defer s.wg.Done()
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Minute)
	defer cancel()
	start := time.Now()

	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		split  int
		failed int
		next   = make(chan domain.FileInfo)
	)
	for range min(len(cues), cueWorkers) {
		wg.Go(func() {
			for f := range next {
				n, err := s.applyCue(ctx, hash, f)
				if errors.Is(err, engine.ErrRested) {
					cancel() // stalled; read again when it is played
				}
				mu.Lock()
				split += n
				if err != nil {
					failed++
					if ctx.Err() == nil {
						slog.Warn("cue", "torrent", hash, "file", f.Path, "err", err)
					}
				}
				mu.Unlock()
			}
		})
	}
	for _, f := range cues {
		next <- f
	}
	close(next)
	wg.Wait()

	if split > 0 {
		s.mu.Lock()
		total := 0
		if r := s.queue.Get(hash); r != nil {
			total = len(r.Tracks)
		}
		s.mu.Unlock()
		slog.Info("album images split by cue", "torrent", hash, "images", split, "tracks", total,
			"sheets", len(cues), "failed", failed, "took", time.Since(start).Round(time.Second))
		s.reschedule()
		// The first album is the likeliest to be played first.
		s.mu.Lock()
		var first *domain.Track
		if r := s.queue.Get(hash); r != nil && len(r.Tracks) > 0 && r.Tracks[0].IsPart() {
			first = &r.Tracks[0]
		}
		s.mu.Unlock()
		if first != nil {
			s.precut(hash, first.FileIndex, 0)
		}
		s.catalogRelease(hash)
	}
}

// cueWorkers is how many sheets are downloaded at once.
const cueWorkers = 16

func (s *Service) applyCue(ctx context.Context, hash string, f domain.FileInfo) (int, error) {
	var data []byte
	var err error
	for s.waitCalm(ctx, domain.TrackRef{}) {
		rctx, done := s.headContext(ctx, domain.TrackRef{})
		data, err = s.readFile(rctx, hash, f.Index)
		if !done() || err == nil {
			break
		}
		// The player needs the bandwidth; read this one later.
	}
	if data == nil && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return 0, err
	}
	sh, err := cue.Parse(data)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.queue.Get(hash)
	if r == nil {
		return 0, nil
	}
	var n int
	r.Tracks, n = meta.ApplyCue(r.Tracks, f.Path, sh)
	s.applyHeads(r) // the parts of an image learn its duration
	r.Rev++
	return n, nil
}

func (s *Service) readFile(ctx context.Context, hash string, idx int) ([]byte, error) {
	// On disk already, it is read without waking a resting release.
	if b, ok := s.eng.Head(hash, idx, maxCueSize); ok {
		return b, nil
	}
	rc, size, err := s.eng.Open(ctx, hash, idx)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, min(size, maxCueSize)))
}

func (s *Service) fail(hash string, err error) {
	s.mu.Lock()
	if r := s.queue.Get(hash); r != nil {
		r.State = domain.StateFailed
		r.Error = err.Error()
	}
	s.mu.Unlock()
	slog.Warn("release failed", "torrent", hash, "err", err)
}

func (s *Service) reschedule() {
	s.mu.Lock()
	tracks := s.queue.Tracks()
	s.mu.Unlock()
	s.sched.Apply(tracks, s.trackStart)
}

// Remove takes a release out of the queue. Nothing more is downloaded for it,
// but it stays on disk and keeps seeding until the cache evicts it. A failed
// release has nothing to seed and is deleted.
func (s *Service) Remove(hash string) error {
	s.mu.Lock()
	r := s.queue.Get(hash)
	if r == nil {
		s.mu.Unlock()
		return domain.ErrNotFound
	}
	if r.State == domain.StateFailed {
		s.mu.Unlock()
		return s.Delete(hash)
	}
	r.Queued = false
	ready := r.State == domain.StateReady
	saving := r.Saving()
	s.mu.Unlock()

	s.sched.Forget(hash)
	if ready && !saving {
		if err := s.eng.StopDownload(hash); err != nil {
			slog.Warn("stop download", "torrent", hash, "err", err)
		}
	}
	s.setMaxConns(hash, seedConns)
	s.reschedule()
	s.persist()
	slog.Info("release out of the queue, seeding", "torrent", hash)
	return nil
}

// Delete forgets a release and deletes its files now, whatever the ratio.
func (s *Service) Delete(hash string) error {
	s.mu.Lock()
	r := s.queue.Get(hash)
	if r == nil {
		s.mu.Unlock()
		return domain.ErrNotFound
	}
	name := r.Name
	s.queue.Remove(hash)
	delete(s.resolved, hash)
	delete(s.magnets, hash)
	delete(s.session, hash)
	delete(s.rests, hash)
	s.mu.Unlock()

	s.sched.Forget(hash)
	s.sched.Keep(hash, false)
	s.forgetParts(hash)
	s.forgetHeads(hash)
	s.forgetAlbums(hash)
	err := s.eng.Delete(hash)
	if s.opts.Store != nil && s.opts.Catalog == nil {
		err = errors.Join(err, s.opts.Store.DeleteTorrent(hash))
	}
	s.reschedule()
	s.persist()
	if err != nil {
		slog.Warn("release deleted with errors", "torrent", hash, "name", name, "err", err)
	} else {
		slog.Info("release deleted", "torrent", hash, "name", name)
	}
	return err
}

// Releases returns every known release in queue order, with seed counters
// brought up to date.
func (s *Service) Releases() []domain.Release {
	s.recollect(s.opts.Now())
	s.mu.Lock()
	rels := s.queue.Releases()
	s.mu.Unlock()
	for i, r := range rels {
		rels[i] = s.withAlbums(r)
	}
	return rels
}

// ReleasesBrief is Releases without the tracks and the albums: what a poll
// needs, a fraction of the size. Rev tells when to ask for the rest.
func (s *Service) ReleasesBrief() []domain.Release {
	s.recollect(s.opts.Now())
	s.mu.Lock()
	rels := s.queue.Releases()
	s.mu.Unlock()
	for i := range rels {
		rels[i].Tracks, rels[i].Albums = nil, nil
	}
	return rels
}

func (s *Service) Release(hash string) (domain.Release, bool) {
	s.recollect(s.opts.Now())
	s.mu.Lock()
	r := s.queue.Get(hash)
	if r == nil {
		s.mu.Unlock()
		return domain.Release{}, false
	}
	rel := *r
	s.mu.Unlock()
	return s.withAlbums(rel), true
}

// Stats is the engine's status of a release: the one collect took for
// the poll under way, or a fresh one.
func (s *Service) Stats(hash string) (domain.TransferStats, error) {
	s.mu.Lock()
	st, ok := s.stats[hash]
	fresh := time.Since(s.collectedAt) < collectFresh
	s.mu.Unlock()
	if ok && fresh {
		return st, nil
	}
	return s.eng.Status(hash)
}

// Verdict is the seed policy's view of a release.
func (s *Service) Verdict(r domain.Release) seedpolicy.Verdict {
	return s.opts.Policy.Verdict(r, s.opts.Now())
}

// Cache sums disk use and transfer over all releases.
func (s *Service) Cache() domain.CacheStats {
	s.recollect(s.opts.Now())
	c := domain.CacheStats{Limit: s.opts.CacheLimit}
	s.mu.Lock()
	for _, r := range s.queue.Releases() {
		c.Used += s.stats[r.InfoHash].Completed
		c.Downloaded += r.Seed.Downloaded
		c.Uploaded += r.Seed.Uploaded
	}
	s.mu.Unlock()
	c.Ratio = seedpolicy.Ratio(domain.SeedStats{Downloaded: c.Downloaded, Uploaded: c.Uploaded})
	return c
}

// Track returns a track's metadata without opening it.
func (s *Service) Track(hash string, file int) (domain.Track, error) {
	s.mu.Lock()
	r := s.queue.Get(hash)
	if r == nil {
		s.mu.Unlock()
		return domain.Track{}, domain.ErrNotFound
	}
	state, tracks := r.State, r.Tracks
	s.mu.Unlock()
	if state != domain.StateReady {
		return domain.Track{}, domain.ErrNotReady
	}
	for _, t := range tracks {
		if t.FileIndex == file {
			return t, nil
		}
	}
	return domain.Track{}, domain.ErrNotFound
}

// OpenTrack opens a track for playback and makes it the current one for the
// scheduler. Reads block until data arrives or ctx ends.
func (s *Service) OpenTrack(ctx context.Context, hash string, file int) (io.ReadSeekCloser, domain.Track, error) {
	t, err := s.Track(hash, file)
	if err != nil {
		return nil, domain.Track{}, err
	}
	rc, _, err := s.openPlayer(ctx, hash, file)
	if err != nil {
		return nil, domain.Track{}, fmt.Errorf("open %s/%d: %w", hash, file, err)
	}
	s.mu.Lock()
	var parts []domain.Track
	if r := s.queue.Get(hash); r != nil {
		r.PlayedAt = s.opts.Now()
		if t.IsPart() {
			for _, pt := range r.Tracks {
				if pt.FileIndex == file {
					parts = append(parts, pt)
				}
			}
		}
	}
	s.mu.Unlock()
	s.sched.Opened(t)
	s.reschedule()
	// A whole album image: it plays as long as all its parts.
	whole := t
	if len(parts) > 0 {
		last := parts[len(parts)-1]
		whole.Number, whole.Start, whole.End, whole.Duration = 0, 0, 0, last.Start+last.Length()
	}
	return s.listened(rc, hash, whole, parts, t.Size), t, nil
}

// WriteStatus writes the engine's debug status.
func (s *Service) WriteStatus(w io.Writer) { s.eng.WriteStatus(w) }

// Diag returns the engine's snapshot for the diagnostics page.
func (s *Service) Diag() domain.Diag { return s.eng.Diag() }

// Housekeep adds the engine's transfer counters to the lifetime counters,
// evicts what the cache limit and the seed policy allow, and saves the state.
func (s *Service) Housekeep() {
	now := s.opts.Now()
	s.collect(now)
	s.evict(now)
	s.rest(now)
	s.copySaved()
	s.copyTracks()
	s.retryFailedAlbums()
	s.retryLater()
	s.mu.Lock()
	prune := now.Sub(s.prunedAt) >= pruneEvery
	if prune {
		s.prunedAt = now
	}
	s.mu.Unlock()
	if prune {
		s.pruneTorrents()
	}
	s.persist()
}

// pruneEvery is how often the kept .torrent files are pruned.
const pruneEvery = 10 * time.Minute

// collect moves session counters from the engine into Release.Seed.
// collectFresh is how long one pass of collect serves the readers: the
// handlers of one poll of the UI ask for the list, the stats of each
// release and the cache totals within milliseconds of each other.
const collectFresh = 500 * time.Millisecond

// recollect is collect for a reader: skipped while the last pass is fresh.
func (s *Service) recollect(now time.Time) {
	s.mu.Lock()
	fresh := time.Since(s.collectedAt) < collectFresh
	s.mu.Unlock()
	if !fresh {
		s.collect(now)
	}
}

func (s *Service) collect(now time.Time) {
	s.mu.Lock()
	s.collectedAt = time.Now()
	rels := s.queue.Releases()
	s.mu.Unlock()

	seen := make(map[string]domain.TransferStats, len(rels))
	for _, rel := range rels {
		st, err := s.eng.Status(rel.InfoHash)
		if err != nil {
			continue
		}
		seen[rel.InfoHash] = st
		s.mu.Lock()
		if r := s.queue.Get(rel.InfoHash); r != nil {
			last := s.session[r.InfoHash]
			// A torrent dropped and added again starts its counters from zero.
			if st.Downloaded < last.down || st.Uploaded < last.up {
				last = counters{}
			}
			down := st.Downloaded - last.down
			r.Seed.Downloaded += down
			up := st.Uploaded - last.up
			if up > 0 {
				r.Seed.Uploaded += up
				r.Seed.LastUploadAt = now
			}
			if down > 0 || up > 0 {
				s.movedLocked(r.InfoHash, now)
			}
			s.session[r.InfoHash] = counters{down: st.Downloaded, up: st.Uploaded}
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	s.stats = seen
	s.mu.Unlock()
}

func (s *Service) evict(now time.Time) {
	if s.opts.CacheLimit <= 0 {
		return
	}
	s.mu.Lock()
	rels := s.queue.Releases()
	s.mu.Unlock()

	var used int64
	cands := make([]seedpolicy.Candidate, 0, len(rels))
	byHash := map[string]domain.Release{}
	for _, r := range rels {
		st, err := s.eng.Status(r.InfoHash)
		if err != nil {
			continue
		}
		used += st.Completed
		byHash[r.InfoHash] = r
		cands = append(cands, seedpolicy.Candidate{
			InfoHash: r.InfoHash,
			Size:     st.Completed,
			Queued:   r.Queued || r.Saving() || s.tracksSaving(r.InfoHash),
			Spare:    r.PlayedAt.IsZero() && !r.Save,
			Verdict:  s.opts.Policy.Verdict(r, now),
			LastUsed: r.LastUsed(),
		})
	}
	victims := seedpolicy.Evict(cands, used, s.opts.CacheLimit)
	for _, h := range victims {
		r := byHash[h]
		v := s.opts.Policy.Verdict(r, now)
		log := slog.Info
		if !v.Done() {
			log = slog.Warn // the cache limit overrides an unpaid ratio
		}
		log("cache full, evicting", "torrent", h, "name", r.Name, "verdict", v,
			"ratio", fmt.Sprintf("%.2f", seedpolicy.Ratio(r.Seed)), "used", used, "limit", s.opts.CacheLimit)
		if err := s.Delete(h); err != nil {
			slog.Warn("evict", "torrent", h, "err", err)
		}
	}
	if len(victims) == 0 && used > s.opts.CacheLimit {
		slog.Warn("cache over limit, everything on disk is queued", "used", used, "limit", s.opts.CacheLimit)
	}
}

// persist writes the current state. Failed releases are not kept.
// Flush writes the state of the releases now, as it is: for a backup.
func (s *Service) Flush() { s.persist() }

func (s *Service) persist() {
	if s.opts.Store == nil {
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()

	s.mu.Lock()
	recs := []store.Record{}
	for _, r := range s.queue.Releases() {
		if r.State == domain.StateFailed {
			continue
		}
		recs = append(recs, store.Record{
			InfoHash: r.InfoHash,
			Name:     r.Name,
			Magnet:   s.magnets[r.InfoHash],
			Queued:   r.Queued,
			AddedAt:  r.AddedAt,
			PlayedAt: r.PlayedAt,
			Seed:     r.Seed,
			Save:     r.Save,
			SavedTo:  r.SavedTo,
		})
	}
	s.mu.Unlock()
	if err := s.opts.Store.Save(recs); err != nil {
		slog.Warn("save state", "err", err)
	}
}
