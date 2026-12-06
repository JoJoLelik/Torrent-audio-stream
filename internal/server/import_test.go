package server_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine/enginetest"
	"torrent-audio-stream/internal/flacsplit/flactest"
	"torrent-audio-stream/internal/library"
	"torrent-audio-stream/internal/playlistimport"
	"torrent-audio-stream/internal/scheduler"
	"torrent-audio-stream/internal/search"
	"torrent-audio-stream/internal/server"
	"torrent-audio-stream/internal/store"
)

// importAlbum is an album whose files say who the artist is; its folder
// does not.
func importAlbum() []enginetest.File {
	return []enginetest.File{
		{Path: "01 - First.flac", Data: flactest.Tagged(flactest.Image(2000, 16, 100, 1), "TITLE=First", "ARTIST=Artist", "ALBUM=Album")},
		{Path: "02 - Second.flac", Data: flactest.Tagged(flactest.Image(2500, 16, 100, 2), "TITLE=Second", "ARTIST=Artist", "ALBUM=Album")},
		enginetest.RandomFile("cover.jpg", 20_000, 5),
	}
}

// fakeSongs knows one song, on one album.
type fakeSongs struct{}

func (fakeSongs) FindSongs(ctx context.Context, q string) ([]library.Song, error) {
	if strings.Contains(strings.ToLower(q), "first") {
		return []library.Song{{Title: "First", Artist: "Artist", Albums: []library.SongAlbum{{Title: "Album", Year: 1994, Kind: "album"}}}}, nil
	}
	return nil, nil
}

// compSongs knows the song on a compilation only.
type compSongs struct{}

func (compSongs) FindSongs(ctx context.Context, q string) ([]library.Song, error) {
	if strings.Contains(strings.ToLower(q), "first") {
		return []library.Song{{Title: "First", Artist: "Artist", Albums: []library.SongAlbum{{Title: "Best of the Decade", Kind: "compilation"}}}}, nil
	}
	return nil, nil
}

// fakeSearch finds the test swarm for any query, under the index's own
// title, and counts the asks. With dead, a release nobody seeds comes
// first. With only, other queries find nothing.
type fakeSearch struct {
	swarm *enginetest.Swarm
	title string
	asks  *int
	dead  string
	only  string
}

func (f fakeSearch) Search(ctx context.Context, q string, lossless bool) (search.Answer, error) {
	*f.asks++
	if f.only != "" && q != f.only {
		return search.Answer{Query: q}, nil
	}
	var rs []search.Result
	if f.dead != "" {
		rs = append(rs, search.Result{Title: "Artist - Album (1994) [FLAC] (dead)", InfoHash: f.dead, Magnet: search.Magnet(f.dead, "dead"), Seeders: 9, Lossless: true, Format: "FLAC"})
	}
	rs = append(rs, search.Result{
		Title: f.title, InfoHash: f.swarm.InfoHash, Magnet: search.Magnet(f.swarm.InfoHash, f.title), Seeders: 1, Lossless: true, Format: "FLAC",
	})
	return search.Answer{Query: q, Results: rs}, nil
}

