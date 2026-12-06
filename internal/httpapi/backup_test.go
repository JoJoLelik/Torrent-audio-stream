package httpapi

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"torrent-audio-stream/internal/backup"
)

// dirBackup backs up and stages into a directory of the test's.
type dirBackup struct{ dir string }

func (b dirBackup) Name() string { return "tas-backup-test.zip" }
func (b dirBackup) Write(w io.Writer) error {
	return backup.Write(w, b.dir, "0.0.0", time.Now())
}
func (b dirBackup) Stage(data []byte) (backup.Manifest, error) { return backup.Stage(data, b.dir) }

func TestBackup(t *testing.T) {
	if rec := do(t, New(Config{}, newFake()), "GET", "/api/backup", nil, nil); rec.Code != 404 {
		t.Errorf("no backup: %d", rec.Code)
	}
	h := New(Config{Backup: dirBackup{t.TempDir()}}, newFake())
	rec := do(t, h, "GET", "/api/backup", nil, nil)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/zip" ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), `filename="tas-backup-test.zip"`) {
		t.Fatalf("download: %d %v", rec.Code, rec.Header())
	}
	zip := rec.Body.Bytes()
	rec = do(t, h, "POST", "/api/backup", bytes.NewReader(zip), map[string]string{"Content-Type": "application/zip"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"version":"0.0.0"`) {
		t.Errorf("upload: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "POST", "/api/backup", strings.NewReader("not a zip"), nil); rec.Code != 400 {
		t.Errorf("not a backup: %d %s", rec.Code, rec.Body)
	}
}
