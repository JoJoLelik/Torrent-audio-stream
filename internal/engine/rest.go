package engine

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"strings"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"

	"torrent-audio-stream/internal/domain"
)

// A torrent in the client costs a few megabytes whether anything moves or
// not: its pieces, their place in the request order, announces to the
// trackers and the DHT, peers. A library of a few hundred releases took
// over a gigabyte that way. A resting torrent is out of the client: the
// engine keeps its .torrent, which pieces are on disk and the plans set
// for its files, and answers from that. Whatever needs the swarm, a
// reader or a plan asking for a missing piece, puts it back in the client
// first (wake), with its plans; its files never moved.

var (
	// ErrBusy is Rest's answer for a torrent with a reader open.
	ErrBusy = errors.New("torrent in use")
	// ErrRested ends a read whose torrent was put to rest under it, see
	// Rest with force. Reading again wakes the torrent.
	ErrRested = errors.New("torrent put to rest")
)

// rested reports whether t, of hash, has been put to rest since.
func (e *Engine) rested(hash string, t *torrent.Torrent) func() bool {
	return func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		_, ok := e.resting[hash]
		return ok && e.torrents[hash] != t
	}
}

type resting struct {
	mi       []byte
	name     string
	length   int64
	pieceLen int64
	files    []restFile
	have     []bool // verified pieces
}

type restFile struct {
	info   domain.FileInfo
	offset int64
	path   string // on disk
}

// counters are a torrent's transfer counters of its earlier sessions in
// the client, so that Status keeps counting up across rests.
type counters struct{ down, up int64 }

// fileGeom is where a file lies among a torrent's pieces.
type fileGeom struct{ offset, length, pieceLen int64 }

func geomOf(f *torrent.File) fileGeom {
	return fileGeom{offset: f.Offset(), length: f.Length(), pieceLen: f.Torrent().Info().PieceLength}
}

func (g fileGeom) begin() int {
	if g.pieceLen <= 0 {
		return 0
	}
	return int(g.offset / g.pieceLen)
}

// end is the index of the piece after the file's last one.
func (g fileGeom) end() int {
	if g.pieceLen <= 0 {
		return 0
	}
	return int((g.offset + g.length + g.pieceLen - 1) / g.pieceLen)
}

func (r *resting) geom(idx int) fileGeom {
	f := r.files[idx]
	return fileGeom{offset: f.offset, length: f.info.Length, pieceLen: r.pieceLen}
}

func (r *resting) file(idx int) error {
	if idx < 0 || idx >= len(r.files) {
		return fmt.Errorf("file %d out of range (%d files)", idx, len(r.files))
	}
	return nil
}

// spanHave reports whether the pieces under bytes [off, off+n) of the
// torrent are all verified.
func (r *resting) spanHave(off, n int64) bool {
	if n <= 0 || r.pieceLen <= 0 {
		return n <= 0
	}
	for i := off / r.pieceLen; i <= (off+n-1)/r.pieceLen; i++ {
		if int(i) >= len(r.have) || !r.have[i] {
			return false
		}
	}
	return true
}

func (r *resting) pieceSize(i int) int64 {
	return min(r.pieceLen, r.length-int64(i)*r.pieceLen)
}

func (r *resting) completed() (n int64) {
	for i, ok := range r.have {
		if ok {
			n += r.pieceSize(i)
		}
	}
	return n
}

// fileCompleted is the bytes of a file in verified pieces.
func (r *resting) fileCompleted(idx int) (n int64) {
	g := r.geom(idx)
	for i := g.begin(); i < g.end(); i++ {
		if !r.have[i] {
			continue
		}
		start := max(int64(i)*r.pieceLen, g.offset)
		stop := min(int64(i)*r.pieceLen+r.pieceSize(i), g.offset+g.length)
		n += stop - start
	}
	return n
}

