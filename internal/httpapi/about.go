package httpapi

import (
	"io"
	"net/http"
	"os"
)

// logTail is how much of the end of the log the about page shows.
const logTail = 512 << 10

// about serves the files of the about page as text: the quick start and
// the changelog beside the program, the log of this run. A file that is not
// there is empty.
func (a *API) about(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	p, ok := a.cfg.Docs[name]
	if !ok {
		writeJSON(w, http.StatusNotFound, errBody("no such page"))
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	f, err := os.Open(p)
	if err != nil {
		return
	}
	defer f.Close()
	if name == "log" {
		if st, err := f.Stat(); err == nil && st.Size() > logTail {
			if _, err := f.Seek(st.Size()-logTail, io.SeekStart); err != nil {
				return
			}
		}
	}
	_, _ = io.Copy(w, f) // the reader may be gone; nothing to tell it
}
