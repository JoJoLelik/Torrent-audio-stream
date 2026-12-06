package engine_test

import (
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine"
	"torrent-audio-stream/internal/engine/enginetest"
)

func TestDiagShowsSeederAndProgress(t *testing.T) {
	s := enginetest.NewSwarm(t, "Album", []enginetest.File{
		enginetest.RandomFile("01.flac", 60_000, 1),
		enginetest.RandomFile("02.flac", 60_000, 2),
	})
	e, err := engine.New(engine.Config{DataDir: t.TempDir(), ListenHost: "127.0.0.1", NoDHT: true, DisableTrackers: true, NoPortMapping: true})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	hash := addSwarm(t, e, s)
	// Only the first track: once both sides have everything, the library
	// drops the seed-to-seed connection and there is no peer left to show.
	if err := e.SetPriority(hash, 0, domain.PriorityNormal, domain.PriorityNone, 0); err != nil {
		t.Fatal(err)
	}

	var td domain.TorrentDiag
	deadline := time.Now().Add(20 * time.Second)
	for {
		d := e.Diag()
		if d.Port != e.Port() || len(d.DHT) != 0 || len(d.Torrents) != 1 {
			t.Fatalf("diag: %+v", d)
		}
		td = d.Torrents[0]
		if td.Completed >= 60_000 && len(td.Peers) == 1 && td.Peers[0].Downloaded == td.Downloaded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("first track not downloaded: %+v", td)
		}
		time.Sleep(20 * time.Millisecond)
	}

	if td.InfoHash != hash || td.Name != "Album" || !td.HasInfo || td.Size != 120_000 ||
		td.Completed == td.Size || td.PiecesDone == 0 || td.PieceLength != enginetest.PieceLength {
		t.Errorf("torrent: %+v", td)
	}
	if td.Known["direct"] != 1 {
		t.Errorf("known peers by source: %v", td.Known)
	}
	p := td.Peers[0]
	if p.Addr != s.Seeder || p.Source != "direct" || !p.Seeder || p.Have != td.Pieces || p.ChokingUs ||
		p.Downloaded < 60_000 || p.Connected.IsZero() {
		t.Errorf("peer: %+v", p)
	}
}
