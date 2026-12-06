package server_test

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine/enginetest"
	"torrent-audio-stream/internal/scheduler"
	"torrent-audio-stream/internal/server"
)

func saveOpts(t *testing.T, dataDir string, limit int64) server.Options {
	opts := storeOpts(t, dataDir, limit)
	opts.HeadBudget = -1
	opts.SavedDir = filepath.Join(t.TempDir(), "saved")
	return opts
}

func (e *env) post(url string) int {
	e.t.Helper()
	req, _ := http.NewRequestWithContext(e.t.Context(), "POST", url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// checkCopy compares the saved folder with the torrent's files.
func checkCopy(t *testing.T, dir string, files []enginetest.File) {
	t.Helper()
	for _, f := range files {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f.Path)))
		if err != nil || !bytes.Equal(got, f.Data) {
			t.Errorf("%s: %d bytes, %v; want %d bytes as in the torrent", f.Path, len(got), err, len(f.Data))
		}
	}
}

// A release taken out of the queue in listened mode, with a cache too small
// for anything, is still downloaded whole when it is to be saved, cover and
// log included, and copied under its name; the copy outlives the cache.
func TestSaveCopiesWholeRelease(t *testing.T) {
	files := album()
	swarm := enginetest.NewSwarm(t, "Artist - Album (Live)", files)
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 1)
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)

	code, rel := e.add(swarm.Torrent)
	if code != 201 {
		t.Fatalf("add: %d", code)
	}
	if code := e.delete(rel.InfoHash, ""); code != 204 {
		t.Fatalf("remove from queue: %d", code)
	}
	if code := e.post(e.http.URL + "/api/releases/" + rel.InfoHash + "/save"); code != 200 {
		t.Fatalf("save: %d", code)
	}
	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}

	var r domain.Release
	waitFor(t, func() bool {
		r = release(t, e.svc, rel.InfoHash)
		if r.SavedTo != "" || r.SaveError != "" {
			return true
		}
		e.svc.Housekeep() // evicts what it may, copies what is complete
		return false
	}, "release saved")
	// An album: in its artist's folder of the genre, unknown without a library.
	want := filepath.Join(opts.SavedDir, "Unknown", "Artist", "Artist - Album (Live)")
	if r.SavedTo != want || r.SaveError != "" {
		t.Fatalf("saved to %q (%s), want %q", r.SavedTo, r.SaveError, want)
	}
	checkCopy(t, want, files)
	if left, _ := filepath.Glob(filepath.Join(opts.SavedDir, ".tas-*")); len(left) != 0 {
		t.Errorf("temporary folders left: %v", left)
	}

	// Saved, out of the queue and over the limit: the cache lets it go, the
	// copy stays.
	e.svc.Housekeep()
	if _, ok := e.svc.Release(rel.InfoHash); ok {
		t.Errorf("the cache kept a saved release over its limit")
	}
	checkCopy(t, want, files)
}

// The mark survives a restart, and a release saved before is not copied
// twice.
func TestSaveSurvivesRestart(t *testing.T) {
	files := audioOnly()
	swarm := enginetest.NewSwarm(t, "Band - Record", files)
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	_, rel := e.add(swarm.Torrent)
	if err := e.svc.Save(rel.InfoHash); err != nil {
		t.Fatal(err)
	}
	e.close()

	e = newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if err := e.svc.Restore(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return release(t, e.svc, rel.InfoHash).State == domain.StateReady }, "release restored")
	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	var r domain.Release
	waitFor(t, func() bool {
		e.svc.Housekeep()
		r = release(t, e.svc, rel.InfoHash)
		return r.SavedTo != "" || r.SaveError != ""
	}, "release saved after restart")
	checkCopy(t, r.SavedTo, files)

	if err := e.svc.Save(rel.InfoHash); err != nil {
		t.Fatal(err)
	}
	e.svc.Housekeep()
	if dirs, _ := os.ReadDir(opts.SavedDir); len(dirs) != 1 {
		t.Errorf("saved twice: %v", dirs)
	}
}
