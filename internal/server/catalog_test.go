package server_test

import (
	"path/filepath"
	"testing"

	"torrent-audio-stream/internal/catalog"
	"torrent-audio-stream/internal/engine/enginetest"
	"torrent-audio-stream/internal/playlistimport"
	"torrent-audio-stream/internal/scheduler"
)

// A release an import tried is kept in the catalog with its songs and its
// .torrent, and is gone from the cache: a later import of another of its
// songs finds it there, added again at once, and asks neither the indexes
// nor the library.
func TestImportFromCatalog(t *testing.T) {
	swarm := enginetest.NewSwarm(t, "Album (1994)", importAlbum())
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	cat, err := catalog.Open(filepath.Join(dataDir, "releases"))
	if err != nil {
		t.Fatal(err)
	}
	opts.Catalog = cat
	asks := 0
	opts.Search = fakeSearch{swarm, "Artist - Album (1994) [FLAC]", &asks, "", ""}
	opts.Songs = fakeSongs{}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if _, err := e.svc.Import("Trip", []playlistimport.Track{{Artist: "Artist", Title: "First", Album: "Album"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, ok := e.svc.Release(swarm.InfoHash); return ok }, "release added by the import")
	if err := e.eng.AddPeer(swarm.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { j := e.svc.Imports(); return len(j) == 1 && j[0].State == playlistimport.JobDone }, "first import done")

	recs := cat.Find([]string{"artist"})
	if len(recs) != 1 || !recs[0].Known || recs[0].Title != "Artist - Album (1994) [FLAC]" || recs[0].Seeders != 1 {
		t.Fatalf("catalog = %+v, want the release with its songs", recs)
	}
	if err := e.svc.Delete(swarm.InfoHash); err != nil {
		t.Fatal(err)
	}

	// The library does not know "Second": only the catalog can find it.
	if _, err := e.svc.Import("Road", []playlistimport.Track{{Artist: "Artist", Title: "Second"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		for _, j := range e.svc.Imports() {
			if j.Playlist == "Road" && j.State == playlistimport.JobDone {
				return true
			}
		}
		return false
	}, "second import done")
	for _, j := range e.svc.Imports() {
		if j.Playlist == "Road" && (j.Found != 1 || len(j.Missing) != 0) {
			t.Errorf("second job: %+v", j)
		}
	}
	if asks != 1 {
		t.Errorf("indexes asked %d times, want once: by the first import alone", asks)
	}
	if r, ok := e.svc.Release(swarm.InfoHash); !ok || len(r.Tracks) != 2 {
		t.Errorf("release from the catalog = %+v, %v; want it added again", r, ok)
	}
}
