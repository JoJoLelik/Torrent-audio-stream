package server_test

import (
	"bytes"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine/enginetest"
	"torrent-audio-stream/internal/flacsplit/flactest"
	"torrent-audio-stream/internal/library"
	"torrent-audio-stream/internal/meta"
	"torrent-audio-stream/internal/scheduler"
	"torrent-audio-stream/internal/server"
)

// tagged is a release the library knows: two FLAC tracks, the first with a
// title tag of its own, an album with a cover, words for the first.
type tagged struct {
	e             *env
	rel           releaseResp
	opts          server.Options
	files         []enginetest.File
	first, second []byte // the tracks without tags
	jpg           []byte
}

const taggedMBID = "8d4f2c6a-1e3b-4a7c-b5d9-0e2f4a6c8b1d"

func newTagged(t *testing.T) tagged {
	first := flactest.Image(4000, 16, 100, 1) // 40 s
	second := flactest.Image(3000, 16, 100, 2)
	files := []enginetest.File{
		{Path: "01 - First.flac", Data: flactest.Tagged(first, "TITLE=First (own tag)", "COMMENT=https://example.org/ripper", "COMMENT=EAC", "ENCODEDBY=www.example.org")},
		{Path: "02 - Second.flac", Data: second},
		{Path: "rip.log", Data: []byte("EAC log")},
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewGray(image.Rect(0, 0, 12, 10)), nil); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ws/2/release-group":
			w.Write([]byte(`{"release-groups":[{"id":"` + taggedMBID + `","score":100,"title":"Album","primary-type":"Album",
				"first-release-date":"2024-03","artist-credit":[{"name":"Artist"}],"tags":[{"count":2,"name":"dream pop"}]}]}`))
		case "/ws/2/release":
			w.Write([]byte(`{"releases":[{"id":"rel-id","status":"Official","media":[{"position":1,"tracks":[
				{"position":1,"title":"First Song","length":40000},{"position":2,"title":"Second Song","length":30000}]}]}]}`))
		case "/ws/2/artist":
			w.Write([]byte(`{"artists":[{"id":"a","name":"Artist","score":100,"tags":[{"count":3,"name":"dream pop"}]}]}`))
		case "/ws/2/genre/all":
			w.Write([]byte("dream pop\n")) // ?fmt=txt
		case "/release-group/" + taggedMBID + "/front-1200":
			w.Write(jpg.Bytes())
		case "/api/search":
			if r.URL.Query().Get("track_name") == "First Song" {
				w.Write([]byte(`[{"id":1,"trackName":"First Song","artistName":"Artist","duration":40,
					"plainLyrics":"one\ntwo","syncedLyrics":"[00:01.00]one\n[00:02.50]two"}]`))
				return
			}
			w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	lib := library.New(library.Options{CacheDir: t.TempDir(), UserAgent: "tas-test",
		MusicBrainz: srv.URL + "/ws/2", CoverArt: srv.URL, LRCLib: srv.URL + "/api", ListenBrainz: srv.URL + "/1"})

	swarm := enginetest.NewSwarm(t, "Artist - Album (2024) [FLAC]", files)
	dataDir := engineDir(t)
	opts := saveOpts(t, dataDir, 0)
	opts.Library, opts.SaveTags = lib, true
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)
	_, rel := e.add(swarm.Torrent)
	waitFor(t, func() bool {
		_, body := e.get(e.http.URL+"/api/releases/"+rel.InfoHash, nil)
		var got struct{ Albums []domain.Album }
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		return len(got.Albums) > 0
	}, "the album is found")
	if err := e.eng.AddPeer(rel.InfoHash, swarm.Seeder); err != nil {
		t.Fatal(err)
	}
	return tagged{e: e, rel: rel, opts: opts, files: files, first: first, second: second, jpg: jpg.Bytes()}
}

// A saved release is the torrent's files as they are, even with the library
// on: nothing added to them, nothing beside them. It goes into its artist's
// folder of the artist's genre.
func TestSaveReleaseAsIs(t *testing.T) {
	tg := newTagged(t)
	e := tg.e
	if code := e.post(e.http.URL + "/api/releases/" + tg.rel.InfoHash + "/save"); code != 200 {
		t.Fatalf("save: %d", code)
	}
	var r domain.Release
	waitFor(t, func() bool {
		r = release(t, e.svc, tg.rel.InfoHash)
		if r.SavedTo != "" || r.SaveError != "" {
			return true
		}
		e.svc.Housekeep()
		return false
	}, "release saved")
	if r.SaveError != "" {
		t.Fatal(r.SaveError)
	}
	if want := filepath.Join(tg.opts.SavedDir, "Dream Pop", "Artist", "Artist - Album (2024) [FLAC]"); r.SavedTo != want {
		t.Errorf("saved to %s, want %s", r.SavedTo, want)
	}
	checkCopy(t, r.SavedTo, tg.files)
	if es, _ := os.ReadDir(r.SavedTo); len(es) != len(tg.files) {
		t.Errorf("%d files in the copy, want %d", len(es), len(tg.files))
	}
}

