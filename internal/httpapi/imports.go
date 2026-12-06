package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/playlistimport"
)

// Importer imports lists of songs as playlists, in the background.
type Importer interface {
	Import(name string, tracks []playlistimport.Track) (playlistimport.Job, error)
	Imports() []playlistimport.Job
	CancelImport(id string) error
	RetryImport(id string, song int) (playlistimport.Job, error)
	ReplaceTrack(list, id string, keep bool, to string) (playlistimport.Job, error)
}

// Linker reads the songs of a public playlist by its URL.
type Linker interface {
	Fetch(ctx context.Context, url string) ([]playlistimport.List, error)
}

// maxImportFile bounds a file sent to be read: a zip of an export is a few
// megabytes, the history inside it tens.
const maxImportFile = 64 << 20

func (a *API) routeImports(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/import/parse", a.parseImport)
	mux.HandleFunc("POST /api/import/link", a.linkImport)
	mux.HandleFunc("POST /api/import", a.startImport)
	mux.HandleFunc("GET /api/import", a.listImports)
	mux.HandleFunc("DELETE /api/import/{id}", a.cancelImport)
	mux.HandleFunc("POST /api/import/{id}/retry", a.retryImport)
}

func (a *API) importer(w http.ResponseWriter) (Importer, bool) {
	p, ok := a.b.(Importer)
	if !ok {
		writeJSON(w, http.StatusNotFound, errBody("no import here"))
	}
	return p, ok
}

// parseImport reads a file and answers with the lists in it, to choose
// from. The file comes as the body, its name in ?name=, or as the "file"
// part of a multipart form.
func (a *API) parseImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxImportFile)
	name := r.URL.Query().Get("name")
	var data []byte
	var err error
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct == "multipart/form-data" {
		f, hdr, ferr := r.FormFile("file")
		if ferr != nil {
			err = ferr
		} else {
			defer f.Close()
			name = hdr.Filename
			data, err = io.ReadAll(f)
		}
	} else {
		data, err = io.ReadAll(r.Body)
	}
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		writeJSON(w, http.StatusRequestEntityTooLarge, errBody("the file is over 64 MB"))
		return
	case err != nil:
		writeJSON(w, http.StatusBadRequest, errBody("read the file: "+err.Error()))
		return
	}
	lists, err := playlistimport.Parse(path.Base(strings.ReplaceAll(name, "\\", "/")), data)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errBody(err.Error()))
		return
	}
	slog.Info("import file read", "name", name, "bytes", len(data), "lists", len(lists))
	writeJSON(w, http.StatusOK, map[string][]playlistimport.List{"lists": lists})
}

// linkImport reads a public playlist's page and answers with its songs.
func (a *API) linkImport(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Links == nil {
		writeJSON(w, http.StatusNotImplemented, errBody("no import by link in this build"))
		return
	}
	var body struct {
		URL string `json:"url"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	lists, err := a.cfg.Links.Fetch(r.Context(), strings.TrimSpace(body.URL))
	switch {
	case errors.Is(err, playlistimport.ErrBadLink):
		writeJSON(w, http.StatusBadRequest, errBody(err.Error()))
		return
	case err != nil:
		slog.Warn("import link", "url", body.URL, "err", err)
		writeJSON(w, http.StatusBadGateway, errBody(err.Error()))
		return
	}
	slog.Info("import link read", "url", body.URL, "lists", len(lists))
	writeJSON(w, http.StatusOK, map[string][]playlistimport.List{"lists": lists})
}

func (a *API) startImport(w http.ResponseWriter, r *http.Request) {
	p, ok := a.importer(w)
	var body struct {
		Name   string                 `json:"name"`
		Tracks []playlistimport.Track `json:"tracks"`
	}
	if !ok || !readJSON(w, r, &body) {
		return
	}
	job, err := p.Import(body.Name, body.Tracks)
	if err != nil {
		a.httpError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (a *API) listImports(w http.ResponseWriter, r *http.Request) {
	if p, ok := a.importer(w); ok {
		writeTagged(w, r, map[string][]playlistimport.Job{"jobs": p.Imports()})
	}
}

// retryImport looks up again the songs an import did not find, or with
// ?song=N the one at that place of its missing.
func (a *API) retryImport(w http.ResponseWriter, r *http.Request) {
	p, ok := a.importer(w)
	if !ok {
		return
	}
	song := -1
	if v := r.URL.Query().Get("song"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, errBody("song: a number from 0"))
			return
		}
		song = n
	}
	job, err := p.RetryImport(r.PathValue("id"), song)
	if err != nil {
		a.httpError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (a *API) cancelImport(w http.ResponseWriter, r *http.Request) {
	p, ok := a.importer(w)
	if !ok {
		return
	}
	if err := p.CancelImport(r.PathValue("id")); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, errBody("no such import"))
			return
		}
		a.httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
