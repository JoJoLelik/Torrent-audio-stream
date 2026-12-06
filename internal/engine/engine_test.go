package engine_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine"
	"torrent-audio-stream/internal/engine/enginetest"
)

func newLeecher(t *testing.T) *engine.Engine {
	t.Helper()
	e, err := engine.New(engine.Config{
		DataDir:         t.TempDir(),
		ListenHost:      "127.0.0.1",
		NoDHT:           true,
		DisableTrackers: true,
		NoPortMapping:   true,
		Readahead:       64 << 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}

func addSwarm(t *testing.T, e *engine.Engine, s *enginetest.Swarm) string {
	t.Helper()
	src, err := domain.TorrentSource(s.Torrent)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := e.Add(src)
	if err != nil {
		t.Fatal(err)
	}
	if hash != s.InfoHash {
		t.Fatalf("hash %s, want %s", hash, s.InfoHash)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.WaitInfo(ctx, hash); err != nil {
		t.Fatal(err)
	}
	if err := e.AddPeer(hash, s.Seeder); err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestStreamFileWithSeek(t *testing.T) {
	files := []enginetest.File{
		enginetest.RandomFile("01 - One.flac", 300_000, 1),
		enginetest.RandomFile("02 - Two.flac", 500_000, 2),
		enginetest.RandomFile("cover.jpg", 10_000, 3),
	}
	s := enginetest.NewSwarm(t, "Artist - Album", files)
	e := newLeecher(t)
	hash := addSwarm(t, e, s)

	if name := e.Name(hash); name != "Artist - Album" {
		t.Errorf("name %q", name)
	}
	fl, err := e.Files(hash)
	if err != nil {
		t.Fatal(err)
	}
	if len(fl) != 3 {
		t.Fatalf("files: %+v", fl)
	}

	// Find "02 - Two.flac" and read from the middle first, then from the start.
	idx := -1
	for _, f := range fl {
		if f.Path == "02 - Two.flac" {
			idx = f.Index
		}
	}
	want := files[1].Data

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	r, size, err := e.Open(ctx, hash, idx)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if size != int64(len(want)) {
		t.Fatalf("size %d, want %d", size, len(want))
	}

	mid := int64(len(want) / 2)
	if _, err := r.Seek(mid, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 50_000)
	if _, err := io.ReadFull(r, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want[mid:mid+50_000]) {
		t.Fatal("bytes from the middle differ")
	}

	if _, err := r.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	all, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(all, want) {
		t.Fatalf("full read differs: got %d bytes", len(all))
	}

	// Only the read file was downloaded, give or take shared boundary pieces.
	if c := e.FileCompleted(hash, 0) + e.FileCompleted(hash, 2); c > 2*enginetest.PieceLength {
		t.Errorf("unread files downloaded %d bytes; expected nothing beyond boundary pieces", c)
	}
}

func TestPriorityDownloadsWithoutReader(t *testing.T) {
	files := []enginetest.File{enginetest.RandomFile("01.flac", 200_000, 7)}
	s := enginetest.NewSwarm(t, "Album", files)
	e := newLeecher(t)
	hash := addSwarm(t, e, s)

	if err := e.SetPriority(hash, 0, domain.PriorityNormal, domain.PriorityHigh, 2*enginetest.PieceLength); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for e.FileCompleted(hash, 0) < int64(len(files[0].Data)) {
		if time.Now().After(deadline) {
			// The state of the swarm, to tell a stall from a lost seeder:
			// it fails once in a while under the load of all packages.
			st, _ := e.Status(hash)
			t.Fatalf("file not completed: %d bytes; status %+v", e.FileCompleted(hash, 0), st)
		}
		time.Sleep(50 * time.Millisecond)
	}
	st, err := e.Status(hash)
	if err != nil {
		t.Fatal(err)
	}
	if st.Downloaded < int64(len(files[0].Data)) || st.Completed != st.Length {
		t.Errorf("status: %+v", st)
	}
	// A piece counts in the file's completed bytes a moment before its state
	// says complete, which Have reads.
	for {
		have, err := e.Have(hash, 0, 0, 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		if have {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pieces never marked complete")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if have, err := e.Have(hash, 0, 1000, 50_000); !have || err != nil {
		t.Errorf("have a range downloaded: %v %v", have, err)
	}
	if have, _ := e.Have(hash, 0, 190_000, 1<<30); !have {
		t.Error("a range past the end is cut to the end")
	}
}

func TestHaveNothing(t *testing.T) {
	s := enginetest.NewSwarm(t, "Album", []enginetest.File{enginetest.RandomFile("01.flac", 200_000, 8)})
	e := newLeecher(t)
	hash := addSwarm(t, e, s)
	if have, err := e.Have(hash, 0, 0, 1); have || err != nil {
		t.Errorf("nothing downloaded: %v %v", have, err)
	}
	if have, _ := e.Have(hash, 0, 200_000, 10); !have {
		t.Error("an empty range is there")
	}
	if _, err := e.Have(hash, 5, 0, 1); err == nil {
		t.Error("no file 5")
	}
}

func TestReadCancelledByContext(t *testing.T) {
	files := []enginetest.File{enginetest.RandomFile("01.flac", 100_000, 9)}
	s := enginetest.NewSwarm(t, "Album", files)
	e := newLeecher(t)

	src, _ := domain.TorrentSource(s.Torrent)
	hash, err := e.Add(src)
	if err != nil {
		t.Fatal(err)
	}
	// No peer added: data never arrives, the read must end with the context.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	r, _, err := e.Open(ctx, hash, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	_, err = r.Read(make([]byte, 10))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
}

func TestSetMaxConns(t *testing.T) {
	s := enginetest.NewSwarm(t, "Album", []enginetest.File{enginetest.RandomFile("01.flac", 200_000, 8)})
	e := newLeecher(t)
	hash := addSwarm(t, e, s)
	if old, err := e.SetMaxConns(hash, 8); err != nil || old != 50 {
		t.Errorf("first cap: %d %v, the library's default is 50", old, err)
	}
	if old, _ := e.SetMaxConns(hash, 0); old != 8 {
		t.Errorf("cap in force: %d", old)
	}
	if old, _ := e.SetMaxConns(hash, 8); old != 50 {
		t.Errorf("0 did not put the default back: %d", old)
	}
	if _, err := e.SetMaxConns("0123456789abcdef0123456789abcdef01234567", 8); err == nil {
		t.Error("unknown torrent capped")
	}
}