// wants reports whether a plan on a file asks for a piece not on disk.
func (r *resting) wants(idx int, file domain.Priority, req edgeReq) bool {
	g := r.geom(idx)
	if file != domain.PriorityNone && !r.spanHave(g.offset, g.length) {
		return true
	}
	if req.prio == domain.PriorityNone {
		return false
	}
	for _, p := range edgePieces(g, req) {
		if !r.have[p] {
			return true
		}
	}
	return false
}

// head reads the first n bytes of a file from disk, if they are verified.
func (r *resting) head(idx int, n int64) ([]byte, bool) {
	f := r.files[idx]
	n = min(n, f.info.Length)
	if n <= 0 || !r.spanHave(f.offset, n) {
		return nil, false
	}
	fh, err := os.Open(f.path)
	if err != nil {
		return nil, false
	}
	defer fh.Close()
	b := make([]byte, n)
	if _, err := io.ReadFull(fh, b); err != nil {
		return nil, false
	}
	return b, true
}

// restOf is the resting form of a torrent in the client.
func (e *Engine) restOf(t *torrent.Torrent) (*resting, error) {
	mi := t.Metainfo()
	var buf bytes.Buffer
	if err := mi.Write(&buf); err != nil {
		return nil, err
	}
	info := t.Info()
	paths, err := storePaths(e.cfg.DataDir, info, t.InfoHash())
	if err != nil {
		return nil, err
	}
	r := &resting{mi: buf.Bytes(), name: t.Name(), length: t.Length(), pieceLen: info.PieceLength,
		have: make([]bool, t.NumPieces())}
	for i, f := range t.Files() {
		r.files = append(r.files, restFile{
			info:   domain.FileInfo{Index: i, Path: f.DisplayPath(), Length: f.Length(), Pad: strings.Contains(f.FileInfo().Attr, "p")},
			offset: f.Offset(),
			path:   paths[i],
		})
	}
	for i := range r.have {
		r.have[i] = t.PieceState(i).Complete
	}
	return r, nil
}

// restFromTorrent is the resting form of a .torrent never added to the
// client: which pieces are on disk comes from the piece completion,
// checked against the files as when the client adds it.
func (e *Engine) restFromTorrent(data []byte) (string, *resting, error) {
	mi, err := metainfo.Load(bytes.NewReader(data))
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", domain.ErrBadSource, err)
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", domain.ErrBadSource, err)
	}
	ih := mi.HashInfoBytes()
	paths, err := storePaths(e.cfg.DataDir, &info, ih)
	if err != nil {
		return "", nil, err
	}
	r := &resting{mi: data, name: info.BestName(), length: info.TotalLength(), pieceLen: info.PieceLength,
		have: e.storage.(*fileStore).have(&info, ih)}
	offset := int64(0)
	for i, f := range info.UpvertedFiles() {
		p := f.DisplayPath(&info)
		r.files = append(r.files, restFile{
			info:   domain.FileInfo{Index: i, Path: p, Length: f.Length, Pad: strings.Contains(f.Attr, "p")},
			offset: offset,
			path:   paths[i],
		})
		offset += f.Length
	}
	return ih.HexString(), r, nil
}

