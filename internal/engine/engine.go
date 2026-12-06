// Package engine is the only place that talks to anacrolix/torrent. The rest of
// the code sees info hashes, file indexes and io.ReadSeekClosers.
package engine

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"golang.org/x/time/rate"

	"torrent-audio-stream/internal/domain"
)

var ErrUnknownTorrent = errors.New("unknown torrent")

type Config struct {
	DataDir    string
	ListenHost string // "" means all interfaces
	ListenPort int    // 0 picks a free port

	DownloadLimit int64 // bytes per second, 0 = unlimited
	UploadLimit   int64 // bytes per second, 0 = unlimited

	// For tests and closed networks.
	NoDHT           bool
	DisableTrackers bool
	NoPortMapping   bool

	// Readahead is how far ahead of the reading position pieces are prioritised.
	Readahead int64
	// NarrowPieces is how many pieces of the torrent playing are under way
	// at a time, see Narrow; 0 means 2.
	NarrowPieces int
}

const defaultReadahead = 4 << 20 // ~35 s of 16/44 FLAC

type Engine struct {
	cfg     Config
	tc      *torrent.ClientConfig // the library reads MaxUnverifiedBytes from it, see Narrow
	cl      *torrent.Client
	storage storage.ClientImplCloser
	watch   *peerWatch

	wakeMu   sync.Mutex // one Rest or wake at a time
	mu       sync.Mutex
	torrents map[string]*torrent.Torrent
	resting  map[string]*resting
	prios    map[string]map[int]domain.Priority // info hash -> file index -> priority set
	edges    map[string]map[int]edgeReq         // info hash -> file index -> request
	conns    map[string]int                     // info hash -> SetMaxConns
	readers  map[string]int                     // info hash -> readers open
	used     map[string]time.Time               // info hash -> a reader last opened or closed
	base     map[string]counters                // info hash -> counters before the last wake
}

// startUnverified is how many bytes of pieces are under way at a time until
// something plays: two pieces of 2 MiB, the commonest size; see Narrow.
const startUnverified = 4 << 20

func New(cfg Config) (*Engine, error) {
	tc := torrent.NewDefaultClientConfig()
	tc.DataDir = cfg.DataDir
	// Each torrent's files go under <DataDir>/<infohash>/, so that deleting a
	// release is removing one directory and two torrents with the same name
	// never share files.
	completion, err := storage.NewDefaultPieceCompletionForDir(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("piece completion: %w", err)
	}
	st := newFileStore(cfg.DataDir, completion)
	tc.DefaultStorage = st
	tc.MaxUnverifiedBytes = startUnverified
	tc.Seed = true
	tc.ListenPort = cfg.ListenPort
	if cfg.ListenHost != "" {
		host := cfg.ListenHost
		tc.ListenHost = func(string) string { return host }
		if ip := net.ParseIP(host); ip != nil && ip.To4() != nil {
			tc.DisableIPv6 = true
		}
	}
	if cfg.DownloadLimit > 0 {
		tc.DownloadRateLimiter = rate.NewLimiter(rate.Limit(cfg.DownloadLimit), int(max(cfg.DownloadLimit, 1<<16)))
	}
	if cfg.UploadLimit > 0 {
		tc.UploadRateLimiter = rate.NewLimiter(rate.Limit(cfg.UploadLimit), int(max(cfg.UploadLimit, 1<<16)))
	}
	tc.NoDHT = cfg.NoDHT
	tc.DisableTrackers = cfg.DisableTrackers
	tc.NoDefaultPortForwarding = cfg.NoPortMapping
	watch := newPeerWatch()
	watch.install(&tc.Callbacks)
	if cfg.Readahead <= 0 {
		cfg.Readahead = defaultReadahead
	}

	cl, err := NewClient(tc)
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("torrent client: %w", err)
	}
	return &Engine{cfg: cfg, tc: tc, cl: cl, storage: st, watch: watch,
		torrents: map[string]*torrent.Torrent{}, resting: map[string]*resting{},
		prios: map[string]map[int]domain.Priority{}, edges: map[string]map[int]edgeReq{},
		conns: map[string]int{}, readers: map[string]int{}, used: map[string]time.Time{},
		base: map[string]counters{}}, nil
}

