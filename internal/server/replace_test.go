package server_test

import (
	"errors"
	"slices"
	"testing"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine/enginetest"
	"torrent-audio-stream/internal/flacsplit/flactest"
	"torrent-audio-stream/internal/scheduler"
	"torrent-audio-stream/internal/server"
)

// liveAlbum is a live album: its titles are plain, its album says live.
func liveAlbum() []enginetest.File {
	return []enginetest.File{
		{Path: "01 - First.flac", Data: flactest.Tagged(flactest.Image(2100, 16, 100, 3), "TITLE=First", "ARTIST=Artist", "ALBUM=Live at the Bay")},
		{Path: "02 - Second.flac", Data: flactest.Tagged(flactest.Image(2600, 16, 100, 4), "TITLE=Second", "ARTIST=Artist", "ALBUM=Live at the Bay")},
	}
}

// listIDs are the IDs of a playlist's tracks, in its order.
func listIDs(e *env, name string) []string {
	for _, p := range e.svc.Playlists() {
		if p.Name == name {
			var ids []string
			for _, t := range p.Tracks {
				ids = append(ids, t.ID)
			}
			return ids
		}
	}
	return nil
}

// A track of a live album is replaced by the song as released: another
// release, the album's, takes its place in the playlist; the live one
// stays saved.
func TestReplaceTrack(t *testing.T) {
	live := enginetest.NewSwarm(t, "Live at the Bay", liveAlbum())
	studio := enginetest.NewSwarm(t, "Album (1994)", importAlbum())
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	asks := 0
	opts.Search = fakeSearch{studio, "Artist - Album (1994) [FLAC]", &asks, "", ""}
	opts.Songs = fakeSongs{}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	e.add(live.Torrent)
	if err := e.eng.AddPeer(live.InfoHash, live.Seeder); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { r, ok := e.svc.Release(live.InfoHash); return ok && r.State == domain.StateReady }, "live release ready")
	if err := e.svc.CreatePlaylist("Trip"); err != nil {
		t.Fatal(err)
	}
	first, err := e.svc.AddTrack("Trip", live.InfoHash, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.svc.AddTrack("Trip", live.InfoHash, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Saved, with the artist of its tag: not guessed from the folder.
	waitFor(t, func() bool {
		for _, p := range e.svc.Playlists() {
			if p.Name == "Trip" {
				return len(p.Tracks) == 2 && p.Tracks[0].State == domain.TrackSaved && p.Tracks[0].Artist == "Artist"
			}
		}
		return false
	}, "live tracks saved")

	if _, err := e.svc.ReplaceTrack("Trip", first.ID, false, ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, ok := e.svc.Release(studio.InfoHash); return ok }, "studio release added")
	if err := e.eng.AddPeer(studio.InfoHash, studio.Seeder); err != nil {
		t.Fatal(err)
	}
	want := []string{domain.TrackID(studio.InfoHash, 0, 0), second.ID}
	waitFor(t, func() bool { return slices.Equal(listIDs(e, "Trip"), want) }, "track replaced in place")
	waitFor(t, func() bool { return len(e.svc.Imports()) == 0 }, "replace job gone once done")
	if !slices.Contains(listIDs(e, server.DownloadsName), first.ID) {
		t.Error("the live track is no longer saved")
	}
	if _, err := e.svc.ReplaceTrack("Trip", first.ID, false, ""); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("replace of a track no longer in the playlist: %v, want ErrNotFound", err)
	}
}