// A song the library knows on a compilation only: the compilation is asked
// for and not found, then the artist's own releases are, and the song is
// found in one.
func TestImportByArtist(t *testing.T) {
	swarm := enginetest.NewSwarm(t, "Album (1994)", importAlbum())
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	asks := 0
	opts.Search = fakeSearch{swarm, "Artist - Album (1994) [FLAC]", &asks, "", "Artist"}
	opts.Songs = compSongs{}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if _, err := e.svc.Import("Trip", []playlistimport.Track{{Artist: "Artist", Title: "First"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, ok := e.svc.Release(swarm.InfoHash); return ok }, "release added by the import")
	if err := e.eng.AddPeer(swarm.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { j := e.svc.Imports(); return len(j) == 1 && j[0].State == playlistimport.JobDone }, "import done")
	if j := e.svc.Imports()[0]; j.Found != 1 {
		t.Errorf("job: %+v", j)
	}
	if asks != 2 {
		t.Errorf("asked %d times, want twice: the compilation, then the artist", asks)
	}
}

// The releases of an album are tried at once: one that never brings its
// metadata does not hold up the one that does, and is deleted again.
func TestImportTriesReleasesAtOnce(t *testing.T) {
	const dead = "0123456789abcdef0123456789abcdef01234567"
	swarm := enginetest.NewSwarm(t, "Album (1994)", importAlbum())
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	asks := 0
	opts.Search = fakeSearch{swarm, "Artist - Album (1994) [FLAC]", &asks, dead, ""}
	opts.Songs = fakeSongs{}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	job, err := e.svc.Import("Trip", []playlistimport.Track{{Artist: "Artist", Title: "First", Album: "Album"}})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, ok := e.svc.Release(swarm.InfoHash); return ok }, "release added by the import")
	if _, ok := e.svc.Release(dead); !ok {
		t.Error("the dead release was not tried alongside")
	}
	if err := e.eng.AddPeer(swarm.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { j := e.svc.Imports(); return len(j) == 1 && j[0].State == playlistimport.JobDone }, "import done")
	if j := e.svc.Imports()[0]; j.ID != job.ID || j.Found != 1 {
		t.Errorf("job: %+v", j)
	}
	waitFor(t, func() bool { _, ok := e.svc.Release(dead); return !ok }, "dead release deleted")
	if asks != 1 {
		t.Errorf("asked %d times, want once", asks)
	}
}

// stuckSongs is a library that never answers: the import stays on its
// first song until it is stopped.
type stuckSongs struct{}

