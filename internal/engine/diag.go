package engine

import (
	"sort"
	"sync"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/torrent"
	pp "github.com/anacrolix/torrent/peer_protocol"

	"torrent-audio-stream/internal/domain"
)

// peerWatch keeps what the library knows about a peer connection but does
// not export: what pieces the peer has and whether it chokes us. It is fed
// from client callbacks, some of which run under the client lock, so it never
// calls back into the client.
type peerWatch struct {
	mu    sync.Mutex
	peers map[*torrent.PeerConn]*peerState
}

type peerState struct {
	connected time.Time
	have      int
	all       bool
	known     bool // got a bitfield, have-all or have-none
	choking   bool
	useful    int64
}

func newPeerWatch() *peerWatch {
	return &peerWatch{peers: map[*torrent.PeerConn]*peerState{}}
}

func (w *peerWatch) install(cb *torrent.Callbacks) {
	cb.PeerConnAdded = append(cb.PeerConnAdded, func(pc *torrent.PeerConn) {
		w.mu.Lock()
		w.peers[pc] = &peerState{connected: time.Now(), choking: true}
		w.mu.Unlock()
	})
	cb.PeerConnClosed = func(pc *torrent.PeerConn) {
		w.mu.Lock()
		delete(w.peers, pc)
		w.mu.Unlock()
	}
	cb.ReadMessage = func(pc *torrent.PeerConn, m *pp.Message) {
		w.mu.Lock()
		defer w.mu.Unlock()
		s := w.peers[pc]
		if s == nil || m.Keepalive {
			return
		}
		switch m.Type {
		case pp.Choke:
			s.choking = true
		case pp.Unchoke:
			s.choking = false
		case pp.Have:
			s.have++
		case pp.Bitfield:
			s.known, s.have = true, 0
			for _, b := range m.Bitfield {
				if b {
					s.have++
				}
			}
		case pp.HaveAll:
			s.known, s.all = true, true
		case pp.HaveNone:
			s.known, s.have = true, 0
		}
	}
	cb.ReceivedUsefulData = append(cb.ReceivedUsefulData, func(ev torrent.ReceivedUsefulDataEvent) {
		pc, ok := ev.Peer.TryAsPeerConn()
		if !ok {
			return
		}
		w.mu.Lock()
		if s := w.peers[pc]; s != nil {
			s.useful += int64(len(ev.Message.Piece))
		}
		w.mu.Unlock()
	})
}

func (w *peerWatch) get(pc *torrent.PeerConn) (peerState, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s, ok := w.peers[pc]
	if !ok {
		return peerState{}, false
	}
	return *s, true
}

var sourceNames = map[torrent.PeerSource]string{
	torrent.PeerSourceTracker:         "tracker",
	torrent.PeerSourceDhtGetPeers:     "dht",
	torrent.PeerSourceDhtAnnouncePeer: "dht",
	torrent.PeerSourcePex:             "pex",
	torrent.PeerSourceIncoming:        "incoming",
	torrent.PeerSourceUtHolepunch:     "holepunch",
	torrent.PeerSourceDirect:          "direct",
}

func sourceName(s torrent.PeerSource) string {
	if n, ok := sourceNames[s]; ok {
		return n
	}
	return "other"
}

// Diag returns a snapshot of the client and every torrent for the
// diagnostics page.
func (e *Engine) Diag() domain.Diag {
	d := domain.Diag{At: time.Now(), Port: e.Port()}
	for _, s := range e.cl.DhtServers() {
		st, ok := s.Stats().(dht.ServerStats)
		if !ok {
			continue
		}
		d.DHT = append(d.DHT, domain.DHTDiag{
			Addr:      s.Addr().String(),
			Nodes:     st.Nodes,
			GoodNodes: st.GoodNodes,
			Announces: st.SuccessfulOutboundAnnouncePeerQueries,
		})
	}

	e.mu.Lock()
	hashes := make([]string, 0, len(e.torrents))
	ts := make(map[string]*torrent.Torrent, len(e.torrents))
	for h, t := range e.torrents {
		hashes = append(hashes, h)
		ts[h] = t
	}
	d.Resting = len(e.resting)
	e.mu.Unlock()
	sort.Strings(hashes)

	for _, h := range hashes {
		d.Torrents = append(d.Torrents, e.torrentDiag(h, ts[h]))
	}
	return d
}

func (e *Engine) torrentDiag(hash string, t *torrent.Torrent) domain.TorrentDiag {
	st := t.Stats()
	td := domain.TorrentDiag{
		InfoHash:   hash,
		Name:       t.Name(),
		Downloaded: st.BytesReadUsefulData.Int64(),
		Uploaded:   st.BytesWrittenData.Int64(),
		HalfOpen:   st.HalfOpenPeers,
		Known:      map[string]int{},
	}
	pieces := 0
	if info := t.Info(); info != nil {
		pieces = t.NumPieces()
		td.HasInfo = true
		td.Size = t.Length()
		td.Completed = t.BytesCompleted()
		td.Pieces = pieces
		td.PiecesDone = st.PiecesComplete
		td.PieceLength = info.PieceLength
	}
	for _, p := range t.KnownSwarm() {
		td.Known[sourceName(p.Source)]++
	}
	for _, pc := range t.PeerConns() {
		pd := domain.PeerDiag{
			Addr:    pc.RemoteAddr.String(),
			Source:  sourceName(pc.Discovery),
			Network: pc.Network,
			Have:    -1,
			Rate:    pc.Stats().DownloadRate,
		}
		if name, ok := pc.PeerClientName.Load().(string); ok {
			pd.Client = name
		}
		if s, ok := e.watch.get(pc); ok {
			pd.Connected = s.connected
			pd.ChokingUs = s.choking
			pd.Downloaded = s.useful
			switch {
			case s.all:
				pd.Have, pd.Seeder = pieces, true
			case s.known || s.have > 0:
				pd.Have = s.have
				pd.Seeder = pieces > 0 && s.have >= pieces
			}
		}
		td.Peers = append(td.Peers, pd)
	}
	sort.Slice(td.Peers, func(i, j int) bool {
		a, b := td.Peers[i], td.Peers[j]
		if a.Downloaded != b.Downloaded {
			return a.Downloaded > b.Downloaded
		}
		return a.Addr < b.Addr
	})
	return td
}
