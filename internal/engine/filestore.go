package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	g "github.com/anacrolix/generics"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/segments"
	"github.com/anacrolix/torrent/storage"
)

// fileStore keeps the torrents' files on disk laid out as the library's own
// file storage does, <DataDir>/<infohash>/<name>/<path>, with one
// difference: the files stay open. The library opens and closes a file for
// every chunk of 16 KiB it writes or reads, and on Windows a close is slow
// and wakes the antivirus: that took nearly all the CPU of a download. Here
// a file is opened once and closed when it has been idle for a while, when
// too many are open, or when its torrent is closed, so that its directory
// can be deleted.
type fileStore struct {
	base       string
	completion storage.PieceCompletion

	mu   sync.Mutex
	open map[string]*openFile
	stop chan struct{}
	wg   sync.WaitGroup

	failWrites atomic.Int32 // tests: so many next writes fail
}

var errWriteFailed = errors.New("write failed (test)")

type openFile struct {
	f     *os.File
	used  time.Time
	inUse int // readers and writers at the moment; not closed while any
}

const (
	storeMaxOpen = 512              // files open at most, the least recently used go first
	storeIdle    = 90 * time.Second // a file untouched this long is closed
)

func newFileStore(base string, completion storage.PieceCompletion) *fileStore {
	s := &fileStore{base: base, completion: completion, open: map[string]*openFile{}, stop: make(chan struct{})}
	s.wg.Add(1)
	go s.janitor()
	return s
}

var _ storage.ClientImplCloser = (*fileStore)(nil)

// OpenTorrent is the storage of one torrent; the directory is not made
// before something is written to it.
func (s *fileStore) OpenTorrent(ctx context.Context, info *metainfo.Info, ih metainfo.Hash) (storage.TorrentImpl, error) {
	t, err := s.torrent(info, ih)
	if err != nil {
		return storage.TorrentImpl{}, err
	}
	for i, fi := range info.UpvertedFiles() {
		p := t.files[i].path
		if fi.Length == 0 {
			// Nothing is ever written to it, so it would not appear otherwise.
			if err := os.MkdirAll(filepath.Dir(p), 0o777); err != nil {
				return storage.TorrentImpl{}, err
			}
			f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o666)
			if err != nil {
				return storage.TorrentImpl{}, err
			}
			f.Close()
		}
	}
	return storage.TorrentImpl{Piece: t.piece, Close: t.close}, nil
}

// storePaths are where the files of a torrent lie on disk.
func storePaths(base string, info *metainfo.Info, ih metainfo.Hash) ([]string, error) {
	dir := filepath.Join(base, ih.HexString())
	up := info.UpvertedFiles()
	out := make([]string, 0, len(up))
	for i, fi := range up {
		var parts []string
		if info.BestName() != metainfo.NoName {
			parts = append(parts, info.BestName())
		}
		parts = append(parts, fi.BestPath()...)
		p := filepath.Join(dir, filepath.Join(parts...))
		if rel, err := filepath.Rel(dir, p); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return nil, fmt.Errorf("file %d: path %q leaves %q", i, p, dir)
		}
		out = append(out, p)
	}
	return out, nil
}

// torrent is the storage of a torrent, nothing made on disk.
func (s *fileStore) torrent(info *metainfo.Info, ih metainfo.Hash) (*storeTorrent, error) {
	paths, err := storePaths(s.base, info, ih)
	if err != nil {
		return nil, err
	}
	t := &storeTorrent{s: s, hash: ih, dir: filepath.Join(s.base, ih.HexString()), files: make([]storeFile, len(paths))}
	for i, fi := range info.UpvertedFiles() {
		t.files[i] = storeFile{path: paths[i], length: fi.Length}
	}
	var extents []segments.Extent
	for _, fi := range info.UpvertedFiles() {
		extents = append(extents, segments.Extent{Start: fi.TorrentOffset, Length: fi.Length})
	}
	t.index = segments.NewIndexFromSegments(extents)
	return t, nil
}

