package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/library"
	"torrent-audio-stream/internal/search"
	"torrent-audio-stream/internal/seedpolicy"
	"torrent-audio-stream/pkg/supportreport"
)

type nopCloser struct{ io.ReadSeeker }

func (nopCloser) Close() error { return nil }

type fakeBackend struct {
	releases []domain.Release
	data     map[domain.TrackRef][]byte
	opened   []domain.TrackRef
	added    []domain.Source
	removed  []string
	deleted  []string
	playing  *domain.Playing
	wait     chan struct{} // reads of tracks wait for it to close
}

type waitReader struct {
	*bytes.Reader
	wait chan struct{}
}

func (r *waitReader) Read(p []byte) (int, error) {
	<-r.wait
	return r.Reader.Read(p)
}

func (f *fakeBackend) Delete(hash string) error {
	if _, ok := f.Release(hash); !ok {
		return domain.ErrNotFound
	}
	f.deleted = append(f.deleted, hash)
	return nil
}

func (f *fakeBackend) Save(hash string) error   { return f.mark(hash, true) }
func (f *fakeBackend) Unsave(hash string) error { return f.mark(hash, false) }

func (f *fakeBackend) mark(hash string, save bool) error {
	for i := range f.releases {
		if f.releases[i].InfoHash == hash {
			f.releases[i].Save = save
			return nil
		}
	}
	return domain.ErrNotFound
}

func (f *fakeBackend) Verdict(r domain.Release) seedpolicy.Verdict { return seedpolicy.Seeding }

func (f *fakeBackend) Cache() domain.CacheStats { return domain.CacheStats{Used: 7, Limit: 100} }

func (f *fakeBackend) Downloads() domain.Downloads {
	return domain.Downloads{Files: []domain.Download{{InfoHash: "aa", Release: "A", FileIndex: 1, Path: "02 - Second.flac", Size: 10, Completed: 4, Why: domain.DownloadTrack}}, Metadata: []domain.Pending{}}
}

func (f *fakeBackend) Lyrics(ctx context.Context, hash string, file, number int) (library.Lyrics, error) {
	switch {
	case hash == "down":
		return library.Lyrics{}, errors.New("lrclib: 503")
	case file == 2 && number == 3:
		return library.Lyrics{Plain: "words", Synced: []library.LyricLine{{At: time.Second, Text: "words"}}}, nil
	}
	return library.Lyrics{}, domain.ErrNotFound
}

func (f *fakeBackend) SimilarArtists(ctx context.Context, mbid string) ([]library.Similar, error) {
	switch mbid {
	case "s":
		return []library.Similar{{MBID: "iron-lantern", Name: "Iron Lantern", Score: 2}}, nil
	case "down":
		return nil, errors.New("listenbrainz: 503")
	}
	return nil, domain.ErrNotFound
}

func (f *fakeBackend) Recommendations(ctx context.Context) ([]library.Similar, error) {
	return []library.Similar{{Name: "Grey Harbor", Because: []string{"Black Meridian"}}}, nil
}

func (f *fakeBackend) Playing() (domain.Playing, bool) {
	if f.playing == nil {
		return domain.Playing{}, false
	}
	return *f.playing, true
}

func (f *fakeBackend) Cover(ctx context.Context, mbid string) ([]byte, error) {
	switch mbid {
	case "with-cover":
		return []byte("\xff\xd8\xff\xe0 jpeg"), nil
	case "a-page":
		return []byte("<html><script>alert(1)</script></html>"), nil
	}
	return nil, domain.ErrNotFound
}

func (f *fakeBackend) Add(ctx context.Context, src domain.Source) (domain.Release, error) {
	f.added = append(f.added, src)
	return domain.Release{InfoHash: "new", State: domain.StateMetadata}, nil
}

func (f *fakeBackend) Remove(hash string) error {
	for _, r := range f.releases {
		if r.InfoHash == hash {
			f.removed = append(f.removed, hash)
			return nil
		}
	}
	return domain.ErrNotFound
}

func (f *fakeBackend) Releases() []domain.Release { return f.releases }

func (f *fakeBackend) ReleasesBrief() []domain.Release {
	out := slices.Clone(f.releases)
	for i := range out {
		out[i].Tracks, out[i].Albums = nil, nil
	}
	return out
}

func (f *fakeBackend) Release(hash string) (domain.Release, bool) {
	for _, r := range f.releases {
		if r.InfoHash == hash {
			return r, true
		}
	}
	return domain.Release{}, false
}

func (f *fakeBackend) Stats(hash string) (domain.TransferStats, error) {
	return domain.TransferStats{Peers: 3}, nil
}

func (f *fakeBackend) Track(hash string, file int) (domain.Track, error) {
	r, ok := f.Release(hash)
	if !ok {
		return domain.Track{}, domain.ErrNotFound
	}
	if r.State != domain.StateReady {
		return domain.Track{}, domain.ErrNotReady
	}
	for _, t := range r.Tracks {
		if t.FileIndex == file {
			return t, nil
		}
	}
	return domain.Track{}, domain.ErrNotFound
}

