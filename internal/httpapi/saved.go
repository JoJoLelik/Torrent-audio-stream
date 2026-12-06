package httpapi

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/meta"
)

// Saved songs over the network: a saved playlist as M3U with links, and the
// files of the saved folder, so that a phone plays what was saved even
// after its release has left the cache.
func (a *API) routeSaved(mux *http.ServeMux) {
	mux.HandleFunc("GET /p/s/{name}", a.savedPlaylist)
	mux.HandleFunc("GET /s/{path...}", a.savedFile)
}

// savedPlaylist is a saved playlist, its saved songs only, as M3U.
func (a *API) savedPlaylist(w http.ResponseWriter, r *http.Request) {
	p, ok := a.b.(Playlists)
	if !ok || a.cfg.SavedDir == "" {
		http.NotFound(w, r)
		return
	}
	file := r.PathValue("name")
	name, ok := strings.CutSuffix(file, ".m3u8")
	if !ok {
		name, ok = strings.CutSuffix(file, ".m3u")
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	for _, pl := range p.Playlists() {
		if pl.Name != name {
			continue
		}
		writePlaylist(w, file, savedM3U(file, baseURL(r), pl.Tracks))
		return
	}
	http.NotFound(w, r)
}

// savedM3U lists the songs of a playlist that are saved, by their links.
// The UI hands out .m3u, with a BOM, for the reasons in writeM3U.
func savedM3U(name, base string, tracks []domain.SavedTrack) string {
	var sb strings.Builder
	if strings.HasSuffix(name, ".m3u") {
		sb.WriteString("\uFEFF")
	}
	sb.WriteString("#EXTM3U\n")
	for _, t := range tracks {
		if t.State != domain.TrackSaved || t.Path == "" {
			continue
		}
		title := t.Title
		if t.Artist != "" {
			title = t.Artist + " - " + t.Title
		}
		title = strings.NewReplacer("\n", " ", "\r", " ").Replace(title)
		fmt.Fprintf(&sb, "#EXTINF:-1,%s\n%s\n", title, SavedURL(base, t.Path))
	}
	return sb.String()
}

// SavedURL is the link to a saved file by its path in the saved folder.
func SavedURL(base, rel string) string {
	parts := strings.Split(rel, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return base + "/s/" + strings.Join(parts, "/")
}

// savedFile serves a file of the saved folder with ranges. The folder is
// opened as a root: no path, "..", or link on disk leads out of it.
func (a *API) savedFile(w http.ResponseWriter, r *http.Request) {
	if a.cfg.SavedDir == "" {
		http.NotFound(w, r)
		return
	}
	root, err := os.OpenRoot(a.cfg.SavedDir)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	rel := r.PathValue("path")
	f, err := root.Open(rel)
	if err != nil { // missing, or out of the folder
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		http.NotFound(w, r)
		return
	}
	if m := meta.MIME(rel); m != "" {
		w.Header().Set("Content-Type", m)
	}
	http.ServeContent(w, r, st.Name(), st.ModTime(), f)
}