func (stuckSongs) FindSongs(ctx context.Context, q string) ([]library.Song, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// An import cut short by a stop of the daemon goes on at the next start,
// from the song it was at, under the same ID; one that was over stays as
// it was.
func TestImportResumes(t *testing.T) {
	swarm := enginetest.NewSwarm(t, "Album (1994)", importAlbum())
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	asks := 0
	opts.Search = fakeSearch{swarm, "Artist - Album (1994) [FLAC]", &asks, "", "Artist Album"}
	opts.Songs = stuckSongs{}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	over, err := e.svc.Import("Over", []playlistimport.Track{{Artist: "Nobody", Title: "Nothing"}})
	if err != nil {
		t.Fatal(err)
	}
	job, err := e.svc.Import("Trip", []playlistimport.Track{
		{Artist: "Nobody", Title: "Nothing"},
		{Artist: "Artist", Title: "First", Album: "Album"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The first job is stuck on its song; the second waits for it.
	waitFor(t, func() bool { return e.svc.Imports()[0].State == playlistimport.JobRunning }, "import running")
	e.close()

	opts.Songs = fakeSongs{}
	e = newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if err := e.svc.Restore(); err != nil {
		t.Fatal(err)
	}
	jobs := e.svc.Imports()
	if len(jobs) != 2 || jobs[0].ID != over.ID || jobs[1].ID != job.ID || jobs[1].Done != 0 {
		t.Fatalf("jobs after restart: %+v", jobs)
	}
	waitFor(t, func() bool { _, ok := e.svc.Release(swarm.InfoHash); return ok }, "release added by the resumed import")
	if err := e.eng.AddPeer(swarm.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		jobs := e.svc.Imports()
		return len(jobs) == 2 && jobs[0].State == playlistimport.JobDone && jobs[1].State == playlistimport.JobDone
	}, "resumed imports done")
	jobs = e.svc.Imports()
	if jobs[0].Done != 1 || jobs[0].Found != 0 || jobs[1].Done != 2 || jobs[1].Found != 1 || len(jobs[1].Missing) != 1 {
		t.Fatalf("resumed: %+v", jobs)
	}
	if p := playlist(t, e.svc, "Trip"); len(p.Tracks) != 1 || p.Tracks[0].Title != "First" {
		t.Errorf("playlist: %+v", p)
	}

	// Over jobs come back as they were; a forgotten one stays forgotten.
	if err := e.svc.CancelImport(over.ID); err != nil {
		t.Fatal(err)
	}
	e.close()
	e = newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if err := e.svc.Restore(); err != nil {
		t.Fatal(err)
	}
	if jobs := e.svc.Imports(); len(jobs) != 1 || jobs[0].ID != job.ID || jobs[0].State != playlistimport.JobDone || jobs[0].Found != 1 {
		t.Errorf("after the second restart: %+v", jobs)
	}
}

// learningSongs knows "First", and "Second" once told.
type learningSongs struct{ second *bool }

func (l learningSongs) FindSongs(ctx context.Context, q string) ([]library.Song, error) {
	q = strings.ToLower(q)
	for _, t := range []string{"first", "second"} {
		if strings.Contains(q, t) && (t == "first" || *l.second) {
			title := strings.ToUpper(t[:1]) + t[1:]
			return []library.Song{{Title: title, Artist: "Artist", Albums: []library.SongAlbum{{Title: "Album", Year: 1994, Kind: "album"}}}}, nil
		}
	}
	return nil, nil
}

// A song an import did not find is looked up again, alone or with the
// others not found; what was found stays, and the job goes on in place.
func TestRetryImport(t *testing.T) {
	swarm := enginetest.NewSwarm(t, "Album (1994)", importAlbum())
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	asks, second := 0, false
	// The album alone finds the release: a song the library does not know
	// is looked for by the artist, in vain.
	opts.Search = fakeSearch{swarm, "Artist - Album (1994) [FLAC]", &asks, "", "Artist Album"}
	opts.Songs = learningSongs{&second}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	job, err := e.svc.Import("Trip", []playlistimport.Track{
		{Artist: "Artist", Title: "First"},
		{Artist: "Artist", Title: "Second"},
		{Artist: "Nobody", Title: "Nothing"},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, ok := e.svc.Release(swarm.InfoHash); return ok }, "release added by the import")
	if err := e.eng.AddPeer(swarm.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	over := func() playlistimport.Job {
		var j playlistimport.Job
		waitFor(t, func() bool {
			j = e.svc.Imports()[0]
			return j.State == playlistimport.JobDone
		}, "import done")
		return j
	}
	if j := over(); j.Found != 1 || len(j.Missing) != 2 || j.Missing[0].Track.Title != "Second" {
		t.Fatalf("first run: %+v", j)
	}
	if _, err := e.svc.RetryImport("nope", -1); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("retry of no import: %v", err)
	}
	if _, err := e.svc.RetryImport(job.ID, 2); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("retry of no song: %v", err)
	}

	second = true // the library knows it now
	if _, err := e.svc.RetryImport(job.ID, 0); err != nil {
		t.Fatal(err)
	}
	j := over()
	if j.Found != 2 || j.Total != 3 || j.Done != 3 || len(j.Missing) != 1 || j.Missing[0].Track.Title != "Nothing" {
		t.Fatalf("after the retry of one: %+v", j)
	}
	if p := playlist(t, e.svc, "Trip"); len(p.Tracks) != 2 || p.Tracks[1].Title != "Second" {
		t.Errorf("playlist: %+v", p.Tracks)
	}
	// All of those not found: still not, and not twice.
	if _, err := e.svc.RetryImport(job.ID, -1); err != nil {
		t.Fatal(err)
	}
	if j := over(); j.Found != 2 || len(j.Missing) != 1 || len(e.svc.Imports()) != 1 {
		t.Errorf("after the retry of all: %+v", j)
	}
}

// Of the imports over that older versions kept, the last of each playlist
// comes back.
func TestImportsOverDeduped(t *testing.T) {
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	job := func(id, list string) store.Import {
		return store.Import{Job: playlistimport.Job{ID: id, Playlist: list, Total: 1, Done: 1, State: playlistimport.JobDone}}
	}
	if err := opts.Store.SaveImports([]store.Import{job("1", "Trip"), job("2", "Other"), job("3", "Trip")}); err != nil {
		t.Fatal(err)
	}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if err := e.svc.Restore(); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, j := range e.svc.Imports() {
		ids = append(ids, j.ID)
	}
	if !slices.Equal(ids, []string{"2", "3"}) {
		t.Errorf("imports %v, want [2 3]", ids)
	}
}

// A list imported: the song the library knows is found on the indexes, its
// release brought in and the track saved into the playlist; the one it does
// not know is reported missing. The same song again comes from the copy.
// The torrent is named without the artist and its tags are not read when
// it comes in: the artist is known from the index's title, and the saved
// copy gets its names from the tags.
func TestImportPlaylist(t *testing.T) {
	swarm := enginetest.NewSwarm(t, "Album (1994)", importAlbum())
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	asks := 0
	opts.Search = fakeSearch{swarm, "Artist - Album (1994) [FLAC]", &asks, "", ""}
	opts.Songs = fakeSongs{}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)

	if _, err := e.svc.Import("Trip", nil); !errors.Is(err, domain.ErrBadName) {
		t.Errorf("empty import: %v", err)
	}
	job, err := e.svc.Import("Trip", []playlistimport.Track{
		{Artist: "Artist", Title: "First - 2011 Remaster", Album: "Album"},
		{Artist: "Nobody", Title: "Nothing"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if job.Total != 2 || job.Playlist != "Trip" || job.ID == "" {
		t.Fatalf("job: %+v", job)
	}
	// The magnet brings no peers by itself here: hand the seeder over once
	// the release is known.
	waitFor(t, func() bool { _, ok := e.svc.Release(swarm.InfoHash); return ok }, "release added by the import")
	if err := e.eng.AddPeer(swarm.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	done := func(id string) func() bool {
		return func() bool {
			for _, j := range e.svc.Imports() {
				if j.ID == id {
					return j.State == playlistimport.JobDone
				}
			}
			return false
		}
	}
	waitFor(t, done(job.ID), "import done")
	jobs := e.svc.Imports()
	if len(jobs) != 1 || jobs[0].Found != 1 || jobs[0].Done != 2 || len(jobs[0].Missing) != 1 {
		t.Fatalf("jobs: %+v", jobs)
	}
	// The song is saved out of the release; the release itself is not for
	// listening to whole and leaves the queue.
	if r, ok := e.svc.Release(swarm.InfoHash); !ok || r.Queued {
		t.Errorf("the release stayed in the queue: known %v, %+v", ok, r.Queued)
	}
	if m := jobs[0].Missing[0]; m.Track.Artist != "Nobody" || !strings.Contains(m.Why, "library") {
		t.Errorf("missing: %+v", m)
	}
	p := playlist(t, e.svc, "Trip")
	if len(p.Tracks) != 1 || p.Tracks[0].Title != "First" || p.Tracks[0].InfoHash != swarm.InfoHash {
		t.Fatalf("playlist: %+v", p)
	}
	waitFor(t, func() bool { return playlist(t, e.svc, "Trip").Tracks[0].State == domain.TrackSaved }, "track saved")
	if asks == 0 {
		t.Error("the indexes were not asked")
	}
	if st := playlist(t, e.svc, "Trip").Tracks[0]; st.Artist != "Artist" || st.Album != "Album" || !strings.Contains(st.Path, "/Artist/") {
		t.Errorf("saved as: %+v", st)
	}

	// The same song into another playlist: from the saved copy, no search.
	before := asks
	job2, err := e.svc.Import("Trip 2", []playlistimport.Track{{Artist: "Artist", Title: "First"}})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, done(job2.ID), "second import done")
	if p2 := playlist(t, e.svc, "Trip 2"); len(p2.Tracks) != 1 || p2.Tracks[0].ID != p.Tracks[0].ID {
		t.Errorf("second playlist: %+v", p2)
	}
	if asks != before {
		t.Errorf("searched again: %d asks", asks-before)
	}

	if err := e.svc.CancelImport(job.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.CancelImport(job.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("cancel twice: %v", err)
	}
	if jobs := e.svc.Imports(); len(jobs) != 1 || jobs[0].ID != job2.ID {
		t.Errorf("jobs left: %+v", jobs)
	}

	// Again into the same playlist: the import that is over gives way to
	// the new one, the song is not there twice.
	job3, err := e.svc.Import("Trip 2", []playlistimport.Track{{Artist: "Artist", Title: "First"}})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, done(job3.ID), "third import done")
	if jobs := e.svc.Imports(); len(jobs) != 1 || jobs[0].ID != job3.ID {
		t.Errorf("jobs after the same import again: %+v", jobs)
	}
	if p2 := playlist(t, e.svc, "Trip 2"); len(p2.Tracks) != 1 {
		t.Errorf("second playlist after the same import again: %+v", p2)
	}
}

// An import into a playlist whose import is under way, running or waiting,
// joins it with the songs it has not got: one job for a playlist.
func TestImportJoinsOneUnderWay(t *testing.T) {
	swarm := enginetest.NewSwarm(t, "Album (1994)", importAlbum())
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	asks := 0
	opts.Search = fakeSearch{swarm, "Artist - Album (1994) [FLAC]", &asks, "", ""}
	opts.Songs = stuckSongs{}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	a := playlistimport.Track{Artist: "Artist", Title: "First"}
	b := playlistimport.Track{Artist: "Artist", Title: "Second"}
	c := playlistimport.Track{Artist: "Other", Title: "Third"}
	running, err := e.svc.Import("Trip", []playlistimport.Track{a, b})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return e.svc.Imports()[0].State == playlistimport.JobRunning }, "import running")
	waiting, err := e.svc.Import("Road", []playlistimport.Track{a})
	if err != nil {
		t.Fatal(err)
	}
	for _, again := range []struct {
		list string
		id   string
	}{{"Trip", running.ID}, {"Road", waiting.ID}} {
		j, err := e.svc.Import(again.list, []playlistimport.Track{{Artist: "artist", Title: "First - 2011 Remaster"}, b, c})
		if err != nil {
			t.Fatal(err)
		}
		if j.ID != again.id {
			t.Errorf("%s: a job of its own, %s, not %s", again.list, j.ID, again.id)
		}
	}
	jobs := e.svc.Imports()
	if len(jobs) != 2 {
		t.Fatalf("jobs: %+v", jobs)
	}
	if jobs[0].Total != 3 || jobs[1].Total != 3 {
		t.Errorf("songs: %d and %d, want 3 each, no song twice", jobs[0].Total, jobs[1].Total)
	}
}

// At a start, an import stored under way with every song looked up is
// done, not run again; the jobs of earlier versions under way into one
// playlist are one.
func TestRestoreImportsFinite(t *testing.T) {
	swarm := enginetest.NewSwarm(t, "Album (1994)", importAlbum())
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	asks := 0
	opts.Search = fakeSearch{swarm, "Artist - Album (1994) [FLAC]", &asks, "", ""}
	opts.Songs = stuckSongs{}
	a := playlistimport.Track{Artist: "Artist", Title: "First"}
	b := playlistimport.Track{Artist: "Artist", Title: "Second"}
	c := playlistimport.Track{Artist: "Other", Title: "Third"}
	job := func(id, list string, state string, done int, tracks ...playlistimport.Track) store.Import {
		return store.Import{Job: playlistimport.Job{ID: id, Playlist: list, State: state, Done: done, Total: len(tracks),
			Missing: []playlistimport.Missing{}, Started: time.Now()}, Tracks: tracks}
	}
	if err := opts.Store.SaveImports([]store.Import{
		job("1", "Over", playlistimport.JobRunning, 2, a, b),
		job("2", "Trip", playlistimport.JobRunning, 1, a, b),
		job("3", "Trip", playlistimport.JobWaiting, 0, a, b, c),
	}); err != nil {
		t.Fatal(err)
	}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if err := e.svc.Restore(); err != nil {
		t.Fatal(err)
	}
	jobs := e.svc.Imports()
	if len(jobs) != 2 {
		t.Fatalf("jobs: %+v", jobs)
	}
	if j := jobs[0]; j.ID != "1" || j.State != playlistimport.JobDone || j.Finished.IsZero() {
		t.Errorf("all looked up: %+v", j)
	}
	if j := jobs[1]; j.ID != "2" || j.Total != 3 || j.Done != 1 || j.State == playlistimport.JobDone {
		t.Errorf("one job into Trip: %+v", j)
	}
}

// noSongs is a library that knows no song.
type noSongs struct{}

func (noSongs) FindSongs(ctx context.Context, q string) ([]library.Song, error) {
	return nil, nil
}

// A song the library does not know is still looked for on the indexes, by
// the album the file names.
func TestImportSongTheLibraryDoesNotKnow(t *testing.T) {
	swarm := enginetest.NewSwarm(t, "Album (1994)", importAlbum())
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	asks := 0
	opts.Search = fakeSearch{swarm, "Artist - Album (1994) [FLAC]", &asks, "", "Artist Album"}
	opts.Songs = noSongs{}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if _, err := e.svc.Import("Trip", []playlistimport.Track{{Artist: "Artist", Title: "First", Album: "Album"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, ok := e.svc.Release(swarm.InfoHash); return ok }, "release added by the import")
	if err := e.eng.AddPeer(swarm.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { j := e.svc.Imports(); return len(j) == 1 && j[0].State == playlistimport.JobDone }, "import done")
	if j := e.svc.Imports()[0]; j.Found != 1 {
		t.Errorf("job: %+v", j)
	}
}

// The songs an import did not find go into its playlist when a release
// added by hand holds them.
func TestImportFillsFromReleaseByHand(t *testing.T) {
	swarm := enginetest.NewSwarm(t, "Artist - Album (1994)", importAlbum())
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	asks := 0
	opts.Search = fakeSearch{swarm, "", &asks, "", "nothing finds it"}
	opts.Songs = noSongs{}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if _, err := e.svc.Import("Trip", []playlistimport.Track{{Artist: "Artist", Title: "Second"}, {Artist: "Nobody", Title: "Nothing"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { j := e.svc.Imports(); return len(j) == 1 && j[0].State == playlistimport.JobDone }, "import done")
	if j := e.svc.Imports()[0]; j.Found != 0 || len(j.Missing) != 2 {
		t.Fatalf("before the release: %+v", j)
	}
	_, rel := e.add(swarm.Torrent)
	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return e.svc.Imports()[0].Found == 1 }, "song found in the release")
	if j := e.svc.Imports()[0]; len(j.Missing) != 1 || j.Missing[0].Track.Artist != "Nobody" {
		t.Errorf("missing: %+v", j.Missing)
	}
	if p := playlist(t, e.svc, "Trip"); len(p.Tracks) != 1 || p.Tracks[0].Title != "Second" || p.Tracks[0].InfoHash != swarm.InfoHash {
		t.Errorf("playlist: %+v", p.Tracks)
	}
}

// A song not found is looked up again at the end of the import, here: the
// release a later song brought holds it.
func TestImportAgainHereAtTheEnd(t *testing.T) {
	swarm := enginetest.NewSwarm(t, "Artist - Album (1994)", importAlbum())
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	asks := 0
	opts.Search = fakeSearch{swarm, "Artist - Album (1994) [FLAC]", &asks, "", "Artist Album"}
	opts.Songs = fakeSongs{} // "First" alone
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if _, err := e.svc.Import("Trip", []playlistimport.Track{{Artist: "Artist", Title: "Second"}, {Artist: "Artist", Title: "First"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, ok := e.svc.Release(swarm.InfoHash); return ok }, "release added by the import")
	if err := e.eng.AddPeer(swarm.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { j := e.svc.Imports(); return len(j) == 1 && j[0].State == playlistimport.JobDone }, "import done")
	if j := e.svc.Imports()[0]; j.Found != 2 || len(j.Missing) != 0 {
		t.Errorf("job: %+v", j)
	}
}

// A day after an import is over, the songs it did not find for a passing
// reason are looked up again on their own, a week of days at most; those
// a release did not hold stay as they are, and so does an import over an
// hour ago.
func TestImportRetriedLater(t *testing.T) {
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	asks := 0
	opts.Search = fakeSearch{nil, "", &asks, "", "nothing finds it"}
	opts.Songs = stuckSongs{}
	a := playlistimport.Track{Artist: "Artist", Title: "First"}
	b := playlistimport.Track{Artist: "Artist", Title: "Second"}
	c := playlistimport.Track{Artist: "Other", Title: "Third"}
	noMeta := "releases found, but none brought its metadata in time"
	job := func(id, list string, finished time.Time, missing ...playlistimport.Missing) store.Import {
		var tracks []playlistimport.Track
		for _, m := range missing {
			tracks = append(tracks, m.Track)
		}
		return store.Import{Job: playlistimport.Job{ID: id, Playlist: list, State: playlistimport.JobDone, Done: len(tracks),
			Total: len(tracks), Missing: missing, Started: finished, Finished: finished}, Tracks: tracks}
	}
	if err := opts.Store.SaveImports([]store.Import{
		job("1", "Road", time.Now().Add(-47*time.Hour), playlistimport.Missing{Track: a, Why: noMeta}),
		job("2", "Trip", time.Now().Add(-48*time.Hour),
			playlistimport.Missing{Track: a, Why: noMeta, Tries: 2},
			playlistimport.Missing{Track: b, Why: "releases found, but the song is not in them"},
			playlistimport.Missing{Track: c, Why: noMeta, Tries: 7}),
	}); err != nil {
		t.Fatal(err)
	}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if err := e.svc.Restore(); err != nil {
		t.Fatal(err)
	}
	e.svc.Housekeep()
	jobs := e.svc.Imports()
	if len(jobs) != 2 || jobs[0].State != playlistimport.JobDone {
		t.Fatalf("jobs: %+v", jobs)
	}
	j := jobs[1]
	if j.State == playlistimport.JobDone || j.Done != 2 || j.Total != 3 || len(j.Missing) != 2 {
		t.Fatalf("not looked up again, the first song alone: %+v", j)
	}
	if j.Missing[0].Track != b || j.Missing[1].Track != c {
		t.Errorf("kept: %+v", j.Missing)
	}
	// One at a time: with one under way, no other.
	e.svc.Housekeep()
	if jobs := e.svc.Imports(); jobs[0].State != playlistimport.JobDone {
		t.Errorf("a second one looked up again: %+v", jobs[0])
	}
}

// downSearch is an index that is down.
type downSearch struct{ asks *int }

func (d downSearch) Search(ctx context.Context, q string, lossless bool) (search.Answer, error) {
	*d.asks++
	return search.Answer{}, errors.New("index down")
}

// A song looked up again on its own and not found has one more try
// counted; an import over an hour ago is not looked up again.
func TestImportRetriedLaterCounts(t *testing.T) {
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	asks := 0
	opts.Search = downSearch{&asks}
	opts.Songs = noSongs{}
	a := playlistimport.Track{Artist: "Artist", Title: "First"}
	miss := playlistimport.Missing{Track: a, Why: "search: index down", Tries: 2}
	if err := opts.Store.SaveImports([]store.Import{{Job: playlistimport.Job{ID: "1", Playlist: "Trip", State: playlistimport.JobDone,
		Done: 1, Total: 1, Missing: []playlistimport.Missing{miss}, Finished: time.Now().Add(-25 * time.Hour)},
		Tracks: []playlistimport.Track{a}}}); err != nil {
		t.Fatal(err)
	}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if err := e.svc.Restore(); err != nil {
		t.Fatal(err)
	}
	e.svc.Housekeep()
	waitFor(t, func() bool {
		j := e.svc.Imports()[0]
		return j.State == playlistimport.JobDone && !j.Finished.Before(time.Now().Add(-time.Hour))
	}, "looked up again")
	if m := e.svc.Imports()[0].Missing; len(m) != 1 || m[0].Tries != 3 {
		t.Fatalf("missing: %+v", m)
	}
	before := asks
	e.svc.Housekeep()
	if j := e.svc.Imports()[0]; j.State != playlistimport.JobDone || asks != before {
		t.Errorf("looked up again an hour after: %+v", j)
	}
}

// discSongs knows two songs, each on an album of its own.
type discSongs struct{}

func (discSongs) FindSongs(ctx context.Context, q string) ([]library.Song, error) {
	switch q := strings.ToLower(q); {
	case strings.Contains(q, "first"):
		return []library.Song{{Title: "First", Artist: "Artist", Albums: []library.SongAlbum{{Title: "Album One", Year: 1994, Kind: "album"}}}}, nil
	case strings.Contains(q, "second"):
		return []library.Song{{Title: "Second", Artist: "Artist", Albums: []library.SongAlbum{{Title: "Album Two", Year: 1996, Kind: "album"}}}}, nil
	}
	return nil, nil
}

// discSearch finds the discography for the artist, and for an album a
// release nobody seeds.
type discSearch struct {
	swarm *enginetest.Swarm
	dead  string
	asks  *[]string
}

func (f discSearch) Search(ctx context.Context, q string, lossless bool) (search.Answer, error) {
	*f.asks = append(*f.asks, q)
	if !strings.HasPrefix(q, "Artist") {
		return search.Answer{Query: q}, nil
	}
	if q != "Artist" {
		return search.Answer{Query: q, Results: []search.Result{{Title: "Artist - " + q + " [FLAC]", InfoHash: f.dead,
			Magnet: search.Magnet(f.dead, "dead"), Seeders: 3, Lossless: true, Format: "FLAC"}}}, nil
	}
	return search.Answer{Query: q, Results: []search.Result{{Title: "Artist - Discography (1994-1996) [FLAC]", InfoHash: f.swarm.InfoHash,
		Magnet: search.Magnet(f.swarm.InfoHash, "disc"), Seeders: 1, Lossless: true, Format: "FLAC", Discography: true}}}, nil
}

// The songs of an artist's on two albums come out of one discography,
// looked for once before the first of them; the albums are not searched.
func TestImportTakesDiscography(t *testing.T) {
	const dead = "0123456789abcdef0123456789abcdef01234567"
	swarm := enginetest.NewSwarm(t, "Artist - Discography", []enginetest.File{
		{Path: "1994 - Album One/01 - First.flac", Data: flactest.Tagged(flactest.Image(2000, 16, 100, 1), "TITLE=First", "ARTIST=Artist", "ALBUM=Album One")},
		{Path: "1996 - Album Two/01 - Second.flac", Data: flactest.Tagged(flactest.Image(2500, 16, 100, 2), "TITLE=Second", "ARTIST=Artist", "ALBUM=Album Two")},
	})
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	var asks []string
	opts.Search = discSearch{swarm, dead, &asks}
	opts.Songs = discSongs{}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if _, err := e.svc.Import("Trip", []playlistimport.Track{
		{Artist: "Artist", Title: "Second"},
		{Artist: "Nobody", Title: "Nothing"},
		{Artist: "Artist", Title: "First"},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, ok := e.svc.Release(swarm.InfoHash); return ok }, "discography added by the import")
	if err := e.eng.AddPeer(swarm.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { j := e.svc.Imports(); return len(j) == 1 && j[0].State == playlistimport.JobDone }, "import done")
	if j := e.svc.Imports()[0]; j.Found != 2 {
		t.Errorf("job: %+v", j)
	}
	if ofArtist := slices.DeleteFunc(slices.Clone(asks), func(q string) bool { return q == "Nobody" }); !slices.Equal(ofArtist, []string{"Artist"}) {
		t.Errorf("searched for %q, want the artist once", asks)
	}
	if _, ok := e.svc.Release(dead); ok {
		t.Error("an album was tried")
	}
	p := playlist(t, e.svc, "Trip")
	if len(p.Tracks) != 2 || p.Tracks[0].Title != "Second" || p.Tracks[1].Title != "First" {
		t.Fatalf("playlist, in the order of the list: %+v", p.Tracks)
	}
	for _, tr := range p.Tracks {
		if tr.InfoHash != swarm.InfoHash {
			t.Errorf("%s from %s, not the discography", tr.Title, tr.InfoHash)
		}
	}
	if r, ok := e.svc.Release(swarm.InfoHash); !ok || r.Queued {
		t.Errorf("the discography stayed in the queue: known %v, queued %v", ok, r.Queued)
	}
}

// A release an import of an earlier version left in the queue leaves it at
// the start: added while the import ran, never played, with a song saved
// out of it.
func TestUnqueueImported(t *testing.T) {
	swarm := enginetest.NewSwarm(t, "Album (1994)", importAlbum())
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	_, rel := e.add(swarm.Torrent)
	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.AddTrack("", rel.InfoHash, rel.Tracks[0].FileIndex, 0); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return playlist(t, e.svc, server.DownloadsName).Tracks[0].State == domain.TrackSaved }, "track saved")
	if r, _ := e.svc.Release(swarm.InfoHash); !r.Queued {
		t.Fatal("a release added by hand is queued")
	}
	now := time.Now()
	err := opts.Store.SaveImports([]store.Import{{Job: playlistimport.Job{ID: "1", Playlist: "Trip", State: playlistimport.JobDone,
		Started: now.Add(-time.Hour), Finished: now.Add(time.Hour)}}})
	if err != nil {
		t.Fatal(err)
	}
	e.close()

	e = newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if err := e.svc.Restore(); err != nil {
		t.Fatal(err)
	}
	if r, ok := e.svc.Release(swarm.InfoHash); !ok || r.Queued {
		t.Errorf("after the restart: known %v, queued %v", ok, r.Queued)
	}
}
