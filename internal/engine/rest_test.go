package engine_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine"
	"torrent-audio-stream/internal/engine/enginetest"
)

func newEngineAt(t *testing.T, dir string) *engine.Engine {
	t.Helper()
	e, err := engine.New(engine.Config{
		DataDir:         dir,
		ListenHost:      "127.0.0.1",
		NoDHT:           true,
		DisableTrackers: true,
		NoPortMapping:   true,
		Readahead:       64 << 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func waitFile(t *testing.T, e *engine.Engine, hash string, idx int, size int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if have, _ := e.Have(hash, idx, 0, int64(size)); have {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("file %d not downloaded: %d bytes", idx, e.FileCompleted(hash, idx))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A resting torrent answers from what it had on disk, keeps the plans set
// on it while they want nothing, and comes back to the client for what
// needs the swarm: a plan asking for a missing piece, a reader.
func TestRestAndWake(t *testing.T) {
	files := []enginetest.File{
		enginetest.RandomFile("01.flac", 300_000, 21),
		enginetest.RandomFile("02.flac", 200_000, 22),
	}
	s := enginetest.NewSwarm(t, "Album", files)
	dir := t.TempDir()
	e := newEngineAt(t, dir)
	hash := addSwarm(t, e, s)
	if err := e.SetPriority(hash, 0, domain.PriorityNormal, domain.PriorityNone, 0); err != nil {
		t.Fatal(err)
	}
	waitFile(t, e, hash, 0, len(files[0].Data))

	wantFiles, _ := e.Files(hash)
	wantStatus, _ := e.Status(hash)
	wantMeta, _ := e.MetaInfo(hash)
	if e.Wants(hash) {
		t.Error("wants with its one planned file downloaded")
	}
	if err := e.Rest(hash, false); err != nil {
		t.Fatal(err)
	}
	if !e.Resting(hash) {
		t.Fatal("not resting")
	}

	if got, _ := e.Files(hash); !slices.Equal(got, wantFiles) {
		t.Errorf("files %v, want %v", got, wantFiles)
	}
	if got, _ := e.MetaInfo(hash); !bytes.Equal(got, wantMeta) {
		t.Error("metainfo differs")
	}
	st, err := e.Status(hash)
	if err != nil || st.Completed != wantStatus.Completed || st.Length != wantStatus.Length || st.Downloaded != wantStatus.Downloaded {
		t.Errorf("status %+v, %v; want %+v", st, err, wantStatus)
	}
	if got := e.FileCompleted(hash, 0); got != int64(len(files[0].Data)) {
		t.Errorf("file 0 completed %d", got)
	}
	if have, _ := e.Have(hash, 0, 0, 1<<30); !have {
		t.Error("file 0 not had")
	}
	if have, _ := e.Have(hash, 1, 100_000, 10); have {
		t.Error("file 1 had")
	}
	if b, ok := e.Head(hash, 0, 1000); !ok || !bytes.Equal(b, files[0].Data[:1000]) {
		t.Error("head of file 0")
	}
	// Its first piece is the last of file 0: past that, nothing.
	if _, ok := e.Head(hash, 1, 150_000); ok {
		t.Error("head of a file not downloaded")
	}
	if e.Name(hash) != "Album" {
		t.Errorf("name %q", e.Name(hash))
	}
	// Plans that want nothing do not wake it.
	if err := e.SetPriority(hash, 0, domain.PriorityNormal, domain.PriorityHigh, 1000); err != nil {
		t.Fatal(err)
	}
	if err := e.StopDownload(hash); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SetMaxConns(hash, 3); err != nil {
		t.Fatal(err)
	}
	if !e.Resting(hash) {
		t.Fatal("woken by plans that want nothing")
	}

	// A reader wakes it, and it does not rest while the reader is open.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	r, _, err := e.Open(ctx, hash, 0)
	if err != nil {
		t.Fatal(err)
	}
	if e.Resting(hash) {
		t.Fatal("resting with a reader")
	}
	if err := e.Rest(hash, false); !errors.Is(err, engine.ErrBusy) {
		t.Fatalf("rest with a reader open: %v", err)
	}
	b, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(b, files[0].Data) {
		t.Fatalf("read after waking: %v", err)
	}
	r.Close()
	if err := e.Rest(hash, false); err != nil {
		t.Fatal(err)
	}

	// A plan asking for a missing piece wakes it, and it downloads.
	if err := e.SetPriority(hash, 1, domain.PriorityNormal, domain.PriorityNone, 0); err != nil {
		t.Fatal(err)
	}
	if e.Resting(hash) {
		t.Fatal("still resting with a plan that wants a piece")
	}
	if err := e.AddPeer(hash, s.Seeder); err != nil {
		t.Fatal(err)
	}
	waitFile(t, e, hash, 1, len(files[1].Data))
	// The second session alone downloaded less than the whole torrent.
	if st, _ := e.Status(hash); st.Downloaded < st.Length {
		t.Errorf("downloaded %d: counters must add up across rests", st.Downloaded)
	}

	// Put to rest by force under a reader waiting for what does not come:
	// the read ends with ErrRested.
	other := enginetest.NewSwarm(t, "Other", files[:1])
	src0, _ := domain.TorrentSource(other.Torrent)
	h2, err := e.Add(src0)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.WaitInfo(ctx, h2); err != nil {
		t.Fatal(err)
	}
	r2, _, err := e.Open(ctx, h2, 0)
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() { _, err := io.ReadAll(r2); read <- err }()
	time.Sleep(100 * time.Millisecond)
	if err := e.Rest(h2, true); err != nil {
		t.Fatal(err)
	}
	if err := <-read; !errors.Is(err, engine.ErrRested) {
		t.Fatalf("read under a forced rest: %v", err)
	}
	r2.Close()
	e.Close()

	// Brought back resting, from the .torrent, it finds its files on disk.
	e = newEngineAt(t, dir)
	defer e.Close()
	src, _ := domain.TorrentSource(s.Torrent)
	if h, err := e.AddResting(src); err != nil || h != hash {
		t.Fatalf("add resting: %s %v", h, err)
	}
	if !e.Resting(hash) {
		t.Fatal("not resting")
	}
	if st, _ := e.Status(hash); st.Completed != st.Length {
		t.Errorf("status after restart %+v", st)
	}
	r, _, err = e.Open(ctx, hash, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if b, err := io.ReadAll(r); err != nil || !bytes.Equal(b, files[1].Data) {
		t.Fatalf("read after restart: %v", err)
	}
}