// A track replaced can stay in the playlist, the one found right after it,
// and be put in another playlist at once.
func TestReplaceTrackKeep(t *testing.T) {
	live := enginetest.NewSwarm(t, "Live at the Bay", liveAlbum())
	studio := enginetest.NewSwarm(t, "Album (1994)", importAlbum())
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	asks := 0
	opts.Search = fakeSearch{studio, "Artist - Album (1994) [FLAC]", &asks, "", ""}
	opts.Songs = fakeSongs{}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	e.add(live.Torrent)
	if err := e.eng.AddPeer(live.InfoHash, live.Seeder); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { r, ok := e.svc.Release(live.InfoHash); return ok && r.State == domain.StateReady }, "live release ready")
	for _, n := range []string{"Trip", "Road"} {
		if err := e.svc.CreatePlaylist(n); err != nil {
			t.Fatal(err)
		}
	}
	first, _ := e.svc.AddTrack("Trip", live.InfoHash, 0, 0)
	second, _ := e.svc.AddTrack("Trip", live.InfoHash, 1, 0)
	waitFor(t, func() bool {
		for _, p := range e.svc.Playlists() {
			if p.Name == "Trip" {
				return len(p.Tracks) == 2 && p.Tracks[0].State == domain.TrackSaved && p.Tracks[0].Artist == "Artist"
			}
		}
		return false
	}, "live tracks saved")
	for _, to := range []string{"Trip", server.DownloadsName, "Nowhere"} {
		if _, err := e.svc.ReplaceTrack("Trip", first.ID, true, to); err == nil {
			t.Errorf("replace, old one to %q: no error", to)
		}
	}
	if len(e.svc.Imports()) != 0 {
		t.Fatal("a replace refused started a job")
	}
	j, err := e.svc.ReplaceTrack("Trip", first.ID, true, "Road")
	if err != nil {
		t.Fatal(err)
	}
	if !j.Keep {
		t.Error("job: keep not set")
	}
	if got := listIDs(e, "Road"); !slices.Equal(got, []string{first.ID}) {
		t.Errorf("Road = %q, want the old track at once", got)
	}
	waitFor(t, func() bool { _, ok := e.svc.Release(studio.InfoHash); return ok }, "studio release added")
	if err := e.eng.AddPeer(studio.InfoHash, studio.Seeder); err != nil {
		t.Fatal(err)
	}
	want := []string{first.ID, domain.TrackID(studio.InfoHash, 0, 0), second.ID}
	waitFor(t, func() bool { return slices.Equal(listIDs(e, "Trip"), want) }, "found track right after the kept one")
}

// A track moves to another playlist: out of the first, to the end of the
// other; from the downloads it is only put in.
func TestMoveTrack(t *testing.T) {
	swarm := enginetest.NewSwarm(t, "Album (1994)", importAlbum())
	dataDir := engineDir(t)
	e := newEnvWith(t, scheduler.ModeListened, dataDir, saveOpts(t, dataDir, 0))
	e.add(swarm.Torrent)
	if err := e.eng.AddPeer(swarm.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { r, ok := e.svc.Release(swarm.InfoHash); return ok && r.State == domain.StateReady }, "release ready")
	for _, n := range []string{"Trip", "Road"} {
		if err := e.svc.CreatePlaylist(n); err != nil {
			t.Fatal(err)
		}
	}
	a, _ := e.svc.AddTrack("Trip", swarm.InfoHash, 0, 0)
	b, _ := e.svc.AddTrack("Road", swarm.InfoHash, 1, 0)
	if err := e.svc.MoveTrack("Trip", a.ID, "Road"); err != nil {
		t.Fatal(err)
	}
	if got := listIDs(e, "Trip"); len(got) != 0 {
		t.Errorf("Trip = %q, want empty", got)
	}
	if got, want := listIDs(e, "Road"), []string{b.ID, a.ID}; !slices.Equal(got, want) {
		t.Errorf("Road = %q, want %q", got, want)
	}
	if err := e.svc.MoveTrack(server.DownloadsName, a.ID, "Trip"); err != nil {
		t.Fatal(err)
	}
	if got := listIDs(e, "Road"); len(got) != 2 {
		t.Errorf("Road = %q: a move from the downloads took the track out of it", got)
	}
	for _, to := range []string{"Trip", server.DownloadsName, "Nowhere"} {
		if err := e.svc.MoveTrack("Trip", a.ID, to); err == nil {
			t.Errorf("move to %q: no error", to)
		}
	}
}
