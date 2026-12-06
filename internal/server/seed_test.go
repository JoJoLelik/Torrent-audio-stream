package server_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine/enginetest"
	"torrent-audio-stream/internal/scheduler"
	"torrent-audio-stream/internal/seedpolicy"
	"torrent-audio-stream/internal/server"
	"torrent-audio-stream/internal/store"
)

func storeOpts(t *testing.T, dataDir string, limit int64) server.Options {
	t.Helper()
	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	return server.Options{
		Store:      st,
		Policy:     seedpolicy.Policy{Ratio: 1, MaxTime: 30 * 24 * time.Hour, Idle: 7 * 24 * time.Hour},
		CacheLimit: limit,
		Interval:   -1,
	}
}

func release(t *testing.T, svc *server.Service, hash string) domain.Release {
	t.Helper()
	r, ok := svc.Release(hash)
	if !ok {
		t.Fatalf("release %s not found", hash)
	}
	return r
}

// The whole album downloaded, then a leecher takes it all from us: the
// release has paid back what it downloaded.
func downloadAndSeed(t *testing.T, e *env, swarm *enginetest.Swarm) domain.Release {
	t.Helper()
	code, rel := e.add(swarm.Torrent)
	if code != 201 {
		t.Fatalf("add: %d %+v", code, rel)
	}
	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	for _, tr := range rel.Tracks {
		resp, body := e.get(e.http.URL+"/t/"+rel.InfoHash+"/"+strconv.Itoa(tr.FileIndex), nil)
		if resp.StatusCode != 200 || int64(len(body)) != tr.Size {
			t.Fatalf("play %s: %d, %d bytes", tr.Path, resp.StatusCode, len(body))
		}
	}
	enginetest.Fetch(t, swarm.Torrent, "127.0.0.1:"+strconv.Itoa(e.eng.Port()))
	var r domain.Release
	waitFor(t, func() bool {
		r = release(t, e.svc, rel.InfoHash)
		return r.Seed.Downloaded > 0 && r.Seed.Uploaded >= r.Seed.Downloaded
	}, "upload catches up with download")
	return r
}

func TestRestartKeepsReleasesAndCounters(t *testing.T) {
	files := audioOnly()
	swarm := enginetest.NewSwarm(t, "Artist - Album", files)
	dataDir := engineDir(t)

	e := newEnvWith(t, scheduler.ModeListened, dataDir, storeOpts(t, dataDir, 0))
	before := downloadAndSeed(t, e, swarm)
	if v := e.svc.Verdict(before); v != seedpolicy.RatioReached {
		t.Errorf("verdict before restart: %s", v)
	}
	// A magnet that never resolves must survive the restart as a magnet.
	magnet := "magnet:?xt=urn:btih:" + "0123456789abcdef0123456789abcdef01234567&dn=pending"
	src, _ := domain.MagnetSource(magnet)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	_, _ = e.svc.Add(ctx, src) // it times out: no peer has the metadata
	cancel()
	if code := e.delete(before.InfoHash, ""); code != 204 {
		t.Fatalf("remove from queue: %d", code)
	}
	e.close()

	// Same data directory, no peers at all: everything comes from disk.
	e = newEnvWith(t, scheduler.ModeListened, dataDir, storeOpts(t, dataDir, 0))
	if err := e.svc.Restore(); err != nil {
		t.Fatal(err)
	}
	var after domain.Release
	waitFor(t, func() bool {
		after = release(t, e.svc, before.InfoHash)
		return after.State == domain.StateReady
	}, "restored release is ready from the stored torrent")
	if after.Name != before.Name || len(after.Tracks) != len(before.Tracks) || after.Queued {
		t.Errorf("restored release: %+v", after)
	}
	if after.Seed.Downloaded != before.Seed.Downloaded || after.Seed.Uploaded < before.Seed.Uploaded {
		t.Errorf("seed counters: before %+v, after %+v", before.Seed, after.Seed)
	}
	if !after.AddedAt.Equal(before.AddedAt) || after.PlayedAt.IsZero() {
		t.Errorf("timestamps: before %v/%v, after %v/%v", before.AddedAt, before.PlayedAt, after.AddedAt, after.PlayedAt)
	}
	pending := release(t, e.svc, "0123456789abcdef0123456789abcdef01234567")
	if pending.State != domain.StateMetadata || !pending.Queued {
		t.Errorf("pending magnet after restart: %+v", pending)
	}

	// The data is verified on disk: a track plays with no peer to fetch from.
	tr := after.Tracks[0]
	resp, body := e.get(e.http.URL+"/t/"+after.InfoHash+"/"+strconv.Itoa(tr.FileIndex), nil)
	if resp.StatusCode != 200 || !bytes.Equal(body, dataOf(files, tr.Path)) {
		t.Fatalf("track after restart: %d, %d bytes", resp.StatusCode, len(body))
	}
}

func TestCacheEvictsSeededRelease(t *testing.T) {
	dataDir := engineDir(t)
	// The limit fits one album but not two.
	e := newEnvWith(t, scheduler.ModeListened, dataDir, storeOpts(t, dataDir, 800_000))

	old := downloadAndSeed(t, e, enginetest.NewSwarm(t, "Old - Album", audioOnly()))
	if code := e.delete(old.InfoHash, ""); code != 204 {
		t.Fatalf("remove from queue: %d", code)
	}
	cur := downloadAndSeed(t, e, enginetest.NewSwarm(t, "Current - Album", audioOnly()))

	e.svc.Housekeep()
	if _, ok := e.svc.Release(old.InfoHash); ok {
		t.Errorf("seeded release out of the queue was not evicted")
	}
	if _, err := os.Stat(filepath.Join(dataDir, old.InfoHash)); !os.IsNotExist(err) {
		t.Errorf("evicted files still on disk: %v", err)
	}
	if r, ok := e.svc.Release(cur.InfoHash); !ok || !r.Queued {
		t.Errorf("queued release was touched: %+v", r)
	}
	if c := e.svc.Cache(); c.Used > c.Limit || c.Used == 0 {
		t.Errorf("cache after eviction: %+v", c)
	}
}

func TestCacheKeepsQueue(t *testing.T) {
	dataDir := engineDir(t)
	e := newEnvWith(t, scheduler.ModeListened, dataDir, storeOpts(t, dataDir, 1))
	r := downloadAndSeed(t, e, enginetest.NewSwarm(t, "Artist - Album", audioOnly()))
	e.svc.Housekeep()
	if _, ok := e.svc.Release(r.InfoHash); !ok {
		t.Fatal("a queued release was evicted")
	}
}

// audioOnly is album without the cover and the log, which are never
// downloaded, so a leecher can fetch the whole torrent from us.
func audioOnly() []enginetest.File {
	var out []enginetest.File
	for _, f := range album() {
		if filepath.Ext(f.Path) == ".flac" {
			out = append(out, f)
		}
	}
	return out
}
