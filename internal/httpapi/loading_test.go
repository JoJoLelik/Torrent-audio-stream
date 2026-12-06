package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

func TestLoading(t *testing.T) {
	h := Loading("test")
	rec := do(t, h, "GET", "/api/health", nil, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"loading":true`) {
		t.Fatalf("health: %d %s", rec.Code, rec.Body)
	}
	for _, p := range []string{"/", "/settings", "/imports"} {
		rec := do(t, h, "GET", p, nil, nil)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "/api/health") {
			t.Errorf("%s: %d, not the loading page", p, rec.Code)
		}
	}
	for _, p := range []string{"/api/releases", "/t/abc/0", "/p/queue.m3u"} {
		rec := do(t, h, "GET", p, nil, nil)
		if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "<html") {
			t.Errorf("%s: %d, want a plain 503", p, rec.Code)
		}
	}
	if rec := do(t, h, "POST", "/api/releases", nil, nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("POST: %d", rec.Code)
	}
}
