package server_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine"
	"torrent-audio-stream/internal/engine/enginetest"
	"torrent-audio-stream/internal/httpapi"
	"torrent-audio-stream/internal/scheduler"
	"torrent-audio-stream/internal/server"
)

type env struct {
	t       *testing.T
	dataDir string
	eng     *engine.Engine
	svc     *server.Service
	http    *httptest.Server
	close   func()
}

func newEnv(t *testing.T, mode scheduler.Mode) *env {
	t.Helper()
	return newEnvWith(t, mode, engineDir(t), server.Options{Interval: -1})
}

// engineDir is a data directory for the engine, removed after the test.
// Unlike t.TempDir, its removal is tried again for a while: the torrent
// library may still hold a file open for a piece it was writing as it
// closed, and Windows keeps the folder of an open file.
func engineDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "tas-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		var err error
		for range 50 {
			if err = os.RemoveAll(dir); err == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Errorf("remove %s: %v", dir, err)
	})
	return dir
}

// newEnvWith starts a service on dataDir. Close it with e.close to restart on
// the same directory; otherwise it is closed with the test.
func newEnvWith(t *testing.T, mode scheduler.Mode, dataDir string, opts server.Options) *env {
	t.Helper()
	eng, err := engine.New(engine.Config{
		DataDir:         dataDir,
		ListenHost:      "127.0.0.1",
		NoDHT:           true,
		DisableTrackers: true,
		NoPortMapping:   true,
		Readahead:       32 << 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	sched := scheduler.New(scheduler.Config{Mode: mode, Lookahead: 1, HeadBytes: 2 * enginetest.PieceLength}, eng)
	svc := server.NewService(eng, sched, opts)
	srv := httptest.NewServer(httpapi.New(httpapi.Config{Version: "test", AddWait: 5 * time.Second}, svc))
	var once sync.Once
	closeAll := func() {
		once.Do(func() {
			srv.Close()
			svc.Close()
			eng.Close()
		})
	}
	t.Cleanup(closeAll)
	return &env{t: t, dataDir: dataDir, eng: eng, svc: svc, http: srv, close: closeAll}
}

func (e *env) delete(hash, query string) int {
	e.t.Helper()
	req, _ := http.NewRequestWithContext(e.t.Context(), "DELETE", e.http.URL+"/api/releases/"+hash+query, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

type releaseResp struct {
	InfoHash string         `json:"infohash"`
	Name     string         `json:"name"`
	State    string         `json:"state"`
	Error    string         `json:"error"`
	Playlist string         `json:"playlist"`
	Tracks   []domain.Track `json:"tracks"`
}

func (e *env) add(torrent []byte) (int, releaseResp) {
	e.t.Helper()
	req, _ := http.NewRequestWithContext(e.t.Context(), "POST", e.http.URL+"/api/releases", bytes.NewReader(torrent))
	req.Header.Set("Content-Type", "application/x-bittorrent")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var r releaseResp
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		e.t.Fatal(err)
	}
	return resp.StatusCode, r
}

// reply is what the tests look at in a response; its body is read and
// closed by then.
type reply struct {
	StatusCode int
	Header     http.Header
}

func (e *env) get(url string, hdr map[string]string) (reply, []byte) {
	e.t.Helper()
	req, _ := http.NewRequestWithContext(e.t.Context(), "GET", url, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return reply{resp.StatusCode, resp.Header}, body
}

func playlistURLs(m3u string) []string {
	var urls []string
	for _, line := range strings.Split(strings.TrimSpace(strings.TrimPrefix(m3u, "\uFEFF")), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			urls = append(urls, line)
		}
	}
	return urls
}

func album() []enginetest.File {
	return []enginetest.File{
		enginetest.RandomFile("03 - Third.flac", 150_000, 3),
		enginetest.RandomFile("01 - First.flac", 200_000, 1),
		enginetest.RandomFile("02 - Second.flac", 120_000, 2),
		enginetest.RandomFile("04 - Fourth.flac", 180_000, 4),
		enginetest.RandomFile("cover.jpg", 20_000, 5),
		enginetest.RandomFile("rip.log", 3_000, 6),
	}
}

func dataOf(files []enginetest.File, path string) []byte {
	for _, f := range files {
		if f.Path == path {
			return f.Data
		}
	}
	panic(path)
}

func TestAddPlayListened(t *testing.T) {
	files := album()
	swarm := enginetest.NewSwarm(t, "Test Artist - Test Album (2024) [FLAC]", files)
	// Reading headers up front fetches a piece per file, which for files this
	// small is the whole file; this test is about what playback downloads.
	e := newEnvWith(t, scheduler.ModeListened, engineDir(t), server.Options{Interval: -1, HeadBudget: -1})

	code, rel := e.add(swarm.Torrent)
	if code != http.StatusCreated || rel.State != "ready" {
		t.Fatalf("add: %d %+v", code, rel)
	}
	if rel.InfoHash != swarm.InfoHash || len(rel.Tracks) != 4 {
		t.Fatalf("release: %+v", rel)
	}
	if rel.Tracks[0].Title != "First" || rel.Tracks[0].Artist != "Test Artist" || rel.Tracks[0].Album != "Test Album" {
		t.Errorf("first track: %+v", rel.Tracks[0])
	}
	// Adding the same torrent again keeps one release.
	if _, again := e.add(swarm.Torrent); again.InfoHash != rel.InfoHash || len(e.svc.Releases()) != 1 {
		t.Errorf("duplicate add created a second release")
	}

	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}

	resp, body := e.get(rel.Playlist, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("playlist: %d", resp.StatusCode)
	}
	urls := playlistURLs(string(body))
	order := []string{"01 - First.flac", "02 - Second.flac", "03 - Third.flac", "04 - Fourth.flac"}
	if len(urls) != len(order) {
		t.Fatalf("playlist urls: %v", urls)
	}
	for i, name := range order {
		if !strings.HasSuffix(urls[i], strings.ReplaceAll(name, " ", "%20")) {
			t.Errorf("url %d = %s, want ...%s", i, urls[i], name)
		}
	}

	// Player opens track 1: a probe of the first bytes, then a seek into the middle,
	// then the full file.
	want := dataOf(files, "01 - First.flac")
	resp, body = e.get(urls[0], map[string]string{"Range": "bytes=0-1023"})
	if resp.StatusCode != 206 || !bytes.Equal(body, want[:1024]) {
		t.Fatalf("probe: %d, %d bytes", resp.StatusCode, len(body))
	}
	resp, body = e.get(urls[0], map[string]string{"Range": "bytes=100000-"})
	if resp.StatusCode != 206 || !bytes.Equal(body, want[100000:]) {
		t.Fatalf("seek: %d, %d bytes", resp.StatusCode, len(body))
	}
	resp, body = e.get(urls[0], nil)
	if resp.StatusCode != 200 || !bytes.Equal(body, want) {
		t.Fatalf("full: %d, %d bytes", resp.StatusCode, len(body))
	}

	// Track 2 is the lookahead: its whole file is Normal, so it completes
	// without being opened. Track 4 is outside the window and never opened.
	second := fileIndex(t, e, rel.InfoHash, "02 - Second.flac")
	fourth := fileIndex(t, e, rel.InfoHash, "04 - Fourth.flac")
	waitFor(t, func() bool { return e.eng.FileCompleted(rel.InfoHash, second) == 120_000 }, "lookahead track completes")
	time.Sleep(300 * time.Millisecond)
	if c := e.eng.FileCompleted(rel.InfoHash, fourth); c > 2*enginetest.PieceLength {
		t.Errorf("track 4 downloaded %d bytes in listened mode", c)
	}

	// Taking the release out of the queue empties the queue playlist, but the
	// release stays: it is on disk and seeding, and its tracks still play.
	if code := e.delete(rel.InfoHash, ""); code != 204 {
		t.Fatalf("remove from queue: %d", code)
	}
	if _, body := e.get(e.http.URL+"/p/queue.m3u", nil); len(playlistURLs(string(body))) != 0 {
		t.Errorf("queue playlist after remove: %s", body)
	}
	if rels := e.svc.Releases(); len(rels) != 1 || rels[0].Queued {
		t.Errorf("releases after remove: %+v", rels)
	}
	if resp, body := e.get(urls[0], nil); resp.StatusCode != 200 || !bytes.Equal(body, want) {
		t.Errorf("track after remove: %d", resp.StatusCode)
	}

	// Purging deletes it for good.
	if code := e.delete(rel.InfoHash, "?purge=1"); code != 204 {
		t.Fatalf("purge: %d", code)
	}
	if resp, _ := e.get(urls[0], nil); resp.StatusCode != 404 {
		t.Errorf("track after purge: %d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(e.dataDir, rel.InfoHash)); !os.IsNotExist(err) {
		t.Errorf("files after purge: %v", err)
	}
}

func TestAlbumModeDownloadsEverything(t *testing.T) {
	files := album()
	swarm := enginetest.NewSwarm(t, "Artist - Album", files)
	e := newEnv(t, scheduler.ModeAlbum)
	_, rel := e.add(swarm.Torrent)
	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	for _, tr := range rel.Tracks {
		waitFor(t, func() bool { return e.eng.FileCompleted(rel.InfoHash, tr.FileIndex) == tr.Size },
			fmt.Sprintf("track %s completes", tr.Path))
	}
}

func TestNoAudioFails(t *testing.T) {
	swarm := enginetest.NewSwarm(t, "Not Music", []enginetest.File{enginetest.RandomFile("readme.txt", 100, 1)})
	e := newEnv(t, scheduler.ModeListened)
	code, rel := e.add(swarm.Torrent)
	if code != http.StatusCreated || rel.State != "failed" || rel.Error == "" {
		t.Fatalf("add: %d %+v", code, rel)
	}
}

func TestMagnetWaitsForMetadata(t *testing.T) {
	e := newEnv(t, scheduler.ModeListened)
	magnet := "magnet:?xt=urn:btih:" + "0123456789abcdef0123456789abcdef01234567&dn=nobody"
	req, _ := http.NewRequestWithContext(t.Context(), "POST", e.http.URL+"/api/releases?wait=200ms", strings.NewReader(magnet))
	req.Header.Set("Content-Type", "text/plain")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var rel releaseResp
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusAccepted || rel.State != "metadata" {
		t.Fatalf("magnet without peers: %d %+v", resp.StatusCode, rel)
	}
	if r, _ := e.get(e.http.URL+"/t/"+rel.InfoHash+"/0", nil); r.StatusCode != http.StatusConflict {
		t.Errorf("track of pending release: %d", r.StatusCode)
	}
}

func fileIndex(t *testing.T, e *env, hash, path string) int {
	t.Helper()
	files, err := e.eng.Files(hash)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.Path == path {
			return f.Index
		}
	}
	t.Fatalf("no file %s", path)
	return -1
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