func (e *Engine) Close() error {
	errs := e.cl.Close()
	// The client closes only storage it created itself.
	errs = append(errs, e.storage.Close())
	return errors.Join(errs...)
}

// WriteStatus writes the library's human-readable status of the client and
// every torrent: peers, their choke state and rates, pieces. For debugging.
func (e *Engine) WriteStatus(w io.Writer) { e.cl.WriteStatus(w) }

// Port is the BitTorrent listen port actually in use.
func (e *Engine) Port() int { return e.cl.LocalPort() }

// Add registers a source and returns its info hash without waiting for metadata.
// Nothing is downloaded until priorities are set or a reader is opened.
func (e *Engine) Add(src domain.Source) (string, error) {
	var (
		t   *torrent.Torrent
		err error
	)
	switch src.Kind {
	case domain.SourceMagnet:
		t, err = e.cl.AddMagnet(src.Magnet)
	case domain.SourceTorrent:
		var mi *metainfo.MetaInfo
		mi, err = metainfo.Load(bytes.NewReader(src.Torrent))
		if err != nil {
			return "", fmt.Errorf("%w: %w", domain.ErrBadSource, err)
		}
		e.moveLegacy(mi)
		t, err = e.cl.AddTorrent(mi)
	default:
		return "", domain.ErrBadSource
	}
	if err != nil {
		return "", err
	}
	hash := t.InfoHash().HexString()
	e.mu.Lock()
	if _, ok := e.torrents[hash]; ok {
		e.mu.Unlock() // added again: the library gave the one it has
		return hash, nil
	}
	if _, ok := e.resting[hash]; ok {
		// Already known, resting: the library gave the torrent it has, a
		// new one, which the resting one replaces.
		e.mu.Unlock()
		t.Drop()
		return hash, nil
	}
	e.torrents[hash] = t
	e.mu.Unlock()
	t.SetOnWriteChunkError(onWriteError(hash))
	go watchStalls(t)
	return hash, nil
}

// onWriteError replaces the library's handler of a chunk that could not be
// written to disk, say a file another program holds. That one disallows the
// torrent's downloading for good, and (v1.58.1 to v1.62.0) a reader waiting on such a
// torrent never returns and spins (reader.waitAvailable does not leave its
// loop on that flag): a few saves waiting on one release took two cores.
// The library has already asked for the chunk again, so here it is only
// logged, at most once a minute.
func onWriteError(hash string) func(error) {
	var (
		mu     sync.Mutex
		last   time.Time
		failed int
	)
	return func(err error) {
		mu.Lock()
		failed++
		if time.Since(last) < time.Minute {
			mu.Unlock()
			return
		}
		n := failed
		failed, last = 0, time.Now()
		mu.Unlock()
		slog.Warn("write chunk", "torrent", hash, "err", err, "failed", n)
	}
}

// moveLegacy moves a torrent's files from the layout of v0.1, <DataDir>/<name>,
// to <DataDir>/<infohash>/<name>, so that they are not downloaded again.
// Only .torrent sources: for a magnet the name is not known before metadata,
// when the storage is already open.
func (e *Engine) moveLegacy(mi *metainfo.MetaInfo) {
	info, err := mi.UnmarshalInfo()
	if err != nil || info.BestName() == metainfo.NoName {
		return
	}
	name := info.BestName()
	if !filepath.IsLocal(name) {
		return
	}
	hash := mi.HashInfoBytes().HexString()
	from := filepath.Join(e.cfg.DataDir, name)
	to := filepath.Join(e.cfg.DataDir, hash, name)
	if _, err := os.Stat(from); err != nil {
		return
	}
	if _, err := os.Stat(to); err == nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		slog.Warn("move legacy files", "torrent", hash, "err", err)
		return
	}
	if err := os.Rename(from, to); err != nil {
		slog.Warn("move legacy files", "torrent", hash, "err", err)
		return
	}
	slog.Info("moved files to the per-infohash layout", "torrent", hash, "from", from, "to", to)
}

