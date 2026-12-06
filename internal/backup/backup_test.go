package backup

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const hash = "0123456789abcdef0123456789abcdef01234567"

func write(t *testing.T, dir, name, data string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A backup holds the data of the user's and nothing else; put back on
// another data directory at its next start, it replaces that one's, which
// goes aside.
func TestRoundTrip(t *testing.T) {
	from := t.TempDir()
	write(t, from, "state.json", "state A")
	write(t, from, "saved.json", "saved A")
	write(t, from, "imports.json", "imports A")
	write(t, from, "torrents/"+hash+".torrent", "torrent A")
	write(t, from, "releases/07.jsonl", "releases A")
	write(t, from, "settings.json", "not ours")
	write(t, from, "library/x.json", "a cache")
	write(t, from, hash+"/01 - Song.flac", "music")
	now := time.Date(2026, 11, 12, 20, 0, 0, 0, time.UTC)
	var buf bytes.Buffer
	if err := Write(&buf, from, "0.44.0", now); err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range z.File {
		got = append(got, f.Name)
	}
	want := []string{"manifest.json", "state.json", "saved.json", "imports.json", "torrents/" + hash + ".torrent", "releases/07.jsonl"}
	if len(got) != len(want) {
		t.Fatalf("files: %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("files: %q, want %q", got, want)
		}
	}

	to := t.TempDir()
	write(t, to, "state.json", "state B")
	write(t, to, "torrents/"+hash+".torrent", "torrent B")
	write(t, to, "releases/01.jsonl", "releases B")
	m, err := Stage(buf.Bytes(), to)
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != "0.44.0" || m.Files != 5 || !m.Created.Equal(now) {
		t.Errorf("manifest: %+v", m)
	}
	// Staged, nothing changes until the next start.
	if read(t, to, "state.json") != "state B" {
		t.Error("the state changed before the start")
	}
	applied, err := Apply(to, now)
	if err != nil || !applied {
		t.Fatalf("apply: %v, %v", applied, err)
	}
	for name, data := range map[string]string{"state.json": "state A", "saved.json": "saved A", "imports.json": "imports A",
		"torrents/" + hash + ".torrent": "torrent A", "releases/07.jsonl": "releases A"} {
		if got := read(t, to, name); got != data {
			t.Errorf("%s: %q, want %q", name, got, data)
		}
	}
	if _, err := os.Stat(filepath.Join(to, "releases", "01.jsonl")); err == nil {
		t.Error("a file of the catalog replaced stayed")
	}
	aside := filepath.Join(to, "replaced-20261112-200000")
	if read(t, aside, "state.json") != "state B" || read(t, aside, "releases/01.jsonl") != "releases B" {
		t.Error("the files replaced are not aside")
	}
	if _, err := os.Stat(filepath.Join(to, stageDir)); err == nil {
		t.Error("the staged backup stayed")
	}
	if applied, err := Apply(to, now); err != nil || applied {
		t.Errorf("a second start: %v, %v", applied, err)
	}
}

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, data := range files {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// What is no backup of this format, or holds a file it may not, is not
// staged.
func TestStageRefuses(t *testing.T) {
	good := `{"app":"tas","format":1}`
	for name, data := range map[string][]byte{
		"not a zip":     []byte("hello"),
		"no manifest":   zipOf(t, map[string]string{"state.json": "{}"}),
		"other app":     zipOf(t, map[string]string{"manifest.json": `{"app":"x","format":1}`}),
		"newer format":  zipOf(t, map[string]string{"manifest.json": `{"app":"tas","format":2}`}),
		"out of dir":    zipOf(t, map[string]string{"manifest.json": good, "../state.json": "{}"}),
		"settings":      zipOf(t, map[string]string{"manifest.json": good, "settings.json": "{}"}),
		"torrent named": zipOf(t, map[string]string{"manifest.json": good, "torrents/x.torrent": "{}"}),
	} {
		dir := t.TempDir()
		if _, err := Stage(data, dir); !errors.Is(err, ErrBad) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(dir, stageDir)); err == nil {
			t.Errorf("%s: staged", name)
		}
	}
}

// lying is a backup whose state.json says it unpacks to size bytes and
// holds n zero bytes.
func lying(t *testing.T, size uint64, n int) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, _ := z.Create(manifestName)
	if _, err := w.Write([]byte(`{"app":"tas","format":1}`)); err != nil {
		t.Fatal(err)
	}
	var packed bytes.Buffer
	fw, _ := flate.NewWriter(&packed, flate.BestCompression)
	if _, err := fw.Write(make([]byte, n)); err != nil {
		t.Fatal(err)
	}
	fw.Close()
	data := make([]byte, n)
	raw, err := z.CreateRaw(&zip.FileHeader{Name: "state.json", Method: zip.Deflate,
		CRC32: crc32.ChecksumIEEE(data), CompressedSize64: uint64(packed.Len()), UncompressedSize64: size})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Write(packed.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// A backup that unpacks to more than a real one could is not staged,
// whether it says so or lies about the sizes.
func TestStageRefusesBombs(t *testing.T) {
	old := maxUnpacked
	maxUnpacked = 1 << 20
	t.Cleanup(func() { maxUnpacked = old })
	for name, data := range map[string][]byte{
		"says so":   lying(t, 2<<20, 2<<20),
		"lies":      lying(t, 1000, 2<<20),
		"just fits": lying(t, 1<<19, 1<<19),
	} {
		dir := t.TempDir()
		_, err := Stage(data, dir)
		if name == "just fits" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if !errors.Is(err, ErrBad) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(dir, stageDir)); err == nil {
			t.Errorf("%s: staged", name)
		}
	}
}
