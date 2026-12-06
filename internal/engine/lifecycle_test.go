package engine_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine"
	"torrent-audio-stream/internal/engine/enginetest"
)

func waitComplete(t *testing.T, e *engine.Engine, hash string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		st, err := e.Status(hash)
		if err != nil {
			t.Fatal(err)
		}
		if st.Length > 0 && st.Completed == st.Length {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d bytes after 20s", st.Completed, st.Length)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func downloadAll(t *testing.T, e *engine.Engine, hash string) {
	t.Helper()
	fl, err := e.Files(hash)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fl {
		if err := e.SetPriority(hash, f.Index, domain.PriorityNormal, domain.PriorityNone, 0); err != nil {
			t.Fatal(err)
		}
	}
	waitComplete(t, e, hash)
}

func TestFilesLiveUnderInfoHash(t *testing.T) {
	s := enginetest.NewSwarm(t, "Album", []enginetest.File{enginetest.RandomFile("01.flac", 50_000, 1)})
	dataDir := t.TempDir()
	e, err := engine.New(engine.Config{DataDir: dataDir, ListenHost: "127.0.0.1", NoDHT: true, DisableTrackers: true, NoPortMapping: true})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	hash := addSwarm(t, e, s)
	downloadAll(t, e, hash)

	got, err := os.ReadFile(filepath.Join(dataDir, hash, "Album", "01.flac"))
	if err != nil || !bytes.Equal(got, s.Files[0].Data) {
		t.Fatalf("file under <data>/<infohash>/<name>: %v", err)
	}
}

func TestDeleteAndDownloadAgain(t *testing.T) {
	s := enginetest.NewSwarm(t, "Album", []enginetest.File{
		enginetest.RandomFile("01.flac", 60_000, 1),
		enginetest.RandomFile("02.flac", 60_000, 2),
	})
	dataDir := t.TempDir()
	e, err := engine.New(engine.Config{DataDir: dataDir, ListenHost: "127.0.0.1", NoDHT: true, DisableTrackers: true, NoPortMapping: true})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	hash := addSwarm(t, e, s)
	downloadAll(t, e, hash)

	if err := e.Delete(hash); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, hash)); !os.IsNotExist(err) {
		t.Fatalf("release directory still there: %v", err)
	}
	if _, err := e.Status(hash); err == nil {
		t.Fatal("deleted torrent is still known")
	}

	// The piece completion database still says "complete", but the files are
	// gone, so the torrent must come back empty and download again.
	hash = addSwarm(t, e, s)
	if st, _ := e.Status(hash); st.Completed != 0 {
		t.Fatalf("re-added torrent claims %d bytes without files", st.Completed)
	}
	downloadAll(t, e, hash)

	if err := e.Delete("../etc"); err == nil {
		t.Fatal("Delete accepted a path instead of an info hash")
	}
}

func TestMetaInfoAndUpload(t *testing.T) {
	s := enginetest.NewSwarm(t, "Album", []enginetest.File{enginetest.RandomFile("01.flac", 80_000, 1)})
	e := newLeecher(t)
	hash := addSwarm(t, e, s)
	downloadAll(t, e, hash)

	mi, err := e.MetaInfo(hash)
	if err != nil {
		t.Fatal(err)
	}
	src, err := domain.TorrentSource(mi)
	if err != nil {
		t.Fatal(err)
	}
	other := newLeecher(t)
	if h, err := other.Add(src); err != nil || h != hash {
		t.Fatalf("metainfo round trip: %s %v", h, err)
	}

	// A leecher that can reach only us makes us upload the whole file.
	enginetest.Fetch(t, mi, "127.0.0.1:"+strconv.Itoa(e.Port()))
	// Counters are updated as writes are flushed, a moment after the leecher
	// already has the data.
	var st domain.TransferStats
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		st, _ = e.Status(hash)
		if st.Uploaded >= 80_000 || time.Now().After(deadline) {
			break
		}
	}
	if st.Uploaded < 80_000 {
		t.Fatalf("uploaded %d, want the whole file", st.Uploaded)
	}
	if st.Downloaded < 80_000 {
		t.Fatalf("downloaded %d", st.Downloaded)
	}
}

// Files of v0.1 lie at <data>/<name>; adding the .torrent moves them under the
// info hash, and they are verified from disk, with no peer to download from.
func TestMovesLegacyLayout(t *testing.T) {
	s := enginetest.NewSwarm(t, "Album", []enginetest.File{
		enginetest.RandomFile("01.flac", 50_000, 1),
		enginetest.RandomFile("02.flac", 30_000, 2),
	})
	dataDir := t.TempDir()
	for _, f := range s.Files {
		p := filepath.Join(dataDir, "Album", filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e, err := engine.New(engine.Config{DataDir: dataDir, ListenHost: "127.0.0.1", NoDHT: true, DisableTrackers: true, NoPortMapping: true})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	src, _ := domain.TorrentSource(s.Torrent)
	hash, err := e.Add(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "Album")); !os.IsNotExist(err) {
		t.Errorf("old directory still there: %v", err)
	}
	waitComplete(t, e, hash)
}
