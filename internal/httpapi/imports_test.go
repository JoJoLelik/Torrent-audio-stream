package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/playlistimport"
)

// fakeImporter is a backend that imports: it remembers what was asked.
type fakeImporter struct {
	*fakeBackend
	jobs []playlistimport.Job
}

func (f *fakeImporter) Import(name string, tracks []playlistimport.Track) (playlistimport.Job, error) {
	if name == "" {
		return playlistimport.Job{}, domain.ErrBadName
	}
	j := playlistimport.Job{ID: "1", Playlist: name, Total: len(tracks), State: playlistimport.JobRunning, Missing: []playlistimport.Missing{}}
	f.jobs = append(f.jobs, j)
	return j, nil
}

func (f *fakeImporter) Imports() []playlistimport.Job { return f.jobs }

func (f *fakeImporter) RetryImport(id string, song int) (playlistimport.Job, error) {
	if id != "1" || len(f.jobs) == 0 || song > 0 {
		return playlistimport.Job{}, domain.ErrNotFound
	}
	f.jobs[0].State = playlistimport.JobWaiting
	return f.jobs[0], nil
}

func (f *fakeImporter) ReplaceTrack(list, id string, keep bool, to string) (playlistimport.Job, error) {
	if id == "" {
		return playlistimport.Job{}, domain.ErrNotFound
	}
	j := playlistimport.Job{ID: "2", Playlist: list, Replace: id, Keep: keep, Total: 1, State: playlistimport.JobWaiting, Missing: []playlistimport.Missing{}}
	f.jobs = append(f.jobs, j)
	return j, nil
}

func (f *fakeImporter) CancelImport(id string) error {
	if id != "1" || len(f.jobs) == 0 {
		return domain.ErrNotFound
	}
	f.jobs = nil
	return nil
}

type fakeLinks struct{}

func (fakeLinks) Fetch(ctx context.Context, url string) ([]playlistimport.List, error) {
	if !strings.HasPrefix(url, "https://lists.example/") {
		return nil, playlistimport.ErrBadLink
	}
	return []playlistimport.List{{Name: "Road", Kind: playlistimport.KindPlaylist, Tracks: []playlistimport.Track{{Artist: "Iron Lantern", Title: "Salt and Ash"}}}}, nil
}

type listsResp struct {
	Lists []playlistimport.List `json:"lists"`
}

func TestImportAPI(t *testing.T) {
	b := &fakeImporter{fakeBackend: newFake()}
	h := New(Config{Links: fakeLinks{}}, b)

	// A file as the body.
	rec := do(t, h, "POST", "/api/import/parse?name=songs.txt", strings.NewReader("Iron Lantern - Salt and Ash\nGrey Harbor - Rain\n"), nil)
	var lists listsResp
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &lists) != nil || len(lists.Lists) != 1 || len(lists.Lists[0].Tracks) != 2 || lists.Lists[0].Name != "songs" {
		t.Fatalf("parse body: %d %s", rec.Code, rec.Body)
	}
	// A file as a form.
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	fw, _ := mw.CreateFormFile("file", "C:\\Users\\x\\Playlist1.json")
	if _, err := fw.Write([]byte(`{"playlists": [{"name": "Road", "items": [{"track": {"trackName": "Rain", "artistName": "Grey Harbor", "albumName": "Tides"}}]}]}`)); err != nil {
		t.Fatal(err)
	}
	mw.Close()
	rec = do(t, h, "POST", "/api/import/parse", &form, map[string]string{"Content-Type": mw.FormDataContentType()})
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &lists) != nil || len(lists.Lists) != 1 || lists.Lists[0].Name != "Road" {
		t.Fatalf("parse form: %d %s", rec.Code, rec.Body)
	}
	if rec = do(t, h, "POST", "/api/import/parse?name=x.bin", bytes.NewReader([]byte{0, 1, 2}), nil); rec.Code != 400 {
		t.Errorf("binary: %d %s", rec.Code, rec.Body)
	}

	// A link.
	rec = do(t, h, "POST", "/api/import/link", strings.NewReader(`{"url": "https://lists.example/road"}`), nil)
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &lists) != nil || len(lists.Lists) != 1 || lists.Lists[0].Tracks[0].Title != "Salt and Ash" {
		t.Fatalf("link: %d %s", rec.Code, rec.Body)
	}
	if rec = do(t, h, "POST", "/api/import/link", strings.NewReader(`{"url": "https://example.com/"}`), nil); rec.Code != 400 {
		t.Errorf("bad link: %d %s", rec.Code, rec.Body)
	}
	if rec = do(t, New(Config{}, b), "POST", "/api/import/link", strings.NewReader(`{"url": "https://lists.example/road"}`), nil); rec.Code != 501 {
		t.Errorf("no links: %d %s", rec.Code, rec.Body)
	}

	// The import itself.
	rec = do(t, h, "POST", "/api/import", strings.NewReader(`{"name": "Road", "tracks": [{"artist": "Iron Lantern", "title": "Salt and Ash"}]}`), nil)
	var job playlistimport.Job
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &job) != nil || job.ID != "1" || job.Total != 1 {
		t.Fatalf("import: %d %s", rec.Code, rec.Body)
	}
	if rec = do(t, h, "POST", "/api/import", strings.NewReader(`{"name": "", "tracks": []}`), nil); rec.Code != 400 {
		t.Errorf("bad name: %d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, "GET", "/api/import", nil, nil)
	var jobs struct {
		Jobs []playlistimport.Job `json:"jobs"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &jobs) != nil || len(jobs.Jobs) != 1 || jobs.Jobs[0].Playlist != "Road" {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec = do(t, h, "POST", "/api/import/1/retry?song=0", nil, nil); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"waiting"`) {
		t.Errorf("retry: %d %s", rec.Code, rec.Body)
	}
	for url, code := range map[string]int{"/api/import/1/retry?song=1": 404, "/api/import/1/retry?song=x": 400, "/api/import/2/retry": 404} {
		if rec = do(t, h, "POST", url, nil, nil); rec.Code != code {
			t.Errorf("%s: %d %s, want %d", url, rec.Code, rec.Body, code)
		}
	}
	if rec = do(t, h, "DELETE", "/api/import/1", nil, nil); rec.Code != 204 {
		t.Errorf("cancel: %d %s", rec.Code, rec.Body)
	}
	if rec = do(t, h, "DELETE", "/api/import/1", nil, nil); rec.Code != 404 {
		t.Errorf("cancel again: %d %s", rec.Code, rec.Body)
	}

	// A backend without imports.
	if rec = do(t, New(Config{}, newFake()), "GET", "/api/import", nil, nil); rec.Code != 404 {
		t.Errorf("no importer: %d %s", rec.Code, rec.Body)
	}
}
