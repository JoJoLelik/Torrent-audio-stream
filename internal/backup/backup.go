// Package backup writes what the daemon keeps of the user's into one zip
// file, and puts such a file back: the queue of releases and their
// .torrent files, the saved songs and the playlists, the imports, the
// catalog of releases. The files of the releases and the songs themselves
// are not in it: they are fetched again by what is.
//
// A backup is put back in two steps. Stage checks it and unpacks it next
// to the data, while the daemon runs; Apply, at the next start before
// anything reads the data, moves the files it replaces aside, into a
// folder of their own, and the unpacked ones into their place.
package backup

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// Format is the version of the layout of a backup; one of another is not
// put back.
const Format = 1

// manifestName is the file of a backup that says what it is.
const manifestName = "manifest.json"

// stageDir is where a backup is unpacked in the data directory until the
// next start.
const stageDir = "restore"

// replacedPrefix starts the name of the folder the files a backup
// replaced go to.
const replacedPrefix = "replaced-"

// items are the files and folders of the data directory a backup holds.
var items = []string{"state.json", "saved.json", "imports.json", "torrents", "releases"}

// names are the names a file of a backup may have.
var names = regexp.MustCompile(`^(state\.json|saved\.json|imports\.json|torrents/[0-9a-f]{40}\.torrent|releases/[0-9a-z_-]{1,32}\.jsonl)$`)

// maxUnpacked is the most a backup may unpack to: a real one is the
// .torrent files, tens of megabytes, and the state, a fraction of it.
var maxUnpacked uint64 = 2 << 30

// ErrBad is a file that is no backup of this program, or one of another
// format.
var ErrBad = errors.New("not a backup")

// Manifest says what a backup is.
type Manifest struct {
	App     string    `json:"app"`
	Format  int       `json:"format"`
	Version string    `json:"version"`
	Created time.Time `json:"created"`
	Files   int       `json:"files"`
}

// Write writes the backup of the data directory dir to w.
func Write(w io.Writer, dir, version string, now time.Time) error {
	var files []string
	for _, it := range items {
		p := filepath.Join(dir, it)
		info, err := os.Stat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return err
		case !info.IsDir():
			files = append(files, it)
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if name := it + "/" + e.Name(); !e.IsDir() && names.MatchString(name) {
				files = append(files, name)
			}
		}
	}
	z := zip.NewWriter(w)
	m := Manifest{App: "tas", Format: Format, Version: version, Created: now.UTC(), Files: len(files)}
	mb, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := add(z, manifestName, now, bytes.NewReader(mb)); err != nil {
		return err
	}
	for _, name := range files {
		f, err := os.Open(filepath.Join(dir, filepath.FromSlash(name)))
		if errors.Is(err, fs.ErrNotExist) {
			continue // gone since it was listed: a .torrent pruned
		}
		if err != nil {
			return err
		}
		err = add(z, name, now, f)
		f.Close()
		if err != nil {
			return err
		}
	}
	return z.Close()
}

func add(z *zip.Writer, name string, now time.Time, r io.Reader) error {
	w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: now})
	if err != nil {
		return err
	}
	_, err = io.Copy(w, r)
	return err
}

// Stage checks the backup in data and unpacks it into the data directory
// dir, to be put in place by Apply at the next start. One staged before
// and not applied yet gives way.
func Stage(data []byte, dir string) (Manifest, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: %w", ErrBad, err)
	}
	m, err := manifest(z)
	if err != nil {
		return Manifest{}, err
	}
	var total uint64
	for _, f := range z.File {
		if f.Name != manifestName && !names.MatchString(f.Name) {
			return Manifest{}, fmt.Errorf("%w: a file it may not hold: %q", ErrBad, f.Name)
		}
		total += f.UncompressedSize64
		if total > maxUnpacked {
			return Manifest{}, fmt.Errorf("%w: unpacks to more than %d bytes", ErrBad, maxUnpacked)
		}
	}
	tmp := filepath.Join(dir, stageDir+".tmp")
	if err := os.RemoveAll(tmp); err != nil {
		return Manifest{}, err
	}
	for _, f := range z.File {
		if err := unpack(f, filepath.Join(tmp, filepath.FromSlash(f.Name))); err != nil {
			os.RemoveAll(tmp)
			return Manifest{}, err
		}
	}
	final := filepath.Join(dir, stageDir)
	if err := os.RemoveAll(final); err != nil {
		os.RemoveAll(tmp)
		return Manifest{}, err
	}
	if err := os.Rename(tmp, final); err != nil {
		os.RemoveAll(tmp)
		return Manifest{}, err
	}
	return m, nil
}

func manifest(z *zip.Reader) (Manifest, error) {
	i := slices.IndexFunc(z.File, func(f *zip.File) bool { return f.Name == manifestName })
	if i < 0 {
		return Manifest{}, fmt.Errorf("%w: no %s", ErrBad, manifestName)
	}
	rc, err := z.File[i].Open()
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: %w", ErrBad, err)
	}
	defer rc.Close()
	var m Manifest
	if err := json.NewDecoder(io.LimitReader(rc, 1<<16)).Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("%w: %s: %w", ErrBad, manifestName, err)
	}
	if m.App != "tas" {
		return Manifest{}, fmt.Errorf("%w: of another program", ErrBad)
	}
	if m.Format != Format {
		return Manifest{}, fmt.Errorf("%w: format %d, this version reads %d", ErrBad, m.Format, Format)
	}
	return m, nil
}

func unpack(f *zip.File, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrBad, f.Name, err)
	}
	defer rc.Close()
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	// No more than the size it gives: the sizes were checked against
	// maxUnpacked, and an archive may lie about them.
	size := int64(f.UncompressedSize64) //nolint:gosec // within maxUnpacked, checked in Stage
	n, err := io.Copy(out, io.LimitReader(rc, size+1))
	if err == nil && n > size {
		err = errors.New("more data than its size says")
	}
	if err != nil {
		out.Close()
		return fmt.Errorf("%w: %s: %w", ErrBad, f.Name, err)
	}
	return out.Close()
}

// Apply puts a backup Stage unpacked into the data directory dir in place:
// the files it replaces go to a folder replaced-<time> there. It tells
// whether there was one. A start without a staged backup is no change.
func Apply(dir string, now time.Time) (bool, error) {
	staged := filepath.Join(dir, stageDir)
	if _, err := os.Stat(filepath.Join(staged, manifestName)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	aside := filepath.Join(dir, replacedPrefix+now.Format("20060102-150405"))
	if err := os.MkdirAll(aside, 0o755); err != nil {
		return false, err
	}
	for _, it := range items {
		cur := filepath.Join(dir, it)
		if _, err := os.Stat(cur); err == nil {
			if err := os.Rename(cur, filepath.Join(aside, it)); err != nil {
				return false, fmt.Errorf("move %s aside: %w", it, err)
			}
		}
		next := filepath.Join(staged, it)
		if _, err := os.Stat(next); err == nil {
			if err := os.Rename(next, cur); err != nil {
				return false, fmt.Errorf("put %s in place: %w", it, err)
			}
		}
	}
	if err := os.Rename(filepath.Join(staged, manifestName), filepath.Join(aside, "restored-"+manifestName)); err != nil {
		return false, err
	}
	return true, os.RemoveAll(staged)
}

// Name is the name a backup made at now is offered under.
func Name(now time.Time) string {
	return "tas-backup-" + now.Format("2006-01-02") + ".zip"
}
