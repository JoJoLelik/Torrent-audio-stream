package server_test

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"torrent-audio-stream/internal/ape"
	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine/enginetest"
	"torrent-audio-stream/internal/flacsplit/flactest"
	"torrent-audio-stream/internal/scheduler"
	"torrent-audio-stream/internal/server"
	"torrent-audio-stream/internal/store"
)

func playlist(t *testing.T, svc *server.Service, name string) domain.Playlist {
	t.Helper()
	for _, p := range svc.Playlists() {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no playlist %q", name)
	return domain.Playlist{}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A song added to a playlist is saved alone, by itself, under
// Genre/Artist/Album/NN - Title, and the playlists are .m3u8 files beside
// the genres, by paths relative to them. Out of a playlist it stays; out of
// the downloads it is deleted, and the folders made for it.
func TestSaveTrackToPlaylists(t *testing.T) {
	files := album()
	swarm := enginetest.NewSwarm(t, "Artist - Album (1994)", files)
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	_, rel := e.add(swarm.Torrent)
	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	r := release(t, e.svc, rel.InfoHash)
	var second domain.Track
	for _, tr := range r.Tracks {
		if tr.Path == "02 - Second.flac" {
			second = tr
		}
	}

	for name, want := range map[string]error{"": domain.ErrBadName, "a/b": domain.ErrBadName, server.DownloadsName: domain.ErrBadName} {
		if err := e.svc.CreatePlaylist(name); !errors.Is(err, want) {
			t.Errorf("playlist %q: %v", name, err)
		}
	}
	if err := e.svc.CreatePlaylist("  Road   trip "); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.CreatePlaylist("Road trip"); !errors.Is(err, domain.ErrExists) {
		t.Errorf("same name: %v", err)
	}
	st, err := e.svc.AddTrack("Road trip", rel.InfoHash, second.FileIndex, 0)
	if err != nil || st.State != domain.TrackSaving {
		t.Fatalf("add: %+v %v", st, err)
	}
	if _, err := e.svc.AddTrack("", rel.InfoHash, second.FileIndex, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.AddTrack("Nope", rel.InfoHash, second.FileIndex, 0); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("no such playlist: %v", err)
	}

	var got domain.SavedTrack
	waitFor(t, func() bool {
		e.svc.Housekeep()
		got = playlist(t, e.svc, server.DownloadsName).Tracks[0]
		return got.State != domain.TrackSaving
	}, "track saved")
	if n := len(playlist(t, e.svc, server.DownloadsName).Tracks); n != 1 {
		t.Errorf("downloads: %d tracks, want the one", n)
	}
	// Without a library: genre unknown, artist and album from the release's
	// name.
	if got.State != domain.TrackSaved || got.Path != "Unknown/Artist/1994 - Album/02 - Second.flac" {
		t.Fatalf("saved %+v", got)
	}
	copyPath := filepath.Join(opts.SavedDir, filepath.FromSlash(got.Path))
	if b, err := os.ReadFile(copyPath); err != nil || !bytes.Equal(b, dataOf(files, "02 - Second.flac")) {
		t.Errorf("copy: %d bytes, %v", len(b), err)
	}
	// Nothing else of the release.
	if es, _ := os.ReadDir(filepath.Dir(copyPath)); len(es) != 1 {
		t.Errorf("album folder: %v", es)
	}
	line := filepath.FromSlash(got.Path)
	for _, name := range []string{server.DownloadsFile, "Road trip.m3u8"} {
		m := readFile(t, filepath.Join(opts.SavedDir, name))
		if !strings.HasPrefix(m, "#EXTM3U\n") || !strings.Contains(m, "#EXTINF:-1,Artist - Second\n"+line+"\n") {
			t.Errorf("%s:\n%s", name, m)
		}
	}
	if f, err := e.svc.PlaylistFile("Road trip"); err != nil || f != filepath.Join(opts.SavedDir, "Road trip.m3u8") {
		t.Errorf("playlist file %q %v", f, err)
	}

	// Kept over a restart.
	e.close()
	e = newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if err := e.svc.Restore(); err != nil {
		t.Fatal(err)
	}
	if p := playlist(t, e.svc, "Road trip"); len(p.Tracks) != 1 || p.Tracks[0].Path != got.Path {
		t.Fatalf("after restart %+v", p)
	}

	if err := e.svc.RenamePlaylist("Road trip", "Trip"); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(opts.SavedDir, "Road trip.m3u8")) || !exists(filepath.Join(opts.SavedDir, "Trip.m3u8")) {
		t.Error("the .m3u8 not renamed")
	}
	// Out of a playlist: the copy stays, the empty playlist has no file.
	if err := e.svc.RemoveTrack("Trip", got.ID); err != nil {
		t.Fatal(err)
	}
	if !exists(copyPath) || exists(filepath.Join(opts.SavedDir, "Trip.m3u8")) {
		t.Errorf("out of a playlist: copy %v, Trip.m3u8 %v", exists(copyPath), exists(filepath.Join(opts.SavedDir, "Trip.m3u8")))
	}
	if _, err := e.svc.AddTrack("Trip", rel.InfoHash, second.FileIndex, 0); err != nil {
		t.Fatal(err)
	}
	// Out of the downloads: deleted, out of every playlist, its folders gone.
	if err := e.svc.RemoveTrack(server.DownloadsName, got.ID); err != nil {
		t.Fatal(err)
	}
	if p := playlist(t, e.svc, "Trip"); len(p.Tracks) != 0 {
		t.Errorf("still in Trip: %+v", p.Tracks)
	}
	if es, _ := os.ReadDir(opts.SavedDir); len(es) != 0 {
		var names []string
		for _, e := range es {
			names = append(names, e.Name())
		}
		t.Errorf("left in the saved folder: %v", names)
	}
	if err := e.svc.DeletePlaylist(server.DownloadsName); !errors.Is(err, domain.ErrBadName) {
		t.Errorf("delete downloads: %v", err)
	}
	// The last listened to first, the downloads always last.
	for _, name := range []string{"Old", "New"} {
		if err := e.svc.CreatePlaylist(name); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	order := func() (names []string) {
		for _, p := range e.svc.Playlists() {
			names = append(names, p.Name)
		}
		return names
	}
	if got := order(); !slices.Equal(got, []string{"New", "Old", "Trip", server.DownloadsName}) {
		t.Errorf("by when made: %q", got)
	}
	e.svc.PlaylistPlayed("Trip")
	if got := order(); !slices.Equal(got, []string{"Trip", "New", "Old", server.DownloadsName}) {
		t.Errorf("by when played: %q", got)
	}
	for _, name := range []string{"Old", "New"} {
		if err := e.svc.DeletePlaylist(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.svc.DeletePlaylist("Trip"); err != nil || len(e.svc.Playlists()) != 1 {
		t.Errorf("delete: %v, %d left", err, len(e.svc.Playlists()))
	}
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// A song of an album image is cut out of it into a FLAC file of its own,
// the same bytes the player gets for it, and does not show as playing.
func TestSaveTrackOfImage(t *testing.T) {
	sheet := "PERFORMER \"Band\"\r\nTITLE \"Record\"\r\nREM DATE 2001\r\nFILE \"Band - Record.wav\" WAVE\r\n" +
		"  TRACK 01 AUDIO\r\n    TITLE \"Intro\"\r\n    INDEX 01 00:00:00\r\n" +
		"  TRACK 02 AUDIO\r\n    TITLE \"Song\"\r\n    INDEX 01 01:30:00\r\n"
	const rate, block, samples = 100, 16, 300 * 100
	swarm := enginetest.NewSwarm(t, "Band - Record", []enginetest.File{
		{Path: "Band - Record.flac", Data: flactest.Image(samples, block, rate, 1)},
		{Path: "Band - Record.cue", Data: []byte(sheet)},
	})
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	opts.HeadBudget = 0 // the sheet and the image's header
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	_, rel := e.add(swarm.Torrent)
	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	var r domain.Release
	waitFor(t, func() bool {
		r, _ = e.svc.Release(rel.InfoHash)
		return len(r.Tracks) == 2 && r.Tracks[1].Duration > 0
	}, "image split")
	song := r.Tracks[1]
	if _, err := e.svc.AddTrack("", rel.InfoHash, song.FileIndex, song.Number); err != nil {
		t.Fatal(err)
	}
	var got domain.SavedTrack
	waitFor(t, func() bool {
		e.svc.Housekeep()
		got = playlist(t, e.svc, server.DownloadsName).Tracks[0]
		return got.State != domain.TrackSaving
	}, "track saved")
	if got.State != domain.TrackSaved || got.Path != "Unknown/Band/Record/02 - Song.flac" {
		t.Fatalf("saved %+v", got)
	}
	if p, ok := e.svc.Playing(); ok {
		t.Errorf("saving shows as playing: %+v", p)
	}
	_, want := e.get(e.http.URL+"/c/"+rel.InfoHash+"/"+strconv.Itoa(song.FileIndex)+"/2/x.flac", nil)
	if b := []byte(readFile(t, filepath.Join(opts.SavedDir, filepath.FromSlash(got.Path)))); !bytes.Equal(b, want) {
		t.Errorf("the copy is %d bytes, the part %d", len(b), len(want))
	}
}

// An image added whole, before its sheet cut it into songs, is saved as
// those songs, in its place in the playlists.
func TestSaveImageAddedWhole(t *testing.T) {
	sheet := "PERFORMER \"Band\"\r\nTITLE \"Record\"\r\nFILE \"Band - Record.wav\" WAVE\r\n" +
		"  TRACK 01 AUDIO\r\n    TITLE \"Intro\"\r\n    INDEX 01 00:00:00\r\n" +
		"  TRACK 02 AUDIO\r\n    TITLE \"Song\"\r\n    INDEX 01 01:30:00\r\n"
	const rate, block, samples = 100, 16, 300 * 100
	swarm := enginetest.NewSwarm(t, "Band - Record", []enginetest.File{
		{Path: "Band - Record.flac", Data: flactest.Image(samples, block, rate, 1)},
		{Path: "Band - Record.cue", Data: []byte(sheet)},
	})
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	opts.HeadBudget = 0
	whole := domain.TrackID(swarm.InfoHash, 1, 0) // the .cue is file 0
	other := domain.TrackID(strings.Repeat("ab", 20), 0, 0)
	if err := opts.Store.SaveSaved(store.Saved{
		Tracks: []domain.SavedTrack{
			{ID: whole, InfoHash: swarm.InfoHash, FileIndex: 1, Title: "Band - Record", State: domain.TrackFailed, Error: "gone"},
			{ID: other, InfoHash: strings.Repeat("ab", 20), Title: "Other", State: domain.TrackFailed},
		},
		Playlists: []store.SavedPlaylist{{Name: "Mine", Tracks: []string{whole, other}}},
	}); err != nil {
		t.Fatal(err)
	}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if err := e.svc.Restore(); err != nil {
		t.Fatal(err)
	}
	_, rel := e.add(swarm.Torrent)
	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	var got []domain.SavedTrack
	waitFor(t, func() bool {
		e.svc.Housekeep()
		got = playlist(t, e.svc, server.DownloadsName).Tracks
		return len(got) == 3 && got[0].State == domain.TrackSaved && got[1].State == domain.TrackSaved
	}, "image saved as songs")
	if got[0].Path != "Unknown/Band/Record/01 - Intro.flac" || got[1].Path != "Unknown/Band/Record/02 - Song.flac" || got[2].ID != other {
		t.Fatalf("saved %+v", got)
	}
	mine := trackIDs(playlist(t, e.svc, "Mine").Tracks)
	if want := []string{got[0].ID, got[1].ID, other}; !slices.Equal(mine, want) {
		t.Errorf("playlist %v, want %v", mine, want)
	}
}

func trackIDs(ts []domain.SavedTrack) []string {
	var ids []string
	for _, t := range ts {
		ids = append(ids, t.ID)
	}
	return ids
}

// A song of an APE image is decoded and coded as FLAC: the same samples,
// with the sheet's tags. This one runs across the end of the image's first
// frame.
func TestSaveTrackOfAPEImage(t *testing.T) {
	img, err := os.ReadFile("../ape/testdata/chord.ape")
	if err != nil {
		t.Fatal(err)
	}
	sheet := "PERFORMER \"Band\"\r\nTITLE \"Record\"\r\nFILE \"Band - Record.ape\" WAVE\r\n" +
		"  TRACK 01 AUDIO\r\n    TITLE \"Intro\"\r\n    INDEX 01 00:00:00\r\n" +
		"  TRACK 02 AUDIO\r\n    TITLE \"Song\"\r\n    INDEX 01 00:01:00\r\n" +
		"  TRACK 03 AUDIO\r\n    TITLE \"Outro\"\r\n    INDEX 01 00:02:00\r\n"
	swarm := enginetest.NewSwarm(t, "Band - Record", []enginetest.File{
		{Path: "Band - Record.ape", Data: img},
		{Path: "Band - Record.cue", Data: []byte(sheet)},
	})
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	opts.HeadBudget = 0
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	_, rel := e.add(swarm.Torrent)
	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	var r domain.Release
	waitFor(t, func() bool {
		r, _ = e.svc.Release(rel.InfoHash)
		return len(r.Tracks) == 3
	}, "image split")
	song := r.Tracks[1]
	if _, err := e.svc.AddTrack("", rel.InfoHash, song.FileIndex, song.Number); err != nil {
		t.Fatal(err)
	}
	var got domain.SavedTrack
	waitFor(t, func() bool {
		e.svc.Housekeep()
		got = playlist(t, e.svc, server.DownloadsName).Tracks[0]
		return got.State != domain.TrackSaving
	}, "track saved")
	if got.State != domain.TrackSaved || got.Path != "Unknown/Band/Record/02 - Song.flac" {
		t.Fatalf("saved %+v", got)
	}
	b := []byte(readFile(t, filepath.Join(opts.SavedDir, filepath.FromSlash(got.Path))))
	if !bytes.HasPrefix(b, []byte("fLaC")) || !bytes.Contains(b, []byte("TITLE=Song")) {
		t.Fatalf("not a tagged FLAC: % x", b[:min(len(b), 16)])
	}
	// STREAMINFO: 44100 samples, and their MD5.
	si := b[8:42]
	if n := binary.BigEndian.Uint64(si[10:]) & (1<<36 - 1); n != 44100 {
		t.Errorf("%d samples", n)
	}
	f, _ := ape.Open(bytes.NewReader(img), int64(len(img)))
	var pcm []byte
	err = f.Decode(bytes.NewReader(img), 44100, 88200, func(run [][]int32) error {
		for i := range run[0] {
			for c := range run {
				pcm = append(pcm, byte(run[c][i]), byte(run[c][i]>>8))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if sum := md5.Sum(pcm); !bytes.Equal(si[18:], sum[:]) {
		t.Errorf("md5 %x, the samples %x", si[18:], sum)
	}
	if left, _ := filepath.Glob(filepath.Join(opts.SavedDir, ".tas-*")); len(left) > 0 {
		t.Errorf("temporary files left: %q", left)
	}
}

// The playlists over HTTP: make one, save a song into it, see it, order,
// take it out, delete.
func TestPlaylistsAPI(t *testing.T) {
	files := album()
	swarm := enginetest.NewSwarm(t, "Artist - Album (1994)", files)
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	_, rel := e.add(swarm.Torrent)
	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	send := func(method, path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequestWithContext(t.Context(), method, e.http.URL+path, strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, _ := send("POST", "/api/playlists", `{"name":"Mix"}`); code != 201 {
		t.Fatalf("make: %d", code)
	}
	if code, _ := send("POST", "/api/playlists", `{"name":"Mix"}`); code != 409 {
		t.Errorf("make twice: %d", code)
	}
	if code, _ := send("POST", "/api/playlists", `{"name":"a:b"}`); code != 400 {
		t.Errorf("bad name: %d", code)
	}
	r := release(t, e.svc, rel.InfoHash)
	var ids []string
	for _, tr := range r.Tracks[:2] {
		code, body := send("POST", "/api/playlists/Mix/tracks", fmt.Sprintf(`{"infohash":%q,"file":%d}`, rel.InfoHash, tr.FileIndex))
		if code != 200 {
			t.Fatalf("add: %d %s", code, body)
		}
		ids = append(ids, domain.TrackID(rel.InfoHash, tr.FileIndex, 0))
	}
	waitFor(t, func() bool {
		e.svc.Housekeep()
		for _, tr := range playlist(t, e.svc, "Mix").Tracks {
			if tr.State != domain.TrackSaved {
				return false
			}
		}
		return true
	}, "both saved")
	code, body := send("GET", "/api/playlists", "")
	if code != 200 || !strings.Contains(body, `"name":"`+server.DownloadsName+`"`) || !strings.Contains(body, `"state":"saved"`) {
		t.Errorf("list: %d %s", code, body)
	}
	if code, _ := send("PUT", "/api/playlists/Mix/order", fmt.Sprintf(`{"tracks":[%q,%q]}`, ids[1], ids[0])); code != 204 {
		t.Errorf("order: %d", code)
	}
	if p := playlist(t, e.svc, "Mix"); p.Tracks[0].ID != ids[1] {
		t.Errorf("not reordered: %v", p.Tracks)
	}
	if code, _ := send("PUT", "/api/playlists/Mix/order", fmt.Sprintf(`{"tracks":[%q]}`, ids[1])); code != 400 {
		t.Errorf("order with one missing: %d", code)
	}
	if code, _ := send("POST", "/api/playlists/Mix/play", ""); code != 404 {
		t.Errorf("play without a player: %d", code)
	}
	if code, _ := send("DELETE", "/api/playlists/Mix/tracks/"+ids[0], ""); code != 204 {
		t.Errorf("out of Mix: %d", code)
	}
	if code, _ := send("PATCH", "/api/playlists/Mix", `{"name":"Best"}`); code != 204 {
		t.Errorf("rename: %d", code)
	}
	if code, _ := send("DELETE", "/api/playlists/"+url.PathEscape(server.DownloadsName)+"/tracks/"+ids[1], ""); code != 204 {
		t.Errorf("out of downloads: %d", code)
	}
	if p := playlist(t, e.svc, "Best"); len(p.Tracks) != 0 {
		t.Errorf("Best: %v", p.Tracks)
	}
	if code, _ := send("DELETE", "/api/playlists/Best", ""); code != 204 {
		t.Errorf("delete: %d", code)
	}
}

// At the start that put a backup in place, a saved song whose file is not
// in the saved folder is saved again, from its release added back out of
// the queue by its .torrent.
func TestSaveMissingAfterBackup(t *testing.T) {
	swarm := enginetest.NewSwarm(t, "Artist - Album (1994)", importAlbum())
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	opts.Restored = true
	id := domain.TrackID(swarm.InfoHash, 1, 0)
	if err := opts.Store.SaveTorrent(swarm.InfoHash, swarm.Torrent); err != nil {
		t.Fatal(err)
	}
	if err := opts.Store.SaveSaved(store.Saved{
		Tracks: []domain.SavedTrack{{ID: id, InfoHash: swarm.InfoHash, FileIndex: 1, Title: "Second", Artist: "Artist",
			Path: "Unknown/Artist/1994 - Album/02 - Second.flac", State: domain.TrackSaved}},
		Playlists: []store.SavedPlaylist{{Name: "Trip", Tracks: []string{id}}},
	}); err != nil {
		t.Fatal(err)
	}
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	if err := e.svc.Restore(); err != nil {
		t.Fatal(err)
	}
	r, ok := e.svc.Release(swarm.InfoHash)
	if !ok || r.Queued {
		t.Fatalf("release of the song: known %v, queued %v", ok, r.Queued)
	}
	if err := e.eng.AddPeer(swarm.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		e.svc.Housekeep()
		return playlist(t, e.svc, "Trip").Tracks[0].State == domain.TrackSaved
	}, "song saved again")
	st := playlist(t, e.svc, "Trip").Tracks[0]
	if !exists(filepath.Join(opts.SavedDir, filepath.FromSlash(st.Path))) {
		t.Errorf("no file at %s", st.Path)
	}
}