// AddResting registers a .torrent as resting: nothing of it is in the
// client until it is needed. For releases brought back on start.
func (e *Engine) AddResting(src domain.Source) (string, error) {
	if src.Kind != domain.SourceTorrent {
		return e.Add(src)
	}
	hash, r, err := e.restFromTorrent(src.Torrent)
	if err != nil {
		return "", err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.torrents[hash]; ok {
		return hash, nil
	}
	e.resting[hash] = r
	return hash, nil
}

// Rest takes a torrent out of the client, see resting. A torrent with a
// reader open is not taken out, ErrBusy, unless force: then the readers'
// waits end with an error. For a torrent whose readers wait for data that
// does not come.
func (e *Engine) Rest(hash string, force bool) error {
	e.wakeMu.Lock()
	defer e.wakeMu.Unlock()
	e.mu.Lock()
	t, ok := e.torrents[hash]
	busy := e.readers[hash] > 0 && !force
	e.mu.Unlock()
	switch {
	case !ok:
		if e.Resting(hash) {
			return nil
		}
		return ErrUnknownTorrent
	case t.Info() == nil:
		return errors.New("metadata not available yet")
	case busy:
		return ErrBusy
	}
	r, err := e.restOf(t)
	if err != nil {
		return err
	}
	st := t.Stats()
	e.mu.Lock()
	if e.readers[hash] > 0 && !force {
		e.mu.Unlock()
		return ErrBusy
	}
	delete(e.torrents, hash)
	e.resting[hash] = r
	b := e.base[hash]
	e.base[hash] = counters{down: b.down + st.BytesReadUsefulData.Int64(), up: b.up + st.BytesWrittenData.Int64()}
	e.mu.Unlock()
	t.Drop()
	return nil
}

// Resting reports whether a torrent is out of the client.
func (e *Engine) Resting(hash string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.resting[hash]
	return ok
}

// Wake puts a resting torrent back in the client with the plans set for
// its files; a torrent in the client is left as it is.
func (e *Engine) Wake(hash string) error {
	_, err := e.wake(hash)
	return err
}

func (e *Engine) wake(hash string) (*torrent.Torrent, error) {
	e.wakeMu.Lock()
	defer e.wakeMu.Unlock()
	e.mu.Lock()
	if t, ok := e.torrents[hash]; ok {
		e.mu.Unlock()
		return t, nil
	}
	r, ok := e.resting[hash]
	e.mu.Unlock()
	if !ok {
		return nil, ErrUnknownTorrent
	}
	mi, err := metainfo.Load(bytes.NewReader(r.mi))
	if err != nil {
		return nil, err
	}
	start := time.Now()
	t, err := e.cl.AddTorrent(mi)
	if err != nil {
		return nil, err
	}
	t.SetOnWriteChunkError(onWriteError(hash))
	go watchStalls(t)
	e.mu.Lock()
	delete(e.resting, hash)
	e.torrents[hash] = t
	conns, ok := e.conns[hash]
	e.mu.Unlock()
	if ok {
		t.SetMaxEstablishedConns(conns)
	}
	e.applyPlans(hash, t)
	slog.Debug("torrent woken", "torrent", hash, "took", time.Since(start))
	return t, nil
}

// applyPlans sets the priorities of a torrent's files and edges as the
// plans recorded for them say.
func (e *Engine) applyPlans(hash string, t *torrent.Torrent) {
	files := t.Files()
	e.mu.Lock()
	defer e.mu.Unlock()
	for idx, p := range e.prios[hash] {
		if idx >= 0 && idx < len(files) {
			files[idx].SetPriority(toLib(p))
		}
	}
	prio := map[int]domain.Priority{}
	for idx, req := range e.edges[hash] {
		if idx < 0 || idx >= len(files) {
			continue
		}
		for _, p := range edgePieces(geomOf(files[idx]), req) {
			prio[p] = max(prio[p], req.prio)
		}
	}
	for p, pr := range prio {
		t.Piece(p).SetPriority(toLib(pr))
	}
}

// Wants reports whether the plans of a torrent ask for a piece not on disk.
func (e *Engine) Wants(hash string) bool {
	t, r, err := e.lookup(hash)
	if err != nil {
		return false
	}
	e.mu.Lock()
	prios, edges := maps.Clone(e.prios[hash]), maps.Clone(e.edges[hash])
	e.mu.Unlock()
	if r != nil {
		for idx := range r.files {
			if r.wants(idx, prios[idx], edges[idx]) {
				return true
			}
		}
		return false
	}
	if t.Info() == nil {
		return true
	}
	for idx, f := range t.Files() {
		if prios[idx] != domain.PriorityNone && f.BytesCompleted() < f.Length() {
			return true
		}
		if req, ok := edges[idx]; ok {
			for _, p := range edgePieces(geomOf(f), req) {
				if !t.PieceState(p).Complete {
					return true
				}
			}
		}
	}
	return false
}

// LastUsed is when a reader of the torrent was last opened or closed.
func (e *Engine) LastUsed(hash string) time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.used[hash]
}
