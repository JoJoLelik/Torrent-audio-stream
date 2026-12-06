package engine

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine/enginetest"
)

// A chunk that cannot be written must not stop the torrent for good: the
// library's own handler disallows downloading, and a read waiting on the
// torrent then never ends and spins. Once writes work again, the download
// goes on and the waiting read gets its data.
func TestWriteErrorDoesNotStopDownload(t *testing.T) {
	downloadAfterFailedWrites(t, 5, 15*time.Second)
}

// Thousands of failed writes in a row, a disk that refuses for a while:
// anacrolix/torrent v1.58.1 stopped asking the peer for pieces then, and
// the download stalled for good.
func TestManyWriteErrorsDoNotStall(t *testing.T) {
	downloadAfterFailedWrites(t, 3000, 60*time.Second)
}

// downloadAfterFailedWrites reads a file whose first n writes fail.
func downloadAfterFailedWrites(t *testing.T, n int32, timeout time.Duration) {
	t.Helper()
	files := []enginetest.File{enginetest.RandomFile("01.flac", 200_000, 11)}
	s := enginetest.NewSwarm(t, "Album", files)
	e, err := New(Config{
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
	store := e.storage.(*fileStore)

	src, err := domain.TorrentSource(s.Torrent)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := e.Add(src)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := e.WaitInfo(ctx, hash); err != nil {
		t.Fatal(err)
	}
	store.failWrites.Store(n) // as a file another program holds for a while
	if err := e.AddPeer(hash, s.Seeder); err != nil {
		t.Fatal(err)
	}
	r, _, err := e.Open(ctx, hash, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	type result struct {
		b   []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		b, err := io.ReadAll(r)
		done <- result{b, err}
	}()
	res := <-done
	if res.err != nil {
		t.Fatalf("read after failed writes: %v", res.err)
	}
	if !bytes.Equal(res.b, files[0].Data) {
		t.Fatal("data differs")
	}
}