// A saved song gets what the library knows: tags its file lacks, the cover,
// the words in the file and as .lrc beside it, a cover.jpg in its folder,
// which is named by the album the library found. A note of the rip with a
// link goes. The audio is the
// torrent's, and the torrent's file stays as it is.
func TestSaveTrackWithTags(t *testing.T) {
	tg := newTagged(t)
	e := tg.e
	r := release(t, e.svc, tg.rel.InfoHash)
	file, _ := strconv.Atoi(trackFile(t, r, "01 - First.flac"))
	if _, err := e.svc.AddTrack("", tg.rel.InfoHash, file, 0); err != nil {
		t.Fatal(err)
	}
	var st domain.SavedTrack
	waitFor(t, func() bool {
		e.svc.Housekeep()
		st = playlist(t, e.svc, server.DownloadsName).Tracks[0]
		return st.State != domain.TrackSaving
	}, "track saved")
	if st.State != domain.TrackSaved || st.Path != "Dream Pop/Artist/2024 - Album/01 - First Song.flac" {
		t.Fatalf("saved %+v", st)
	}
	dir := filepath.Join(tg.opts.SavedDir, "Dream Pop", "Artist", "2024 - Album")
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	got := read("01 - First Song.flac")
	// The audio as it was: the frames after the stream info.
	if !bytes.HasSuffix(got, tg.first[42:]) {
		t.Error("audio frames changed")
	}
	info, _ := meta.ReadFLAC(got)
	if info.Title != "First (own tag)" || info.Artist != "Artist" || info.Album != "Album" {
		t.Errorf("tags: %+v", info)
	}
	for _, want := range []string{"DATE=2024", "GENRE=Dream Pop", "TRACKNUMBER=1", "MUSICBRAINZ_RELEASEGROUPID=" + taggedMBID, "image/jpeg",
		"LYRICS=[00:01.00]one\n[00:02.50]two", "COMMENT=EAC"} {
		if !bytes.Contains(got, []byte(want)) {
			t.Errorf("no %q", want)
		}
	}
	if bytes.Contains(got, []byte("example.org")) {
		t.Error("the link is kept")
	}
	if w := string(read("01 - First Song.lrc")); w != "[00:01.00]one\n[00:02.50]two\n" {
		t.Errorf("lrc %q", w)
	}
	if !bytes.Equal(read("cover.jpg"), tg.jpg) {
		t.Error("cover.jpg")
	}
	// What is seeded is the torrent's.
	_, body := e.get(e.http.URL+"/t/"+tg.rel.InfoHash+"/"+strconv.Itoa(file), nil)
	if !bytes.Equal(body, tg.files[0].Data) {
		t.Errorf("file served changed: %d bytes", len(body))
	}
	if strings.Contains(st.Path, "\\") {
		t.Errorf("path with backslashes: %s", st.Path)
	}
}

// Fixing a playlist brings a song saved before to what saving does now:
// the words into its tags and beside it, the rip's link out, the audio as
// it was. A second pass has nothing to do.
func TestFixPlaylist(t *testing.T) {
	tg := newTagged(t)
	e := tg.e
	r := release(t, e.svc, tg.rel.InfoHash)
	file, _ := strconv.Atoi(trackFile(t, r, "01 - First.flac"))
	if _, err := e.svc.AddTrack("", tg.rel.InfoHash, file, 0); err != nil {
		t.Fatal(err)
	}
	var st domain.SavedTrack
	waitFor(t, func() bool {
		e.svc.Housekeep()
		st = playlist(t, e.svc, server.DownloadsName).Tracks[0]
		return st.State != domain.TrackSaving
	}, "track saved")
	// As an old version left it: the rip's file, nothing beside it.
	p := filepath.Join(tg.opts.SavedDir, filepath.FromSlash(st.Path))
	lrcPath := strings.TrimSuffix(p, ".flac") + ".lrc"
	if err := os.WriteFile(p, tg.files[0].Data, 0o644); err != nil {
		t.Fatal(err)
	}
	os.Remove(lrcPath)

	fix := func() domain.FixJob {
		t.Helper()
		if code := e.post(e.http.URL + "/api/playlists/" + url.PathEscape(server.DownloadsName) + "/fix"); code != http.StatusAccepted {
			t.Fatalf("fix: %d", code)
		}
		var j *domain.FixJob
		waitFor(t, func() bool {
			j = playlist(t, e.svc, server.DownloadsName).Fix
			return j != nil && !j.Running
		}, "fixed")
		return *j
	}
	if j := fix(); j != (domain.FixJob{Done: 1, Total: 1, Fixed: 1}) {
		t.Errorf("fix %+v", j)
	}
	got := readFile(t, p)
	if !strings.Contains(got, "LYRICS=[00:01.00]one\n[00:02.50]two") || strings.Contains(got, "example.org") || !strings.Contains(got, "COMMENT=EAC") {
		t.Error("tags not fixed")
	}
	if !strings.HasSuffix(got, string(tg.first[42:])) {
		t.Error("audio frames changed")
	}
	if w := readFile(t, lrcPath); w != "[00:01.00]one\n[00:02.50]two\n" {
		t.Errorf("lrc %q", w)
	}
	if j := fix(); j != (domain.FixJob{Done: 1, Total: 1}) {
		t.Errorf("second fix %+v", j)
	}
}

func trackFile(t *testing.T, r domain.Release, p string) string {
	for _, tr := range r.Tracks {
		if tr.Path == p {
			return strconv.Itoa(tr.FileIndex)
		}
	}
	t.Fatalf("no track %s", p)
	return ""
}