// lookup finds a torrent in the client or resting, without waking it.
func (e *Engine) lookup(hash string) (*torrent.Torrent, *resting, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if t, ok := e.torrents[hash]; ok {
		return t, nil, nil
	}
	if r, ok := e.resting[hash]; ok {
		return nil, r, nil
	}
	return nil, nil, ErrUnknownTorrent
}

// get finds a torrent in the client, waking it if it rests.
func (e *Engine) get(hash string) (*torrent.Torrent, error) {
	t, r, err := e.lookup(hash)
	if err != nil || r == nil {
		return t, err
	}
	return e.wake(hash)
}

// WaitInfo blocks until the torrent's metadata is known.
func (e *Engine) WaitInfo(ctx context.Context, hash string) error {
	t, r, err := e.lookup(hash)
	if err != nil || r != nil {
		return err
	}
	select {
	case <-t.GotInfo():
		return nil
	case <-t.Closed():
		return ErrUnknownTorrent
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Name is the torrent name; empty until metadata is known.
func (e *Engine) Name(hash string) string {
	t, r, err := e.lookup(hash)
	switch {
	case err != nil:
		return ""
	case r != nil:
		return r.name
	case t.Info() == nil:
		return ""
	}
	return t.Name()
}

// Files lists the torrent's files. Requires metadata.
func (e *Engine) Files(hash string) ([]domain.FileInfo, error) {
	if _, r, err := e.lookup(hash); r != nil {
		out := make([]domain.FileInfo, len(r.files))
		for i, f := range r.files {
			out[i] = f.info
		}
		return out, err
	}
	t, err := e.file0(hash)
	if err != nil {
		return nil, err
	}
	files := t.Files()
	out := make([]domain.FileInfo, len(files))
	for i, f := range files {
		out[i] = domain.FileInfo{Index: i, Path: f.DisplayPath(), Length: f.Length(),
			Pad: strings.Contains(f.FileInfo().Attr, "p")}
	}
	return out, nil
}

func (e *Engine) file0(hash string) (*torrent.Torrent, error) {
	t, err := e.get(hash)
	if err != nil {
		return nil, err
	}
	if t.Info() == nil {
		return nil, errors.New("metadata not available yet")
	}
	return t, nil
}

func (e *Engine) file(hash string, idx int) (*torrent.File, error) {
	t, err := e.file0(hash)
	if err != nil {
		return nil, err
	}
	files := t.Files()
	if idx < 0 || idx >= len(files) {
		return nil, fmt.Errorf("file %d out of range (%d files)", idx, len(files))
	}
	return files[idx], nil
}

// edgeReq is a request to prioritise the edges of a file: the pieces covering
// its first headBytes, where the stream header and embedded art are, its
// last piece, where players look for APE/ID3v1 tags before playing, and the
// pieces from where each track about to play starts in it. Sizes are in
// bytes so that a torrent with 8 MiB pieces does not fetch 4 pieces ahead
// for every upcoming track.
type edgeReq struct {
	prio       domain.Priority
	headBytes  int64
	starts     []int64
	startBytes int64
}

// edgePieces returns the pieces covered by an edge request on a file.
func edgePieces(f fileGeom, req edgeReq) []int {
	begin, end := f.begin(), f.end()
	pieceLen := f.pieceLen
	headPieces := 1
	if pieceLen > 0 && req.headBytes > pieceLen {
		headPieces = int((req.headBytes + pieceLen - 1) / pieceLen)
	}
	var out []int
	for i := begin; i < end && i < begin+headPieces; i++ {
		out = append(out, i)
	}
	if last := end - 1; last >= begin+headPieces {
		out = append(out, last)
	}
	if pieceLen <= 0 {
		return out
	}
	for _, s := range req.starts {
		if s < 0 || s >= f.length {
			continue
		}
		stop := min(s+max(req.startBytes, 1), f.length)
		first := int((f.offset + s) / pieceLen)
		last := int((f.offset + stop - 1) / pieceLen)
		for i := max(first, begin); i <= last && i < end; i++ {
			if !slices.Contains(out, i) {
				out = append(out, i)
			}
		}
	}
	return out
}

// SetPriority sets the priority of the whole file and, separately, of its
// edges; see SetPlan.
func (e *Engine) SetPriority(hash string, idx int, file domain.Priority, edges domain.Priority, headBytes int64) error {
	return e.SetPlan(hash, idx, domain.FilePlan{File: file, Edges: edges, Head: headBytes})
}

// SetPlan sets the priority of the whole file and, separately, of its edges
// (see edgeReq). The effective priority of a piece is the maximum of its files'
// priorities, the edge requests covering it and any reader positioned on it.
func (e *Engine) SetPlan(hash string, idx int, plan domain.FilePlan) error {
	edges := plan.Edges
	req := edgeReq{prio: edges, headBytes: plan.Head, starts: plan.Starts, startBytes: plan.StartBytes}
	if _, r, err := e.lookup(hash); r != nil {
		if err := r.file(idx); err != nil {
			return err
		}
		if !r.wants(idx, plan.File, req) {
			// Nothing to fetch: kept for when it wakes.
			e.mu.Lock()
			e.record(hash, idx, plan.File, req)
			e.mu.Unlock()
			return nil
		}
	} else if err != nil {
		return err
	}
	f, err := e.file(hash, idx)
	if err != nil {
		return err
	}
	f.SetPriority(toLib(plan.File))

	e.mu.Lock()
	defer e.mu.Unlock()
	old, hadOld := e.record(hash, idx, plan.File, req)
	// Pieces whose priority may change: the old edges and the new ones.
	touched := map[int]bool{}
	if hadOld {
		for _, p := range edgePieces(geomOf(f), old) {
			touched[p] = true
		}
	}
	if edges != domain.PriorityNone {
		for _, p := range edgePieces(geomOf(f), req) {
			touched[p] = true
		}
	}

	// A piece at a file boundary is shared with the neighbouring file, so its
	// priority is the maximum over every file's edge request that covers it.
	t := f.Torrent()
	files := t.Files()
	for p := range touched {
		prio := domain.PriorityNone
		for fi, req := range e.edges[hash] {
			if fi < 0 || fi >= len(files) || req.prio <= prio {
				continue
			}
			for _, q := range edgePieces(geomOf(files[fi]), req) {
				if q == p {
					prio = req.prio
					break
				}
			}
		}
		t.Piece(p).SetPriority(toLib(prio))
	}
	return nil
}

// record keeps a file's plan, returning the edge request it replaces.
// Caller holds mu.
func (e *Engine) record(hash string, idx int, file domain.Priority, req edgeReq) (edgeReq, bool) {
	prios := e.prios[hash]
	if prios == nil {
		prios = map[int]domain.Priority{}
		e.prios[hash] = prios
	}
	if file == domain.PriorityNone {
		delete(prios, idx)
	} else {
		prios[idx] = file
	}
	reqs := e.edges[hash]
	if reqs == nil {
		reqs = map[int]edgeReq{}
		e.edges[hash] = reqs
	}
	old, ok := reqs[idx]
	if req.prio == domain.PriorityNone {
		delete(reqs, idx)
	} else {
		reqs[idx] = req
	}
	return old, ok
}

func toLib(p domain.Priority) torrent.PiecePriority {
	switch p {
	case domain.PriorityHigh:
		return torrent.PiecePriorityHigh
	case domain.PriorityNormal:
		return torrent.PiecePriorityNormal
	default:
		return torrent.PiecePriorityNone
	}
}

// Open returns a reader over one file. Reads block until data arrives or ctx is
// done; only hash-verified pieces are returned, so bytes are exactly the
// original file. The reader moves download priority to wherever it reads.
func (e *Engine) Open(ctx context.Context, hash string, idx int) (io.ReadSeekCloser, int64, error) {
	return e.open(ctx, hash, idx, e.cfg.Readahead)
}

// OpenNear is Open without readahead, for short reads at scattered places:
// only the pieces a read touches are downloaded, so they come first.
func (e *Engine) OpenNear(ctx context.Context, hash string, idx int) (io.ReadSeekCloser, int64, error) {
	return e.open(ctx, hash, idx, 0)
}

func (e *Engine) open(ctx context.Context, hash string, idx int, ahead int64) (io.ReadSeekCloser, int64, error) {
	f, done, err := e.acquire(hash, idx)
	if err != nil {
		return nil, 0, err
	}
	r := f.NewReader()
	r.SetReadahead(ahead)
	return &fileReader{ctx: ctx, r: r, length: f.Length(), done: done, rested: e.rested(hash, f.Torrent())}, f.Length(), nil
}

// acquire is a file of a torrent in the client, woken if need be, counted
// as in use, so that it does not rest, until done is called.
func (e *Engine) acquire(hash string, idx int) (*torrent.File, func(), error) {
	for {
		e.mu.Lock()
		_, live := e.torrents[hash]
		if live {
			e.readers[hash]++
			e.used[hash] = time.Now()
		}
		e.mu.Unlock()
		if live {
			break
		}
		if _, err := e.wake(hash); err != nil {
			return nil, nil, err
		}
	}
	var once sync.Once
	done := func() {
		once.Do(func() {
			e.mu.Lock()
			e.readers[hash]--
			e.used[hash] = time.Now()
			e.mu.Unlock()
		})
	}
	f, err := e.file(hash, idx)
	if err != nil {
		done()
		return nil, nil, err
	}
	return f, done, nil
}

// fileReader binds reads to a context and clamps them to the file's length.
// The clamp works around anacrolix/torrent v1.58.1, where a file reader does not limit
// a read to the bytes left in the file, so the last read of a file returns
// bytes of the next file in the torrent if those are already downloaded.
// v1.62.0 clamps by itself; this one stays, should that come back.
type fileReader struct {
	ctx    context.Context
	r      torrent.Reader
	pos    int64
	length int64
	done   func()      // the engine's count of readers
	rested func() bool // whether the torrent was put to rest under the reader
}

func (c *fileReader) Read(p []byte) (int, error) {
	left := c.length - c.pos
	if left <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > left {
		p = p[:left]
	}
	n, err := c.r.ReadContext(c.ctx, p)
	c.pos += int64(n)
	if err != nil && c.rested != nil && c.rested() {
		err = fmt.Errorf("%w: %w", ErrRested, err)
	}
	return n, err
}

func (c *fileReader) Seek(off int64, whence int) (int64, error) {
	pos, err := c.r.Seek(off, whence)
	if err == nil {
		c.pos = pos
	}
	return pos, err
}

func (c *fileReader) Close() error {
	if c.done != nil {
		c.done()
	}
	return c.r.Close()
}

// MetaInfo returns the torrent's metainfo as a .torrent file. Requires metadata.
func (e *Engine) MetaInfo(hash string) ([]byte, error) {
	if _, r, _ := e.lookup(hash); r != nil {
		return r.mi, nil
	}
	t, err := e.file0(hash)
	if err != nil {
		return nil, err
	}
	mi := t.Metainfo()
	var buf bytes.Buffer
	if err := mi.Write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// StopDownload sets every file of the torrent to None. Pieces already on disk
// keep being seeded; an open reader still fetches what it reads.
func (e *Engine) StopDownload(hash string) error {
	files, err := e.Files(hash)
	if err != nil {
		return err
	}
	for i := range files {
		if err := e.SetPriority(hash, i, domain.PriorityNone, domain.PriorityNone, 0); err != nil {
			return err
		}
	}
	return nil
}

// SetMaxConns caps the peers a torrent keeps connected; 0 puts the client's
// default back. A release that only seeds needs a few, and a few hundred of
// them with the default each would keep the machine busy for nobody. It
// returns the cap in force before.
func (e *Engine) SetMaxConns(hash string, n int) (int, error) {
	t, r, err := e.lookup(hash)
	if err != nil {
		return 0, err
	}
	if n <= 0 {
		n = e.tc.EstablishedConnsPerTorrent
	}
	e.mu.Lock()
	old, ok := e.conns[hash]
	e.conns[hash] = n
	e.mu.Unlock()
	if r != nil {
		if !ok {
			old = e.tc.EstablishedConnsPerTorrent
		}
		return old, nil
	}
	return t.SetMaxEstablishedConns(n), nil
}

// DownloadAll sets every file of the torrent to Normal, leaving the edges
// as they are: the whole release is fetched in the background.
func (e *Engine) DownloadAll(hash string) error {
	files, err := e.Files(hash)
	if err != nil {
		return err
	}
	e.mu.Lock()
	edges := maps.Clone(e.edges[hash])
	e.mu.Unlock()
	for i := range files {
		req := edges[i]
		if err := e.SetPlan(hash, i, domain.FilePlan{File: domain.PriorityNormal, Edges: req.prio,
			Head: req.headBytes, Starts: req.starts, StartBytes: req.startBytes}); err != nil {
			return err
		}
	}
	return nil
}

// Delete drops the torrent and removes its files from disk.
func (e *Engine) Delete(hash string) error {
	// The hash names the directory to remove: never let it be anything else.
	if b, err := hex.DecodeString(hash); err != nil || len(b) != 20 {
		return fmt.Errorf("bad info hash %q", hash)
	}
	e.mu.Lock()
	t, ok := e.torrents[hash]
	e.mu.Unlock()
	e.Drop(hash)
	if ok {
		<-t.Closed()
	}
	// On Windows a file stays locked for a moment after the torrent is
	// closed, while the storage releases its handles.
	dir := filepath.Join(e.cfg.DataDir, hash)
	var err error
	for range 50 {
		if err = os.RemoveAll(dir); err == nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

// Drop stops the torrent and forgets it. Downloaded data stays on disk.
func (e *Engine) Drop(hash string) {
	e.mu.Lock()
	t, ok := e.torrents[hash]
	delete(e.torrents, hash)
	delete(e.resting, hash)
	delete(e.prios, hash)
	delete(e.edges, hash)
	delete(e.conns, hash)
	delete(e.used, hash)
	delete(e.base, hash)
	e.mu.Unlock()
	if ok {
		t.Drop()
	}
}

// Status returns swarm and transfer counters of a torrent.
// Downloaded and Uploaded count across rests.
func (e *Engine) Status(hash string) (domain.TransferStats, error) {
	t, r, err := e.lookup(hash)
	if err != nil {
		return domain.TransferStats{}, err
	}
	e.mu.Lock()
	b := e.base[hash]
	e.mu.Unlock()
	if r != nil {
		return domain.TransferStats{Downloaded: b.down, Uploaded: b.up, Completed: r.completed(), Length: r.length}, nil
	}
	s := t.Stats()
	st := domain.TransferStats{
		Peers:      s.ActivePeers,
		Seeders:    s.ConnectedSeeders,
		Downloaded: b.down + s.BytesReadUsefulData.Int64(),
		Uploaded:   b.up + s.BytesWrittenData.Int64(),
	}
	if t.Info() != nil {
		st.Completed = t.BytesCompleted()
		st.Length = t.Length()
	}
	return st, nil
}

// FileCompleted returns verified bytes of one file.
func (e *Engine) FileCompleted(hash string, idx int) int64 {
	if _, r, _ := e.lookup(hash); r != nil {
		if r.file(idx) != nil {
			return 0
		}
		return r.fileCompleted(idx)
	}
	f, err := e.file(hash, idx)
	if err != nil {
		return 0
	}
	return f.BytesCompleted()
}

// Head returns the first n bytes of a file (the whole file if it is shorter)
// if they are already downloaded and verified, and false otherwise. It never
// waits and never asks for data.
func (e *Engine) Head(hash string, idx int, n int64) ([]byte, bool) {
	if _, r, _ := e.lookup(hash); r != nil {
		if r.file(idx) != nil {
			return nil, false
		}
		return r.head(idx, n)
	}
	f, err := e.file(hash, idx)
	if err != nil {
		return nil, false
	}
	t := f.Torrent()
	n = min(n, f.Length())
	pieceLen := t.Info().PieceLength
	if n <= 0 || pieceLen <= 0 {
		return nil, false
	}
	for i := f.Offset() / pieceLen; i <= (f.Offset()+n-1)/pieceLen; i++ {
		if !t.PieceState(int(i)).Complete {
			return nil, false
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b, err := e.ReadHead(ctx, hash, idx, n)
	return b, err == nil
}

// ReadHead reads the first n bytes of a file (the whole file if it is
// shorter), waiting for them to download. Unlike Open, it asks for nothing
// past those bytes.
func (e *Engine) ReadHead(ctx context.Context, hash string, idx int, n int64) ([]byte, error) {
	if _, rest, _ := e.lookup(hash); rest != nil && rest.file(idx) == nil {
		if b, ok := rest.head(idx, n); ok {
			return b, nil
		}
	}
	f, done, err := e.acquire(hash, idx)
	if err != nil {
		return nil, err
	}
	defer done()
	r := f.NewReader()
	defer r.Close()
	r.SetReadahead(0)
	// The buffer grows as the data comes: hundreds of these may wait at
	// once, for minutes, and a buffer made whole up front waits with them.
	want := min(n, f.Length())
	b, err := io.ReadAll(io.LimitReader(&fileReader{ctx: ctx, r: r, length: f.Length(), rested: e.rested(hash, f.Torrent())}, want))
	if err == nil && int64(len(b)) < want {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}

// HeadsMissing returns how many bytes would have to be downloaded to have
// the first n bytes of each of the files: whole pieces, each counted once.
func (e *Engine) HeadsMissing(hash string, idxs []int, n int64) int64 {
	if _, r, _ := e.lookup(hash); r != nil {
		missing := map[int64]bool{}
		for _, idx := range idxs {
			if r.file(idx) != nil || r.files[idx].info.Length == 0 {
				continue
			}
			f := r.files[idx]
			end := f.offset + min(n, f.info.Length) - 1
			for i := f.offset / r.pieceLen; i <= end/r.pieceLen; i++ {
				if !r.have[i] {
					missing[i] = true
				}
			}
		}
		return int64(len(missing)) * r.pieceLen
	}
	t, err := e.file0(hash)
	if err != nil {
		return 0
	}
	files := t.Files()
	pieceLen := t.Info().PieceLength
	missing := map[int64]bool{}
	for _, idx := range idxs {
		if idx < 0 || idx >= len(files) || files[idx].Length() == 0 {
			continue
		}
		f := files[idx]
		end := f.Offset() + min(n, f.Length()) - 1
		for i := f.Offset() / pieceLen; i <= end/pieceLen; i++ {
			if !missing[i] && !t.PieceState(int(i)).Complete {
				missing[i] = true
			}
		}
	}
	return int64(len(missing)) * pieceLen
}

// Narrow makes the pieces under way at a time NarrowPieces of a torrent's:
// the one playing, or the one added last. They stay so when it stops: what
// was asked for meanwhile would be in the way of the next track as well.
//
// The library lets 64 MiB of pieces be under way, spread over the peers'
// queues: a peer serves its queue in order and a request is never
// withdrawn, so a new piece a player waits for comes after all of them —
// 25 s on a swarm giving 300 KB/s, and AIMP gives up after 5. Worse, the
// piece's requests sit partly with slow peers: a fast peer takes another
// request of a peer only when it has nothing else to ask for. With two
// pieces under way the fast peer runs out of its own soon and takes the
// slow ones' requests: the piece comes at the swarm's speed. One piece is
// too few, the peers idle while it is checked. Measured on three seeders
// giving 240, 40 and 20 KB/s, 2 MiB pieces, AIMP's rules: of 7 tracks 7
// skipped with 64 MiB, 7 with 8 MiB (four pieces), 4 with one piece, none
// with two (TestStreamSlowSwarm). Narrowing only once a track plays is too
// late: the headers read on adding a release have filled the queues by then,
// and all 7 were skipped again.
//
// The limit is the library's for all torrents, and it reads it, without a
// lock, from the config it was made with: it is changed only when what
// plays changes.
func (e *Engine) Narrow(hash string) {
	t, r, err := e.lookup(hash)
	var pieceLen int64
	switch {
	case err != nil:
		return
	case r != nil:
		pieceLen = r.pieceLen
	case t.Info() == nil:
		return
	default:
		pieceLen = t.Info().PieceLength
	}
	limit := int64(max(e.cfg.NarrowPieces, 2)) * pieceLen
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.tc.MaxUnverifiedBytes != limit {
		e.tc.MaxUnverifiedBytes = limit
		slog.Debug("pieces under way", "torrent", hash, "bytes", limit)
	}
}

// Have reports whether bytes [off, off+n) of a file are all on disk and
// verified; n is cut to the file's end.
func (e *Engine) Have(hash string, idx int, off, n int64) (bool, error) {
	if _, r, _ := e.lookup(hash); r != nil {
		if err := r.file(idx); err != nil {
			return false, err
		}
		f := r.files[idx]
		n = min(n, f.info.Length-off)
		return n <= 0 || r.spanHave(f.offset+off, n), nil
	}
	f, err := e.file(hash, idx)
	if err != nil {
		return false, err
	}
	n = min(n, f.Length()-off)
	if n <= 0 {
		return true, nil
	}
	t := f.Torrent()
	pieceLen := t.Info().PieceLength
	start := f.Offset() + off
	for i := start / pieceLen; i <= (start+n-1)/pieceLen; i++ {
		if !t.PieceState(int(i)).Complete {
			return false, nil
		}
	}
	return true, nil
}

// AddPeer connects a torrent to a known peer, e.g. "127.0.0.1:42069".
func (e *Engine) AddPeer(hash, addr string) error {
	t, err := e.get(hash)
	if err != nil {
		return err
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("bad peer ip %q", host)
	}
	t.AddPeers([]torrent.PeerInfo{{Addr: torrent.PeerRemoteAddr(&net.TCPAddr{IP: ip, Port: port}), Source: torrent.PeerSourceDirect, Trusted: true}})
	slog.Debug("peer added", "torrent", hash, "addr", addr)
	return nil
}

// NewClient is torrent.NewClient that copes with a random port it cannot
// use. With port 0 the library takes a free TCP port and then listens on the
// same number for UDP; on Windows the free TCP ports handed out in a row may
// all lie in a range reserved for UDP (Hyper-V, WinNAT), and the client
// fails. So port 0 means trying random ports from a range Windows leaves
// alone. A fixed port is tried once.
func NewClient(cfg *torrent.ClientConfig) (*torrent.Client, error) {
	if cfg.ListenPort != 0 {
		return torrent.NewClient(cfg)
	}
	for try := 0; ; try++ {
		cfg.ListenPort = 20000 + rand.IntN(25000)
		cl, err := torrent.NewClient(cfg)
		if err == nil || try == 19 {
			return cl, err
		}
	}
}
