package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"torrent-audio-stream/internal/domain"
)

// Playlists is what the API needs for saved tracks and playlists.
type Playlists interface {
	Playlists() []domain.Playlist
	PlaylistFile(name string) (string, error)
	CreatePlaylist(name string) error
	RenamePlaylist(old, name string) error
	DeletePlaylist(name string) error
	OrderPlaylist(name string, ids []string) error
	PlaylistPlayed(name string)
	AddTrack(list, hash string, file, number int) (domain.SavedTrack, error)
	RemoveTrack(list, id string) error
	MoveTrack(from, id, to string) error
	FixPlaylist(name string) error
}

func (a *API) routePlaylists(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/playlists", a.listPlaylists)
	mux.HandleFunc("POST /api/playlists", a.createPlaylist)
	mux.HandleFunc("PATCH /api/playlists/{name}", a.renamePlaylist)
	mux.HandleFunc("DELETE /api/playlists/{name}", a.deletePlaylist)
	mux.HandleFunc("PUT /api/playlists/{name}/order", a.orderPlaylist)
	mux.HandleFunc("POST /api/playlists/{name}/tracks", a.addTrack)
	mux.HandleFunc("DELETE /api/playlists/{name}/tracks/{id...}", a.removeTrack)
	mux.HandleFunc("POST /api/playlists/{name}/move", a.moveTrack)
	mux.HandleFunc("POST /api/playlists/{name}/replace", a.replaceTrack)
	mux.HandleFunc("POST /api/playlists/{name}/play", a.playPlaylist)
	mux.HandleFunc("POST /api/playlists/{name}/fix", a.fixPlaylist)
}

func (a *API) playlists(w http.ResponseWriter) (Playlists, bool) {
	p, ok := a.b.(Playlists)
	if !ok {
		writeJSON(w, http.StatusNotFound, errBody("no playlists here"))
	}
	return p, ok
}

func (a *API) listPlaylists(w http.ResponseWriter, r *http.Request) {
	if p, ok := a.playlists(w); ok {
		writeTagged(w, r, map[string][]domain.Playlist{"playlists": p.Playlists()})
	}
}

// readJSON decodes a request body; false after answering 400.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, errBody("bad JSON: "+err.Error()))
		return false
	}
	return true
}

func (a *API) createPlaylist(w http.ResponseWriter, r *http.Request) {
	p, ok := a.playlists(w)
	var body struct {
		Name string `json:"name"`
	}
	if !ok || !readJSON(w, r, &body) {
		return
	}
	if err := p.CreatePlaylist(body.Name); err != nil {
		a.httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func (a *API) renamePlaylist(w http.ResponseWriter, r *http.Request) {
	p, ok := a.playlists(w)
	var body struct {
		Name string `json:"name"`
	}
	if !ok || !readJSON(w, r, &body) {
		return
	}
	if err := p.RenamePlaylist(r.PathValue("name"), body.Name); err != nil {
		a.httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) deletePlaylist(w http.ResponseWriter, r *http.Request) {
	p, ok := a.playlists(w)
	if !ok {
		return
	}
	if err := p.DeletePlaylist(r.PathValue("name")); err != nil {
		a.httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// fixPlaylist starts fixing the playlist's saved songs; the playlist's
// "fix" tells how it goes.
func (a *API) fixPlaylist(w http.ResponseWriter, r *http.Request) {
	p, ok := a.playlists(w)
	if !ok {
		return
	}
	if err := p.FixPlaylist(r.PathValue("name")); err != nil {
		a.httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (a *API) orderPlaylist(w http.ResponseWriter, r *http.Request) {
	p, ok := a.playlists(w)
	var body struct {
		Tracks []string `json:"tracks"`
	}
	if !ok || !readJSON(w, r, &body) {
		return
	}
	if err := p.OrderPlaylist(r.PathValue("name"), body.Tracks); err != nil {
		a.httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) addTrack(w http.ResponseWriter, r *http.Request) {
	p, ok := a.playlists(w)
	var body struct {
		InfoHash string `json:"infohash"`
		File     int    `json:"file"`
		N        int    `json:"n"`
	}
	if !ok || !readJSON(w, r, &body) {
		return
	}
	t, err := p.AddTrack(r.PathValue("name"), body.InfoHash, body.File, body.N)
	if err != nil {
		a.httpError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (a *API) removeTrack(w http.ResponseWriter, r *http.Request) {
	p, ok := a.playlists(w)
	if !ok {
		return
	}
	if err := p.RemoveTrack(r.PathValue("name"), r.PathValue("id")); err != nil {
		a.httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) moveTrack(w http.ResponseWriter, r *http.Request) {
	p, ok := a.playlists(w)
	var body struct {
		ID string `json:"id"`
		To string `json:"to"`
	}
	if !ok || !readJSON(w, r, &body) {
		return
	}
	if err := p.MoveTrack(r.PathValue("name"), body.ID, body.To); err != nil {
		a.httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// replaceTrack starts looking for another release of a track's song, the
// song as released; the job is among GET /api/import, its "replace" the
// track's ID. keep keeps the track in the playlist; to puts it in another.
func (a *API) replaceTrack(w http.ResponseWriter, r *http.Request) {
	imp, ok := a.importer(w)
	var body struct {
		ID   string `json:"id"`
		Keep bool   `json:"keep"`
		To   string `json:"to"`
	}
	if !ok || !readJSON(w, r, &body) {
		return
	}
	job, err := imp.ReplaceTrack(r.PathValue("name"), body.ID, body.Keep, body.To)
	if err != nil {
		a.httpError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

// playPlaylist opens a playlist's .m3u8 in the player: the saved files, not
// the daemon's URLs, so it plays without the daemon too.
func (a *API) playPlaylist(w http.ResponseWriter, r *http.Request) {
	p, ok := a.playlists(w)
	if !ok {
		return
	}
	if a.cfg.Player == nil {
		writeJSON(w, http.StatusNotFound, errBody("no player: set -player"))
		return
	}
	f, err := p.PlaylistFile(r.PathValue("name"))
	if err != nil {
		a.httpError(w, err)
		return
	}
	if err := a.cfg.Player.Open(f); err != nil {
		a.httpError(w, err)
		return
	}
	p.PlaylistPlayed(r.PathValue("name"))
	slog.Info("opened in player", "playlist", f)
	writeJSON(w, http.StatusOK, map[string]string{"playlist": f})
}
