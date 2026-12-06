package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

// A two-file torrent of 300 bytes in pieces of 128: the second piece
// straddles the files.
func storeInfo(t *testing.T) (*metainfo.Info, metainfo.Hash) {
	t.Helper()
	info := &metainfo.Info{
		Name:        "Album",
		PieceLength: 128,
		Files: []metainfo.FileInfo{
			{Path: []string{"01.flac"}, Length: 200},
			{Path: []string{"02.flac"}, Length: 100},
			{Path: []string{"empty.txt"}, Length: 0},
		},
	}
	info.Pieces = make([]byte, 3*20)
	b, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	return info, metainfo.HashBytes(b)
}

func TestFileStoreReadsAndWritesAcrossFiles(t *testing.T) {
	dir := t.TempDir()
	s := newFileStore(dir, storage.NewMapPieceCompletion())
	defer s.Close()
	info, ih := storeInfo(t)
	ts, err := s.OpenTorrent(context.Background(), info, ih)
	if err != nil {
		t.Fatal(err)
	}
	// The layout is the library's: <base>/<infohash>/<name>/<path>.
	if _, err := os.Stat(filepath.Join(dir, ih.HexString(), "Album", "empty.txt")); err != nil {
		t.Errorf("zero-length file: %v", err)
	}
	p1 := ts.Piece(info.Piece(1))
	if c := p1.Completion(); c.Complete {
		t.Errorf("new piece: %+v", c)
	}
	// Nothing on disk yet: a read is EOF, not an error.
	if n, err := p1.ReadAt(make([]byte, 10), 0); n != 0 || !errors.Is(err, io.EOF) {
		t.Errorf("read of nothing: %d %v", n, err)
	}
	data := bytes.Repeat([]byte("piece one! "), 12)[:128]
	if n, err := p1.WriteAt(data, 0); err != nil || n != 128 {
		t.Fatalf("write: %d %v", n, err)
	}
	got := make([]byte, 128)
	if n, err := p1.ReadAt(got, 0); err != nil || n != 128 || !bytes.Equal(got, data) {
		t.Fatalf("read back: %d %v %q", n, err, got)
	}
	// The bytes landed in both files, at the right places.
	f1, _ := os.ReadFile(filepath.Join(dir, ih.HexString(), "Album", "01.flac"))
	f2, _ := os.ReadFile(filepath.Join(dir, ih.HexString(), "Album", "02.flac"))
	if len(f1) != 200 || !bytes.Equal(f1[128:], data[:72]) || len(f2) != 56 || !bytes.Equal(f2, data[72:]) {
		t.Errorf("on disk: %d and %d bytes", len(f1), len(f2))
	}
	if err := p1.MarkComplete(); err != nil {
		t.Fatal(err)
	}
	if c := p1.Completion(); !c.Complete {
		t.Errorf("marked complete: %+v", c)
	}
	// The last piece says complete but its file is short: put right.
	p2 := ts.Piece(info.Piece(2))
	if err := p2.MarkComplete(); err != nil {
		t.Fatal(err)
	}
	if c := p2.Completion(); c.Complete {
		t.Errorf("a short file counted as complete: %+v", c)
	}
	// The files stay open between calls, and close with the torrent, so
	// that the directory can go.
	if len(s.open) != 2 {
		t.Errorf("%d files open, 2 expected", len(s.open))
	}
	if err := ts.Close(); err != nil {
		t.Fatal(err)
	}
	if len(s.open) != 0 {
		t.Errorf("%d files open after the torrent closed", len(s.open))
	}
	if err := os.RemoveAll(filepath.Join(dir, ih.HexString())); err != nil {
		t.Errorf("remove: %v", err)
	}
}

func TestFileStoreClosesIdleAndSurplus(t *testing.T) {
	s := newFileStore(t.TempDir(), storage.NewMapPieceCompletion())
	defer s.Close()
	info, ih := storeInfo(t)
	ts, err := s.OpenTorrent(context.Background(), info, ih)
	if err != nil {
		t.Fatal(err)
	}
	p0 := ts.Piece(info.Piece(0))
	if _, err := p0.WriteAt(make([]byte, 128), 0); err != nil {
		t.Fatal(err)
	}
	// Nothing in use: the eviction may close it; busy, it may not.
	s.mu.Lock()
	s.evictLocked()
	n := len(s.open)
	s.mu.Unlock()
	if n != 0 {
		t.Errorf("idle file not evicted: %d open", n)
	}
	f, err := s.acquire(p0.(*storePiece).t.files[0].path, true)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.evictLocked()
	n = len(s.open)
	s.mu.Unlock()
	if n != 1 || f == nil {
		t.Errorf("a file in use was evicted: %d open", n)
	}
}

// The library's storage against ours, writing a torrent in chunks of 16 KiB
// as a swarm does: go test ./internal/engine -run xxx -bench Storage
func BenchmarkStorageWrites(b *testing.B) {
	info := &metainfo.Info{Name: "Album", PieceLength: 1 << 20, Files: []metainfo.FileInfo{{Path: []string{"01.flac"}, Length: 64 << 20}}}
	info.Pieces = make([]byte, 64*20)
	enc, _ := bencode.Marshal(info)
	ih := metainfo.HashBytes(enc)
	chunk := make([]byte, 16<<10)
	run := func(b *testing.B, open func(dir string) storage.ClientImplCloser) {
		dir := b.TempDir()
		cl := open(dir)
		defer cl.Close()
		ts, err := cl.OpenTorrent(context.Background(), info, ih)
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { _ = ts.Close() })
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			p := ts.Piece(info.Piece(i % 64))
			if _, err := p.WriteAt(chunk, int64(i%64)<<14); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.Run("library", func(b *testing.B) {
		run(b, func(dir string) storage.ClientImplCloser {
			return storage.NewFileOpts(storage.NewFileClientOpts{ClientBaseDir: dir, PieceCompletion: storage.NewMapPieceCompletion(),
				TorrentDirMaker: func(base string, _ *metainfo.Info, ih metainfo.Hash) string {
					return filepath.Join(base, ih.HexString())
				}})
		})
	})
	b.Run("ours", func(b *testing.B) {
		run(b, func(dir string) storage.ClientImplCloser { return newFileStore(dir, storage.NewMapPieceCompletion()) })
	})
}
