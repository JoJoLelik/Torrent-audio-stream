package server_test

import (
	"testing"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine/enginetest"
	"torrent-audio-stream/internal/scheduler"
)

// The downloads are the files wanted and not on disk yet: the first track
// of a queued release, fetched ahead for the player, and a track being
// saved; both are gone from them once they are on disk.
func TestDownloads(t *testing.T) {
	swarm := enginetest.NewSwarm(t, "Artist - Album (1994)", album())
	dataDir := engineDir(t)
	e := newEnvWith(t, scheduler.ModeListened, dataDir, saveOpts(t, dataDir, 0))
	_, rel := e.add(swarm.Torrent)
	r := release(t, e.svc, rel.InfoHash)
	d := e.svc.Downloads()
	if len(d.Files) != 1 || d.Files[0].Path != r.Tracks[0].Path || d.Files[0].Why != domain.DownloadPlay || len(d.Metadata) != 0 {
		t.Fatalf("after the add: %+v", d)
	}
	if _, err := e.svc.AddTrack("", rel.InfoHash, r.Tracks[1].FileIndex, 0); err != nil {
		t.Fatal(err)
	}
	d = e.svc.Downloads()
	if len(d.Files) != 2 || d.Files[1].Path != r.Tracks[1].Path || d.Files[1].Why != domain.DownloadTrack || d.Files[1].Size != r.Tracks[1].Size || d.Files[1].Completed != 0 || d.Files[1].Release != r.Name {
		t.Fatalf("downloads: %+v", d)
	}
	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		e.svc.Housekeep()
		return len(e.svc.Downloads().Files) == 0
	}, "the file downloaded")
}
