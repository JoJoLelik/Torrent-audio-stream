package domain

import "time"

// Diag is a snapshot of the BitTorrent side for the diagnostics page.
// Byte counters are cumulative; rates are left to whoever polls them.
type Diag struct {
	At       time.Time     `json:"at"`
	Port     int           `json:"port"`
	DHT      []DHTDiag     `json:"dht"`
	Torrents []TorrentDiag `json:"torrents"`
	Resting  int           `json:"resting"` // releases out of the client, not in Torrents
}

type DHTDiag struct {
	Addr      string `json:"addr"`
	Nodes     int    `json:"nodes"`
	GoodNodes int    `json:"good_nodes"`
	Announces int64  `json:"announces"` // successful announce_peer queries
}

type TorrentDiag struct {
	InfoHash    string         `json:"infohash"`
	Name        string         `json:"name"`
	HasInfo     bool           `json:"has_info"`
	Size        int64          `json:"size"`
	Completed   int64          `json:"completed"`
	Pieces      int            `json:"pieces"`
	PiecesDone  int            `json:"pieces_done"`
	PieceLength int64          `json:"piece_length"`
	Downloaded  int64          `json:"downloaded"` // useful data this session
	Uploaded    int64          `json:"uploaded"`   // this session
	HalfOpen    int            `json:"half_open"`  // dials in progress
	Known       map[string]int `json:"known"`      // known peer addresses by source
	Peers       []PeerDiag     `json:"peers"`
}

type PeerDiag struct {
	Addr       string    `json:"addr"`
	Client     string    `json:"client"`
	Source     string    `json:"source"` // tracker, dht, pex, incoming, holepunch, direct
	Network    string    `json:"network"`
	Have       int       `json:"have"` // pieces the peer has, -1 unknown
	Seeder     bool      `json:"seeder"`
	ChokingUs  bool      `json:"choking_us"`
	Downloaded int64     `json:"downloaded"` // useful bytes from this peer
	Rate       float64   `json:"rate"`       // bytes/s while we expected data
	Connected  time.Time `json:"connected"`
}