// have is which pieces of a torrent are on disk and verified, checked as
// Completion does, with each file's size taken once.
func (s *fileStore) have(info *metainfo.Info, ih metainfo.Hash) []bool {
	out := make([]bool, info.NumPieces())
	t, err := s.torrent(info, ih)
	if err != nil {
		return out
	}
	sizes := make([]int64, len(t.files))
	for i, f := range t.files {
		sizes[i] = -1
		if st, err := os.Stat(f.path); err == nil {
			sizes[i] = st.Size()
		}
	}
	for i := range out {
		c, err := s.completion.Get(metainfo.PieceKey{InfoHash: ih, Index: i})
		if err != nil || !c.Complete {
			continue
		}
		p := info.Piece(i)
		covered := true
		locate(t.index, segments.Extent{Start: p.Offset(), Length: p.Length()}, func(fi int, e segments.Extent) bool {
			covered = sizes[fi] >= e.Start+e.Length
			return covered
		})
		out[i] = covered
	}
	return out
}

// Close closes every file and the piece completion.
func (s *fileStore) Close() error {
	close(s.stop)
	s.wg.Wait()
	s.mu.Lock()
	for p, of := range s.open {
		of.f.Close()
		delete(s.open, p)
	}
	s.mu.Unlock()
	return s.completion.Close()
}

// janitor closes the files nobody has touched for storeIdle.
func (s *fileStore) janitor() {
	defer s.wg.Done()
	tick := time.NewTicker(storeIdle / 3)
	defer tick.Stop()
	for {
		select {
		case <-s.stop:
			return
		case now := <-tick.C:
			s.mu.Lock()
			for p, of := range s.open {
				if of.inUse == 0 && now.Sub(of.used) >= storeIdle {
					of.f.Close()
					delete(s.open, p)
				}
			}
			s.mu.Unlock()
		}
	}
}

// acquire gives the open file at path, opening it if need be; with create
// the file is made, else a missing one is os.ErrNotExist. Pair with release.
func (s *fileStore) acquire(path string, create bool) (*os.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if of, ok := s.open[path]; ok {
		of.used, of.inUse = time.Now(), of.inUse+1
		return of.f, nil
	}
	flag := os.O_RDWR
	if create {
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			return nil, err
		}
		flag |= os.O_CREATE
	}
	f, err := os.OpenFile(path, flag, 0o666)
	if err != nil {
		return nil, err
	}
	if len(s.open) >= storeMaxOpen {
		s.evictLocked()
	}
	s.open[path] = &openFile{f: f, used: time.Now(), inUse: 1}
	return f, nil
}

func (s *fileStore) release(path string) {
	s.mu.Lock()
	if of, ok := s.open[path]; ok {
		of.inUse--
	}
	s.mu.Unlock()
}

// evictLocked closes the least recently used file nobody is using now.
func (s *fileStore) evictLocked() {
	var oldest string
	var at time.Time
	for p, of := range s.open {
		if of.inUse == 0 && (oldest == "" || of.used.Before(at)) {
			oldest, at = p, of.used
		}
	}
	if oldest != "" {
		s.open[oldest].f.Close()
		delete(s.open, oldest)
	}
}

// forget closes the open files under dir: the torrent is closed, and its
// directory may be about to go.
func (s *fileStore) forget(dir string) {
	prefix := dir + string(os.PathSeparator)
	s.mu.Lock()
	for p, of := range s.open {
		if strings.HasPrefix(p, prefix) {
			of.f.Close()
			delete(s.open, p)
		}
	}
	s.mu.Unlock()
}

// locate calls f with each file of an index under extent e and the part
// of e in it, in order, until f returns false.
func locate(idx segments.Index, e segments.Extent, f func(int, segments.Extent) bool) {
	for i, fe := range idx.LocateIter(e) {
		if !f(i, fe) {
			return
		}
	}
}

// storeTorrent is one torrent's files as one span of bytes.
type storeTorrent struct {
	s     *fileStore
	hash  metainfo.Hash
	dir   string
	files []storeFile
	index segments.Index
}

type storeFile struct {
	path   string
	length int64
}

func (t *storeTorrent) piece(p metainfo.Piece) storage.PieceImpl {
	return &storePiece{t: t, p: p}
}

func (t *storeTorrent) close() error {
	t.s.forget(t.dir)
	return nil
}

// flush syncs the files under bytes [off, off+n) of the torrent that are
// open; one never written has nothing to sync.
func (t *storeTorrent) flush(off, n int64) error {
	var err error
	for i := range t.index.LocateIter(segments.Extent{Start: off, Length: n}) {
		f := t.files[i]
		t.s.mu.Lock()
		of, ok := t.s.open[f.path]
		if ok {
			of.inUse++
		}
		t.s.mu.Unlock()
		if !ok {
			continue
		}
		err = errors.Join(err, of.f.Sync())
		t.s.release(f.path)
	}
	return err
}

