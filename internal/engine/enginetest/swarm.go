// Package enginetest provides an in-process seeder for tests: a generated album
// served over localhost, with no DHT and no trackers.
package enginetest

import (
	"bytes"
	"context"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"golang.org/x/time/rate"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

// PieceLength is small so that every test file spans many pieces.
const PieceLength = 16 << 10

type File struct {
	Path string // /-separated, inside the album directory
	Data []byte
}

// Swarm is a running seeder for one torrent.
type Swarm struct {
	Torrent  []byte // .torrent file contents
	InfoHash string
	Seeder   string // "127.0.0.1:port"
	// Seeders are all the seeders of a NewSlowSwarm, Seeder first.
	Seeders []string
	Files   []File
	Name    string
}

// RandomFile returns size bytes of deterministic pseudo-random data.
func RandomFile(path string, size int, seed uint64) File {
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(r.UintN(256))
	}
	return File{Path: path, Data: b}
}

// NewSwarm writes files under a temp directory named name, builds a torrent and
// starts a seeder. Everything is cleaned up with the test.
func NewSwarm(t testing.TB, name string, files []File) *Swarm {
	t.Helper()
	return NewSlowSwarm(t, name, files, PieceLength, []int{0})
}

// NewSlowSwarm is NewSwarm with pieces of pieceLength and one seeder per
// rate, each uploading at most that many bytes a second (0: unlimited): a
// swarm like a real one, a fast seeder and slow ones.
func NewSlowSwarm(t testing.TB, name string, files []File, pieceLength int64, rates []int) *Swarm {
	t.Helper()
	var s *Swarm
	for _, bps := range rates {
		one := seed(t, name, files, pieceLength, bps)
		if s == nil {
			s = one
		}
		s.Seeders = append(s.Seeders, one.Seeder)
	}
	return s
}

func seed(t testing.TB, name string, files []File, pieceLength int64, bps int) *Swarm {
	root := t.TempDir()
	albumDir := filepath.Join(root, name)
	for _, f := range files {
		p := filepath.Join(albumDir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	info := metainfo.Info{PieceLength: pieceLength}
	if err := info.BuildFromFilePath(albumDir); err != nil {
		t.Fatal(err)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := &metainfo.MetaInfo{InfoBytes: infoBytes}
	var buf bytes.Buffer
	if err := mi.Write(&buf); err != nil {
		t.Fatal(err)
	}

	cfg := torrent.NewDefaultClientConfig()
	cfg.DataDir = root
	cfg.Seed = true
	cfg.NoDHT = true
	cfg.DisableTrackers = true
	cfg.NoDefaultPortForwarding = true
	cfg.DisableIPv6 = true
	cfg.ListenHost = func(string) string { return "127.0.0.1" }
	cfg.ListenPort = 0
	if bps > 0 {
		cfg.UploadRateLimiter = rate.NewLimiter(rate.Limit(bps), 16<<10)
	}
	cl, err := newClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cl.Close() })

	tor, err := cl.AddTorrent(mi)
	if err != nil {
		t.Fatal(err)
	}
	<-tor.GotInfo()
	if err := tor.VerifyDataContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	// VerifyData can return a moment before the last piece is marked
	// complete, so wait for it rather than check once.
	for deadline := time.Now().Add(5 * time.Second); tor.BytesCompleted() != tor.Length(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("seeder has %d of %d bytes after verify", tor.BytesCompleted(), tor.Length())
		}
	}

	return &Swarm{
		Torrent:  buf.Bytes(),
		InfoHash: tor.InfoHash().HexString(),
		Seeder:   net.JoinHostPort("127.0.0.1", strconv.Itoa(cl.LocalPort())),
		Files:    files,
		Name:     name,
	}
}

// Fetch downloads the whole torrent from peer ("ip:port") with a fresh client
// and waits until it is complete. Tests use it as a leecher that makes the
// client under test upload.
func Fetch(t testing.TB, torrentFile []byte, peer string) {
	t.Helper()
	mi, err := metainfo.Load(bytes.NewReader(torrentFile))
	if err != nil {
		t.Fatal(err)
	}
	cfg := torrent.NewDefaultClientConfig()
	cfg.DataDir = t.TempDir()
	cfg.NoDHT = true
	cfg.DisableTrackers = true
	cfg.DisablePEX = true // or it learns the seeder from peer and downloads from it too
	cfg.NoDefaultPortForwarding = true
	cfg.DisableIPv6 = true
	cfg.ListenHost = func(string) string { return "127.0.0.1" }
	cfg.ListenPort = 0
	cl, err := newClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	tor, err := cl.AddTorrent(mi)
	if err != nil {
		t.Fatal(err)
	}
	host, portStr, _ := net.SplitHostPort(peer)
	port, _ := strconv.Atoi(portStr)
	add := func() {
		tor.AddPeers([]torrent.PeerInfo{{Addr: torrent.PeerRemoteAddr(&net.TCPAddr{IP: net.ParseIP(host), Port: port}), Trusted: true}})
	}
	add()
	<-tor.GotInfo()
	tor.DownloadAll()
	deadline := time.Now().Add(20 * time.Second)
	// A dial that fails under load is not tried again by itself: the peer
	// is handed over again while nothing comes.
	last, still := int64(-1), time.Now()
	for tor.BytesCompleted() < tor.Length() {
		now := time.Now()
		if now.After(deadline) {
			st := tor.Stats()
			t.Fatalf("fetch: %d of %d bytes after 20s; peers %d, active %d, half-open %d",
				tor.BytesCompleted(), tor.Length(), st.TotalPeers, st.ActivePeers, st.HalfOpenPeers)
		}
		if n := tor.BytesCompleted(); n != last {
			last, still = n, now
		} else if now.Sub(still) > 2*time.Second {
			add()
			still = now
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// newClient retries a random port that turns out unusable for UDP; see
// engine.NewClient, which this package cannot import.
func newClient(cfg *torrent.ClientConfig) (*torrent.Client, error) {
	for try := 0; ; try++ {
		cfg.ListenPort = 20000 + rand.IntN(25000)
		cl, err := torrent.NewClient(cfg)
		if err == nil || try == 19 {
			return cl, err
		}
	}
}