func (f *fakeBackend) OpenTrack(ctx context.Context, hash string, file int) (io.ReadSeekCloser, domain.Track, error) {
	t, err := f.Track(hash, file)
	if err != nil {
		return nil, domain.Track{}, err
	}
	f.opened = append(f.opened, t.Ref())
	if f.wait != nil {
		return nopCloser{&waitReader{bytes.NewReader(f.data[t.Ref()]), f.wait}}, t, nil
	}
	return nopCloser{bytes.NewReader(f.data[t.Ref()])}, t, nil
}

func (f *fakeBackend) OpenPart(ctx context.Context, hash string, file, number int) (io.ReadSeekCloser, int64, domain.Track, error) {
	return nil, 0, domain.Track{}, domain.ErrNotFound
}

func newFake() *fakeBackend {
	data := make([]byte, 1000)
	for i := range data {
		data[i] = byte(i)
	}
	return &fakeBackend{
		releases: []domain.Release{
			{InfoHash: "aa", Name: "Artist - Album", State: domain.StateReady, Queued: true, Tracks: []domain.Track{
				{InfoHash: "aa", FileIndex: 2, Path: "Album/01 - First Song.flac", Title: "First Song", Artist: "Artist", Size: 1000, MIME: "audio/flac"},
				{InfoHash: "aa", FileIndex: 0, Path: "Album/02 - Second.flac", Title: "Second", Size: 10, MIME: "audio/flac"},
			}},
			{InfoHash: "bb", State: domain.StateMetadata},
		},
		data: map[domain.TrackRef][]byte{
			{InfoHash: "aa", FileIndex: 2}: data,
			{InfoHash: "aa", FileIndex: 0}: make([]byte, 10),
		},
	}
}

func do(t *testing.T, h http.Handler, method, target string, body io.Reader, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, body)
	req.RemoteAddr = "127.0.0.1:50000" // the page on this computer; remote() for a phone
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestDownloads(t *testing.T) {
	rec := do(t, New(Config{}, newFake()), "GET", "/api/downloads", nil, nil)
	var got domain.Downloads
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s %v", rec.Code, rec.Body.String(), err)
	}
	if len(got.Files) != 1 || got.Files[0].Why != domain.DownloadTrack || got.Files[0].Completed != 4 {
		t.Errorf("downloads: %+v", got)
	}
}

func TestTrackFull(t *testing.T) {
	fb := newFake()
	h := New(Config{}, fb)
	rec := do(t, h, "GET", "/t/aa/2/01%20-%20First%20Song.flac", nil, nil)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "audio/flac" {
		t.Errorf("content-type %q", ct)
	}
	if rec.Header().Get("Accept-Ranges") != "bytes" || rec.Header().Get("Content-Length") != "1000" {
		t.Errorf("headers %v", rec.Header())
	}
	if rec.Body.Len() != 1000 {
		t.Errorf("body %d bytes", rec.Body.Len())
	}
	if len(fb.opened) != 1 {
		t.Errorf("opened %v", fb.opened)
	}
}

func TestTrackRange(t *testing.T) {
	h := New(Config{}, newFake())
	rec := do(t, h, "GET", "/t/aa/2", nil, map[string]string{"Range": "bytes=500-509"})
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status %d", rec.Code)
	}
	if cr := rec.Header().Get("Content-Range"); cr != "bytes 500-509/1000" {
		t.Errorf("content-range %q", cr)
	}
	want := []byte{244, 245, 246, 247, 248, 249, 250, 251, 252, 253} // byte(500..509)
	if !bytes.Equal(rec.Body.Bytes(), want) {
		t.Errorf("body %v", rec.Body.Bytes())
	}

	rec = do(t, h, "GET", "/t/aa/2", nil, map[string]string{"Range": "bytes=990-"})
	if rec.Code != http.StatusPartialContent || rec.Body.Len() != 10 {
		t.Errorf("open-ended range: %d, %d bytes", rec.Code, rec.Body.Len())
	}
}

func TestTrackHeadDoesNotOpen(t *testing.T) {
	fb := newFake()
	h := New(Config{}, fb)
	rec := do(t, h, "HEAD", "/t/aa/2/x.flac", nil, nil)
	if rec.Code != 200 || rec.Header().Get("Content-Length") != "1000" || rec.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("HEAD: %d %v", rec.Code, rec.Header())
	}
	if len(fb.opened) != 0 {
		t.Errorf("HEAD opened a reader")
	}
}

func TestTrackErrors(t *testing.T) {
	h := New(Config{}, newFake())
	for target, code := range map[string]int{
		"/t/zz/0": 404,
		"/t/aa/9": 404,
		"/t/aa/x": 400,
		"/t/bb/0": 409,
	} {
		if rec := do(t, h, "GET", target, nil, nil); rec.Code != code {
			t.Errorf("%s: %d, want %d", target, rec.Code, code)
		}
	}
}