// readAt reads from the torrent's span. A missing or short file reads as
// far as it goes and then io.EOF, as in the library's storage.
func (t *storeTorrent) readAt(b []byte, off int64) (n int, err error) {
	locate(t.index, segments.Extent{Start: off, Length: int64(len(b))}, func(i int, e segments.Extent) bool {
		n1, err1 := t.readFile(t.files[i], b[:e.Length], e.Start)
		n += n1
		b = b[n1:]
		err = err1
		return err == nil
	})
	if len(b) != 0 && err == nil {
		err = io.EOF
	}
	return n, err
}

func (t *storeTorrent) readFile(sf storeFile, b []byte, off int64) (n int, err error) {
	f, err := t.s.acquire(sf.path, false)
	if errors.Is(err, os.ErrNotExist) {
		return 0, io.EOF
	}
	if err != nil {
		return 0, err
	}
	defer t.s.release(sf.path)
	if int64(len(b)) > sf.length-off {
		b = b[:sf.length-off]
	}
	for off < sf.length && len(b) != 0 {
		n1, err1 := f.ReadAt(b, off)
		b = b[n1:]
		n += n1
		off += int64(n1)
		if n1 == 0 {
			err = err1
			break
		}
	}
	return n, err
}

func (t *storeTorrent) writeAt(p []byte, off int64) (n int, err error) {
	if t.s.failWrites.Load() > 0 && t.s.failWrites.Add(-1) >= 0 {
		return 0, errWriteFailed
	}
	locate(t.index, segments.Extent{Start: off, Length: int64(len(p))}, func(i int, e segments.Extent) bool {
		sf := t.files[i]
		var f *os.File
		if f, err = t.s.acquire(sf.path, true); err != nil {
			return false
		}
		var n1 int
		n1, err = f.WriteAt(p[:e.Length], e.Start)
		t.s.release(sf.path)
		n += n1
		p = p[n1:]
		if err == nil && int64(n1) != e.Length {
			err = io.ErrShortWrite
		}
		return err == nil
	})
	return n, err
}

// storePiece is one piece of a storeTorrent, as the library reads and
// writes it.
type storePiece struct {
	t *storeTorrent
	p metainfo.Piece
}

func (p *storePiece) key() metainfo.PieceKey {
	return metainfo.PieceKey{InfoHash: p.t.hash, Index: p.p.Index()}
}

func (p *storePiece) ReadAt(b []byte, off int64) (int, error) {
	if off >= p.p.Length() {
		return 0, io.EOF
	}
	if int64(len(b)) > p.p.Length()-off {
		b = b[:p.p.Length()-off]
	}
	return p.t.readAt(b, p.p.Offset()+off)
}

func (p *storePiece) WriteAt(b []byte, off int64) (int, error) {
	if int64(len(b)) > p.p.Length()-off {
		return 0, io.ErrShortWrite
	}
	return p.t.writeAt(b, p.p.Offset()+off)
}

// MarkComplete syncs the piece's files first: a piece marked complete
// must be on disk after a crash.
func (p *storePiece) MarkComplete() error {
	if err := p.t.flush(p.p.Offset(), p.p.Length()); err != nil {
		return err
	}
	return p.t.s.completion.Set(p.key(), g.Some(true))
}

func (p *storePiece) MarkNotComplete() error { return p.t.s.completion.Set(p.key(), g.Some(false)) }

// Completion is what the piece completion says, checked against the files:
// one that says complete over a file too short was wrong, and is put right.
func (p *storePiece) Completion() storage.Completion {
	c, err := p.t.s.completion.Get(p.key())
	if err != nil {
		slog.Warn("piece completion", "torrent", p.t.hash.HexString(), "piece", p.p.Index(), "err", err)
		c.Ok = false
		return c
	}
	if !c.Complete {
		return c
	}
	covered := true
	locate(p.t.index, segments.Extent{Start: p.p.Offset(), Length: p.p.Length()}, func(i int, e segments.Extent) bool {
		st, err := os.Stat(p.t.files[i].path)
		if err != nil || st.Size() < e.Start+e.Length {
			covered = false
		}
		return covered
	})
	if !covered {
		c.Complete = false
		if err := p.t.s.completion.Set(p.key(), g.Some(false)); err != nil {
			slog.Warn("piece completion", "torrent", p.t.hash.HexString(), "piece", p.p.Index(), "err", err)
		}
	}
	return c
}
