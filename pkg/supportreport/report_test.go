package supportreport

import (
	"archive/zip"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCreateSelectedFiles(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "tas.log")
	if err := os.WriteFile(logPath, []byte("an error\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != publicIPEndpoint {
			t.Fatalf("external IP URL = %s", r.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader("203.0.113.7\n"))}, nil
	})}
	result, err := Create(context.Background(), Options{
		OutputDir: dir,
		LogPath:   logPath,
		DiskPath:  dir,
		Version:   "test",
		Client:    client,
		Now:       func() time.Time { return time.Date(2026, 12, 5, 12, 34, 56, 0, time.UTC) },
	}, Request{Kind: "Ошибка", Text: "does not play", IncludeMetadata: true, IncludeLog: true})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(result.Path) != "support_report_20261205_123456.zip" {
		t.Fatalf("path = %s", result.Path)
	}
	zr, err := zip.OpenReader(result.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	files := map[string]string{}
	for _, f := range zr.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		r.Close()
		files[f.Name] = string(b)
	}
	if len(files) != 3 || !strings.Contains(files["request.json"], "does not play") || files["tas.log"] != "an error\n" {
		t.Fatalf("archive files = %#v", files)
	}
	if !strings.Contains(files["metadata.json"], `"external_ip": "203.0.113.7"`) || !strings.Contains(files["metadata.json"], `"app_version": "test"`) {
		t.Fatalf("metadata = %s", files["metadata.json"])
	}
}

func TestCreateMetadataWithoutSelection(t *testing.T) {
	dir := t.TempDir()
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, context.Canceled
	})}
	result, err := Create(context.Background(), Options{OutputDir: dir, Client: client}, Request{Kind: "Запрос", Text: "question"})
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(result.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	if len(zr.File) != 2 || zr.File[0].Name != "request.json" || zr.File[1].Name != "metadata.json" {
		t.Fatalf("files = %+v", zr.File)
	}
}

func TestCreateRejectsEmptyText(t *testing.T) {
	if _, err := Create(context.Background(), Options{OutputDir: t.TempDir()}, Request{Kind: "Ошибка"}); err == nil {
		t.Fatal("empty text accepted")
	}
}