func TestCover(t *testing.T) {
	h := New(Config{}, newFake())
	rec := do(t, h, "GET", "/api/covers/with-cover", nil, nil)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" || rec.Header().Get("Cache-Control") == "" {
		t.Errorf("cover: %d %v", rec.Code, rec.Header())
	}
	if rec := do(t, h, "GET", "/api/covers/none", nil, nil); rec.Code != 404 {
		t.Errorf("no cover: %d", rec.Code)
	}
	// A page where an image should be is not served as a page of ours.
	if rec := do(t, h, "GET", "/api/covers/a-page", nil, nil); rec.Code != 404 || strings.Contains(rec.Body.String(), "<script>") {
		t.Errorf("a page as a cover: %d %q", rec.Code, rec.Body.String())
	}
}

type fakeSearch struct{ lossless bool }

func (f *fakeSearch) Search(ctx context.Context, q string, lossless bool) (search.Answer, error) {
	f.lossless = lossless
	if strings.TrimSpace(q) == "" {
		return search.Answer{}, search.ErrEmpty
	}
	return search.Answer{Query: q, Errors: map[string]string{"nowhere": "down"}}, nil
}

func TestSearch(t *testing.T) {
	if rec := do(t, New(Config{}, newFake()), "GET", "/api/search?q=x", nil, nil); rec.Code != 404 {
		t.Errorf("search off: %d", rec.Code)
	}
	fs := &fakeSearch{}
	h := New(Config{Search: fs}, newFake())
	rec := do(t, h, "GET", "/api/search?q=harbor&lossless=1", nil, nil)
	var ans search.Answer
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil {
		t.Fatal(err)
	}
	if rec.Code != 200 || ans.Query != "harbor" || ans.Results == nil || ans.Errors["nowhere"] != "down" || !fs.lossless {
		t.Errorf("search: %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"results":[]`) {
		t.Errorf("nothing found is an empty list, not null: %s", rec.Body)
	}
	if rec := do(t, h, "GET", "/api/search?q=", nil, nil); rec.Code != 400 {
		t.Errorf("empty query: %d", rec.Code)
	}
}

type fakeGenres struct {
	genres []string
	offset int
}

func (f *fakeGenres) FindSongs(ctx context.Context, q string) ([]library.Song, error) {
	return []library.Song{{Title: "Glass Rain", Artist: "Pale Signal", Albums: []library.SongAlbum{{MBID: "g", Title: "Low Orbit", Year: 2003, Kind: "album"}}}}, nil
}

func (f *fakeGenres) FindArtists(ctx context.Context, q string) ([]library.Artist, error) {
	if q == "down" {
		return nil, errors.New("503")
	}
	return []library.Artist{{MBID: "s", Name: q}}, nil
}

func (f *fakeGenres) Discography(ctx context.Context, mbid string) (library.Discography, error) {
	if mbid != "s" {
		return library.Discography{}, library.ErrNotFound
	}
	return library.Discography{Artist: library.Artist{MBID: "s", Name: "Ashen Crown"},
		Groups: []library.DiscGroup{{MBID: "stones", Title: "Old Stones", Year: 1996, Kind: "album"}}}, nil
}

func (f *fakeGenres) Genres(ctx context.Context) ([]string, error) {
	return []string{"dream pop", "space rock"}, nil
}

func (f *fakeGenres) ArtistsOf(ctx context.Context, genres []string, offset int) (library.Page[library.Artist], error) {
	f.genres, f.offset = genres, offset
	if len(genres) == 0 {
		return library.Page[library.Artist]{}, library.ErrNoGenre
	}
	if genres[0] == "down" {
		return library.Page[library.Artist]{}, errors.New("musicbrainz.org: 503 Service Unavailable")
	}
	return library.Page[library.Artist]{Items: []library.Artist{{Name: "Ashen Crown", Listeners: 7}}, Offset: offset, Next: offset + 100, Total: 881}, nil
}

func (f *fakeGenres) CompilationsOf(ctx context.Context, genres []string, offset int) (library.Page[library.Compilation], error) {
	return library.Page[library.Compilation]{Items: []library.Compilation{{Title: "Tribute to Nobody III", Year: 2003}}}, nil
}

func TestGenres(t *testing.T) {
	if rec := do(t, New(Config{}, newFake()), "GET", "/api/genres", nil, nil); rec.Code != 404 {
		t.Errorf("library off: %d", rec.Code)
	}
	fg := &fakeGenres{}
	h := New(Config{Library: fg}, newFake())
	if rec := do(t, h, "GET", "/api/genres", nil, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"space rock"`) {
		t.Errorf("genres: %d %s", rec.Code, rec.Body)
	}
	rec := do(t, h, "GET", "/api/genres/artists?genre=space+rock&genre=dream%20pop&offset=100", nil, nil)
	var p library.Page[library.Artist]
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if rec.Code != 200 || len(p.Items) != 1 || p.Items[0].Name != "Ashen Crown" || p.Next != 200 || p.Total != 881 {
		t.Errorf("artists: %d %s", rec.Code, rec.Body)
	}
	if strings.Join(fg.genres, ",") != "space rock,dream pop" || fg.offset != 100 {
		t.Errorf("asked for %q from %d", fg.genres, fg.offset)
	}
	if rec := do(t, h, "GET", "/api/genres/compilations?genre=space+rock", nil, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Tribute to Nobody") {
		t.Errorf("compilations: %d %s", rec.Code, rec.Body)
	}
	for u, code := range map[string]int{
		"/api/genres/artists":                       400,
		"/api/genres/artists?genre=x&offset=-1":     400,
		"/api/genres/artists?genre=down":            502,
		"/api/genres/compilations?genre=x&offset=a": 400,
		"/api/artists":                              400,
		"/api/artists?q=down":                       502,
		"/api/artists/nobody":                       404,
	} {
		if rec := do(t, h, "GET", u, nil, nil); rec.Code != code {
			t.Errorf("%s: %d %s, want %d", u, rec.Code, rec.Body, code)
		}
	}
}

func TestArtists(t *testing.T) {
	if rec := do(t, New(Config{}, newFake()), "GET", "/api/artists?q=x", nil, nil); rec.Code != 404 {
		t.Errorf("library off: %d", rec.Code)
	}
	h := New(Config{Library: &fakeGenres{}}, newFake())
	rec := do(t, h, "GET", "/api/artists?q=Ashen+Crown", nil, nil)
	var as struct{ Artists []library.Artist }
	if err := json.Unmarshal(rec.Body.Bytes(), &as); err != nil {
		t.Fatal(err)
	}
	if rec.Code != 200 || len(as.Artists) != 1 || as.Artists[0].Name != "Ashen Crown" {
		t.Errorf("artists: %d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, "GET", "/api/songs?q=pale+signal+glass+rain", nil, nil)
	var ss struct{ Songs []library.Song }
	if err := json.Unmarshal(rec.Body.Bytes(), &ss); err != nil {
		t.Fatal(err)
	}
	if rec.Code != 200 || len(ss.Songs) != 1 || ss.Songs[0].Albums[0].Title != "Low Orbit" {
		t.Errorf("songs: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "GET", "/api/songs?q=", nil, nil); rec.Code != 400 {
		t.Errorf("songs without a query: %d", rec.Code)
	}
	rec = do(t, h, "GET", "/api/artists/s", nil, nil)
	var d library.Discography
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if rec.Code != 200 || d.Artist.Name != "Ashen Crown" || len(d.Groups) != 1 || d.Groups[0].Kind != "album" {
		t.Errorf("discography: %d %s", rec.Code, rec.Body)
	}
}

type fakeSettings struct {
	saved     map[string]string
	restarted bool
}

func (f *fakeSettings) View() (any, error) { return map[string]any{"saved": f.saved}, nil }
func (f *fakeSettings) Save(v map[string]string) error {
	if v["mode"] == "bad" {
		return fmt.Errorf("%w: Что качать: одно из [listened album]", ErrBadSettings)
	}
	f.saved = v
	return nil
}
func (f *fakeSettings) Restart() error { f.restarted = true; return nil }

func TestSettings(t *testing.T) {
	off := New(Config{}, newFake())
	for _, u := range []string{"/settings", "/api/settings"} {
		if rec := do(t, off, "GET", u, nil, nil); rec.Code != 404 {
			t.Errorf("%s with no settings: %d", u, rec.Code)
		}
	}
	fs := &fakeSettings{}
	h := New(Config{Settings: fs}, newFake())
	if rec := do(t, h, "GET", "/settings", nil, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Настройки") {
		t.Errorf("page: %d", rec.Code)
	}
	rec := do(t, h, "PUT", "/api/settings", strings.NewReader(`{"mode":"album"}`), nil)
	if rec.Code != 200 || fs.saved["mode"] != "album" || !strings.Contains(rec.Body.String(), `"album"`) {
		t.Errorf("save: %d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, "PUT", "/api/settings", strings.NewReader(`{"mode":"bad"}`), nil)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), `"Что качать: одно из [listened album]"`) {
		t.Errorf("bad value: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "PUT", "/api/settings", strings.NewReader(`{"mode":1}`), nil); rec.Code != 400 {
		t.Errorf("not strings: %d", rec.Code)
	}
	if rec := do(t, h, "POST", "/api/restart", nil, nil); rec.Code != 202 || !fs.restarted {
		t.Errorf("restart: %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/api/health", nil, nil); !strings.Contains(rec.Body.String(), `"started"`) {
		t.Errorf("health without the start: %s", rec.Body)
	}
}

func TestQueuePlaylist(t *testing.T) {
	h := New(Config{}, newFake())
	rec := do(t, h, "GET", "http://127.0.0.1:8080/p/queue.m3u8", nil, nil)
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "audio/x-mpegurl") {
		t.Errorf("content-type %q", ct)
	}
	want := "#EXTM3U\n" +
		"#EXTINF:-1,Artist - First Song\n" +
		"http://127.0.0.1:8080/t/aa/2/01%20-%20First%20Song.flac\n" +
		"#EXTINF:-1,Second\n" +
		"http://127.0.0.1:8080/t/aa/0/02%20-%20Second.flac\n"
	if rec.Body.String() != want {
		t.Errorf("playlist:\n%s\nwant:\n%s", rec.Body, want)
	}
}

func TestReleasePlaylist(t *testing.T) {
	h := New(Config{}, newFake())
	rec := do(t, h, "GET", "http://host/p/r/aa.m3u8", nil, nil)
	if rec.Code != 200 || strings.Count(rec.Body.String(), "#EXTINF") != 2 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, "GET", "http://host/p/r/aa.m3u", nil, nil)
	if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "\uFEFF#EXTM3U\n") || strings.Count(rec.Body.String(), "#EXTINF") != 2 {
		t.Errorf(".m3u: %d %q", rec.Code, rec.Body)
	}
	if strings.HasPrefix(do(t, h, "GET", "http://host/p/r/aa.m3u8", nil, nil).Body.String(), "\uFEFF") {
		t.Errorf(".m3u8 must not start with a BOM")
	}
	if rec := do(t, h, "GET", "/p/queue.m3u", nil, nil); rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Disposition"), "queue.m3u") {
		t.Errorf("queue .m3u: %d %v", rec.Code, rec.Header())
	}
	if rec := do(t, h, "GET", "/p/r/zz.m3u8", nil, nil); rec.Code != 404 {
		t.Errorf("unknown release: %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/p/r/aa", nil, nil); rec.Code != 404 {
		t.Errorf("no suffix: %d", rec.Code)
	}
}

func TestAddSources(t *testing.T) {
	fb := newFake()
	h := New(Config{}, fb)
	magnet := "magnet:?xt=urn:btih:" + "0123456789abcdef0123456789abcdef01234567"

	cases := []struct {
		ct, body string
		kind     domain.SourceKind
	}{
		{"application/json", `{"magnet":"` + magnet + `"}`, domain.SourceMagnet},
		{"text/plain", magnet + "\n", domain.SourceMagnet},
		{"application/x-bittorrent", "d4:infod4:name1:xee", domain.SourceTorrent},
		{"", "d4:infoe", domain.SourceTorrent},
	}
	for _, c := range cases {
		rec := do(t, h, "POST", "/api/releases", strings.NewReader(c.body), map[string]string{"Content-Type": c.ct})
		if rec.Code != http.StatusAccepted {
			t.Errorf("%s: status %d %s", c.ct, rec.Code, rec.Body)
			continue
		}
		var v struct {
			InfoHash string `json:"infohash"`
			Playlist string `json:"playlist"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		if v.InfoHash != "new" || !strings.HasSuffix(v.Playlist, "/p/r/new.m3u") {
			t.Errorf("%s: response %s", c.ct, rec.Body)
		}
		if got := fb.added[len(fb.added)-1].Kind; got != c.kind {
			t.Errorf("%s: kind %s, want %s", c.ct, got, c.kind)
		}
	}

	for _, bad := range []string{"", "hello", `{"magnet":"http://x"}`} {
		ct := "text/plain"
		if strings.HasPrefix(bad, "{") {
			ct = "application/json"
		}
		if rec := do(t, h, "POST", "/api/releases", strings.NewReader(bad), map[string]string{"Content-Type": ct}); rec.Code != 400 {
			t.Errorf("bad source %q: %d", bad, rec.Code)
		}
	}
}

func TestReleasesAPI(t *testing.T) {
	fb := newFake()
	h := New(Config{Version: "test"}, fb)

	rec := do(t, h, "GET", "/api/releases", nil, nil)
	var list struct {
		Playlist string            `json:"playlist"`
		Cache    domain.CacheStats `json:"cache"`
		Releases []struct {
			InfoHash string                `json:"infohash"`
			Tracks   []domain.Track        `json:"tracks"`
			Stats    *domain.TransferStats `json:"stats"`
		} `json:"releases"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err, rec.Body)
	}
	if len(list.Releases) != 2 || list.Releases[0].Stats == nil || list.Releases[0].Stats.Peers != 3 || list.Cache.Limit != 100 {
		t.Errorf("list: %s", rec.Body)
	}
	if list.Releases[1].Tracks == nil {
		t.Errorf("tracks of a pending release should be [] not null")
	}

	if rec := do(t, h, "GET", "/api/releases/aa", nil, nil); rec.Code != 200 {
		t.Errorf("get: %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/api/releases/zz", nil, nil); rec.Code != 404 {
		t.Errorf("get unknown: %d", rec.Code)
	}
	if rec := do(t, h, "DELETE", "/api/releases/aa", nil, nil); rec.Code != 204 || len(fb.removed) != 1 || len(fb.deleted) != 0 {
		t.Errorf("delete: %d", rec.Code)
	}
	if rec := do(t, h, "DELETE", "/api/releases/aa?purge=1", nil, nil); rec.Code != 204 || len(fb.deleted) != 1 {
		t.Errorf("purge: %d %v", rec.Code, fb.deleted)
	}
	if rec := do(t, h, "DELETE", "/api/releases/zz", nil, nil); rec.Code != 404 {
		t.Errorf("delete unknown: %d", rec.Code)
	}
	if rec := do(t, h, "POST", "/api/releases/aa/save", nil, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"save":true`) {
		t.Errorf("save: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "DELETE", "/api/releases/aa/save", nil, nil); rec.Code != 200 || strings.Contains(rec.Body.String(), `"save"`) {
		t.Errorf("unsave: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "POST", "/api/releases/zz/save", nil, nil); rec.Code != 404 {
		t.Errorf("save unknown: %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/api/health", nil, nil); !strings.Contains(rec.Body.String(), `"test"`) {
		t.Errorf("health: %s", rec.Body)
	}
}

func TestUIPage(t *testing.T) {
	h := New(Config{}, newFake())
	rec := do(t, h, "GET", "/", nil, nil)
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") ||
		!strings.Contains(rec.Body.String(), "/api/releases") {
		t.Fatalf("GET /: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	// Only the root itself, not a catch-all.
	if rec := do(t, h, "GET", "/nope", nil, nil); rec.Code != 404 {
		t.Errorf("GET /nope: %d", rec.Code)
	}
}

// Parts of a FLAC image are files of their own; parts of other images are
// the whole image with VLC's start and stop options.
func TestPlaylistParts(t *testing.T) {
	tracks := []domain.Track{
		{InfoHash: "aa", FileIndex: 4, Path: "A/img.flac", Number: 2, Title: "Song", Start: 90 * time.Second, End: 150 * time.Second},
		{InfoHash: "aa", FileIndex: 5, Path: "B/img.ape", Number: 1, Title: "Intro", End: 61500 * time.Millisecond},
	}
	rec := httptest.NewRecorder()
	writeM3U(rec, "queue.m3u", "http://h", tracks)
	got := strings.TrimPrefix(rec.Body.String(), "\uFEFF")
	want := "#EXTM3U\n" +
		"#EXTINF:60,Song\nhttp://h/c/aa/4/2/02.%20Song.flac\n" +
		"#EXTINF:62,Intro\n#EXTVLCOPT:start-time=0.000\n#EXTVLCOPT:stop-time=61.500\nhttp://h/t/aa/5/01.%20Intro.ape\n"
	if got != want {
		t.Errorf("playlist:\n%s\nwant:\n%s", got, want)
	}
}

type fakePlayer struct {
	Kind   string `json:"kind"`
	opened []string
}

func (p *fakePlayer) Open(playlist string) error {
	p.opened = append(p.opened, playlist)
	return nil
}

// The player gets a playlist file with the daemon's own address in it, not
// the address the request came to.
func TestOpenInPlayer(t *testing.T) {
	fp := &fakePlayer{Kind: "aimp"}
	dir := t.TempDir()
	h := New(Config{Player: fp, PlaylistDir: dir, LocalURL: "http://127.0.0.1:8080"}, newFake())

	if rec := do(t, h, "GET", "/api/player", nil, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"aimp"`) {
		t.Errorf("get player: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "POST", "/api/player", nil, nil); rec.Code != 200 || len(fp.opened) != 1 {
		t.Fatalf("open queue: %d %s", rec.Code, rec.Body)
	}
	if fp.opened[0] != filepath.Join(dir, "queue.m3u") {
		t.Errorf("opened %q", fp.opened[0])
	}
	data, err := os.ReadFile(fp.opened[0])
	if err != nil || !strings.HasPrefix(string(data), "\uFEFF#EXTM3U\n") ||
		!strings.Contains(string(data), "http://127.0.0.1:8080/t/aa/2/") || strings.Count(string(data), "#EXTINF") != 2 {
		t.Errorf("playlist file: %v\n%s", err, data)
	}

	if rec := do(t, h, "POST", "/api/player?release=aa", nil, nil); rec.Code != 200 || fp.opened[1] != filepath.Join(dir, "aa.m3u") {
		t.Errorf("open release: %d %s %v", rec.Code, rec.Body, fp.opened)
	}
	// From the second track: the playlist starts with it.
	if rec := do(t, h, "POST", "/api/player?release=aa&file=0", nil, nil); rec.Code != 200 {
		t.Errorf("open from a track: %d %s", rec.Code, rec.Body)
	} else if data, _ := os.ReadFile(fp.opened[2]); strings.Count(string(data), "#EXTINF") != 1 || !strings.Contains(string(data), "/t/aa/0/") {
		t.Errorf("from a track:\n%s", data)
	}
	if rec := do(t, h, "POST", "/api/player?release=aa&file=9", nil, nil); rec.Code != 404 {
		t.Errorf("no such track: %d", rec.Code)
	}
	if rec := do(t, h, "POST", "/api/player?release=bb", nil, nil); rec.Code != 409 {
		t.Errorf("release without tracks: %d", rec.Code)
	}
	if rec := do(t, h, "POST", "/api/player?release=zz", nil, nil); rec.Code != 404 {
		t.Errorf("unknown release: %d", rec.Code)
	}

	none := New(Config{}, newFake())
	if rec := do(t, none, "GET", "/api/player", nil, nil); rec.Code != 404 {
		t.Errorf("no player: %d", rec.Code)
	}
}

func TestLyricsAndPlaying(t *testing.T) {
	fb := newFake()
	h := New(Config{}, fb)
	rec := do(t, h, "GET", "/api/lyrics/h/2?n=3", nil, nil)
	var l library.Lyrics
	if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	if rec.Code != 200 || l.Plain != "words" || len(l.Synced) != 1 || l.Synced[0].At != time.Second {
		t.Errorf("lyrics: %d %s", rec.Code, rec.Body)
	}
	for u, code := range map[string]int{
		"/api/lyrics/h/2":     404,
		"/api/lyrics/h/x":     400,
		"/api/lyrics/h/2?n=a": 400,
		"/api/lyrics/down/2":  502,
	} {
		if rec := do(t, h, "GET", u, nil, nil); rec.Code != code {
			t.Errorf("%s: %d %s, want %d", u, rec.Code, rec.Body, code)
		}
	}

	if rec := do(t, h, "GET", "/api/playing", nil, nil); rec.Code != 204 {
		t.Errorf("nothing plays: %d %s", rec.Code, rec.Body)
	}
	fb.playing = &domain.Playing{InfoHash: "h", Track: domain.Track{FileIndex: 2, Title: "Old Stones"}, Position: 30 * time.Second}
	rec = do(t, h, "GET", "/api/playing", nil, nil)
	var p domain.Playing
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if rec.Code != 200 || p.Track.Title != "Old Stones" || p.Position != 30*time.Second || p.InfoHash != "h" {
		t.Errorf("playing: %d %s", rec.Code, rec.Body)
	}
}

func TestSimilarAndRecommendations(t *testing.T) {
	h := New(Config{}, newFake())
	for u, want := range map[string]string{
		"/api/artists/s/similar": `"name":"Iron Lantern"`,
		"/api/recommendations":   `"shelves":[`,
	} {
		if rec := do(t, h, "GET", u, nil, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d %s", u, rec.Code, rec.Body)
		}
	}
	for u, code := range map[string]int{"/api/artists/x/similar": 404, "/api/artists/down/similar": 502, "/api/pictures/7": 404} {
		if rec := do(t, h, "GET", u, nil, nil); rec.Code != code {
			t.Errorf("%s: %d, want %d", u, rec.Code, code)
		}
	}
}

// The headers go out before the data: a player waiting for an answer gets
// one while the swarm is still bringing the piece.
func TestTrackHeadersBeforeData(t *testing.T) {
	fb := newFake()
	fb.wait = make(chan struct{})
	srv := httptest.NewServer(New(Config{}, fb))
	defer srv.Close()
	defer close(fb.wait)
	type head struct {
		StatusCode    int
		ContentLength int64
	}
	got := make(chan head, 1)
	go func() {
		req, _ := http.NewRequestWithContext(t.Context(), "GET", srv.URL+"/t/aa/0", nil)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			got <- head{resp.StatusCode, resp.ContentLength}
			resp.Body.Close()
		}
	}()
	select {
	case resp := <-got:
		if resp.StatusCode != 200 || resp.ContentLength != 10 {
			t.Errorf("headers: %d, length %d", resp.StatusCode, resp.ContentLength)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no headers while the data is not there")
	}
}

// The about page's files as they are; one not there is empty.
func TestAbout(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "CHANGELOG.md"), []byte("# Changes"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := New(Config{Docs: map[string]string{
		"changelog":  filepath.Join(dir, "CHANGELOG.md"),
		"quickstart": filepath.Join(dir, "QUICKSTART.md"),
	}}, newFake())
	if rec := do(t, h, "GET", "/api/about/changelog", nil, nil); rec.Code != 200 || rec.Body.String() != "# Changes" {
		t.Errorf("changelog: %d %q", rec.Code, rec.Body)
	}
	if rec := do(t, h, "GET", "/api/about/quickstart", nil, nil); rec.Code != 200 || rec.Body.Len() != 0 {
		t.Errorf("no quickstart: %d %q", rec.Code, rec.Body)
	}
	if rec := do(t, h, "GET", "/api/about/secrets", nil, nil); rec.Code != 404 {
		t.Errorf("unknown: %d", rec.Code)
	}
}

// The brief list has no tracks; a poll that has the answer already gets 304.
func TestReleasesBrief(t *testing.T) {
	h := New(Config{}, newFake())
	rec := do(t, h, "GET", "/api/releases?brief=1", nil, nil)
	var got struct {
		Releases []struct {
			InfoHash string         `json:"infohash"`
			Tracks   []domain.Track `json:"tracks"`
		} `json:"releases"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s %v", rec.Code, rec.Body.String(), err)
	}
	if len(got.Releases) != 2 || len(got.Releases[0].Tracks) != 0 {
		t.Errorf("brief: %+v", got)
	}
	tag := rec.Header().Get("ETag")
	if tag == "" || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("headers: %v", rec.Header())
	}
	if again := do(t, h, "GET", "/api/releases?brief=1", nil, map[string]string{"If-None-Match": tag}); again.Code != 304 || again.Body.Len() != 0 {
		t.Errorf("same answer again: %d %q", again.Code, again.Body.String())
	}
	if other := do(t, h, "GET", "/api/releases", nil, map[string]string{"If-None-Match": tag}); other.Code != 200 || !strings.Contains(other.Body.String(), "First Song") {
		t.Errorf("the full list: %d", other.Code)
	}
}

func TestDebugPages(t *testing.T) {
	h := New(Config{}, newFake())
	for _, u := range []string{"/downloads", "/debug/pprof/", "/debug/pprof/heap?debug=1"} {
		if rec := do(t, h, "GET", u, nil, nil); rec.Code != 200 {
			t.Errorf("%s: %d", u, rec.Code)
		}
	}
}

func TestSupportReportAndNetworkQR(t *testing.T) {
	var got supportreport.Request
	h := New(Config{
		NetworkURLs: []string{"http://192.0.2.10:8080/"},
		CreateReport: func(_ context.Context, req supportreport.Request) (supportreport.Result, error) {
			got = req
			return supportreport.Result{Path: `C:\reports\support.zip`}, nil
		},
	}, newFake())
	rec := do(t, h, "POST", "/api/support-report",
		strings.NewReader(`{"kind":"Пожелание","text":"add a thing","include_metadata":true,"include_log":true}`),
		map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusCreated || got.Kind != "Пожелание" || !got.IncludeMetadata || !got.IncludeLog || !strings.Contains(rec.Body.String(), "support.zip") {
		t.Fatalf("report: %d %s, request %+v", rec.Code, rec.Body.String(), got)
	}
	qr := do(t, h, "GET", "/api/network/qr/0", nil, nil)
	if qr.Code != http.StatusOK || qr.Header().Get("Content-Type") != "image/png" || !bytes.HasPrefix(qr.Body.Bytes(), []byte("\x89PNG")) {
		t.Fatalf("qr: %d %s, %x", qr.Code, qr.Header().Get("Content-Type"), qr.Body.Bytes()[:min(8, qr.Body.Len())])
	}
	if missing := do(t, h, "GET", "/api/network/qr/1", nil, nil); missing.Code != http.StatusNotFound {
		t.Fatalf("missing QR: %d", missing.Code)
	}
	if bad := do(t, h, "POST", "/api/support-report", strings.NewReader(`{"kind":"Другое","text":"x"}`), map[string]string{"Content-Type": "application/json"}); bad.Code != http.StatusBadRequest {
		t.Fatalf("bad kind: %d %s", bad.Code, bad.Body.String())
	}
	if cross := do(t, h, "POST", "/api/support-report", strings.NewReader(`{"kind":"Ошибка","text":"x"}`),
		map[string]string{"Content-Type": "application/json", "Origin": "https://example.invalid"}); cross.Code != http.StatusForbidden {
		t.Fatalf("cross-origin report: %d %s", cross.Code, cross.Body.String())
	}
}

// remote is a request from another device of the network, a phone.
func remote(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, nil)
	req.RemoteAddr = "192.0.2.77:50000"
	req.Host = "192.0.2.10:8080"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// A page open on a phone hands playlists to the phone's own player: the
// player of the computer the program runs on is not started from there.
func TestPlayerFromAnotherDevice(t *testing.T) {
	fp := &fakePlayer{Kind: "aimp"}
	h := New(Config{Player: fp, PlaylistDir: t.TempDir(), LocalURL: "http://127.0.0.1:8080"}, newFake())
	if rec := do(t, h, "GET", "/api/client", nil, nil); !strings.Contains(rec.Body.String(), `"local":true`) {
		t.Errorf("this computer: %s", rec.Body)
	}
	if rec := remote(t, h, "GET", "/api/client"); !strings.Contains(rec.Body.String(), `"local":false`) {
		t.Errorf("a phone: %s", rec.Body)
	}
	if rec := remote(t, h, "POST", "/api/player?release=aa"); rec.Code != http.StatusForbidden || len(fp.opened) != 0 {
		t.Errorf("a phone started the player: %d, %v", rec.Code, fp.opened)
	}
	// The release's playlist from a track on, with the phone's address of
	// the computer in its links.
	rec := remote(t, h, "GET", "/p/r/aa.m3u?file=0")
	if rec.Code != 200 || strings.Count(rec.Body.String(), "#EXTINF") != 1 || !strings.Contains(rec.Body.String(), "http://192.0.2.10:8080/t/aa/0/") {
		t.Errorf("playlist from a track: %d\n%s", rec.Code, rec.Body)
	}
	if rec := remote(t, h, "GET", "/p/r/aa.m3u?file=9"); rec.Code != 404 {
		t.Errorf("no such track: %d", rec.Code)
	}
}
