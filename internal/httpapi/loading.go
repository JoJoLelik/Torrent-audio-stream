package httpapi

import (
	_ "embed"
	"net/http"
	"strings"
)

//go:embed loading.html
var loadingPage []byte

// Loading serves while the daemon starts, before the API is up: the
// loading page for a page, which reloads itself once the API answers, and
// 503 for anything else. /api/health answers 200 with "loading", so that a
// second start of the program finds this one and only opens the page.
func Loading(version string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		switch {
		case r.URL.Path == "/api/health":
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": version, "loading": true})
		case r.Method == http.MethodGet && !isAPI(r.URL.Path):
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write(loadingPage)
		default:
			w.Header().Set("Retry-After", "2")
			http.Error(w, "starting, try again in a moment", http.StatusServiceUnavailable)
		}
	})
}

// isAPI tells a path of data, not of a page: the API, tracks and playlists.
func isAPI(p string) bool {
	for _, pre := range []string{"/api/", "/t/", "/c/", "/p/", "/debug/"} {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}
