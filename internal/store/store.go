// Package store keeps what has to survive a restart: the releases, their
// order and their lifetime seed counters in a JSON file, and each release's
// .torrent so that it comes back without asking the DHT for metadata.
//
// The state is small (a record per release), written whole and replaced
// atomically, so a crash leaves either the old file or the new one.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/playlistimport"
)

const (
	stateFile   = "state.json"
	torrentsDir = "torrents"
	version     = 1
)

// Record is one release as stored. Tracks are not stored: they are rebuilt
// from the torrent's file list, which is cheap and keeps the parser's fixes.
type Record struct {
	InfoHash string           `json:"infohash"`
	Name     string           `json:"name,omitempty"`
	Magnet   string           `json:"magnet,omitempty"` // for a release whose .torrent is not known yet
	Queued   bool             `json:"queued"`
	AddedAt  time.Time        `json:"added_at"`
	PlayedAt time.Time        `json:"played_at,omitzero"`
	Seed     domain.SeedStats `json:"seed"`
	Save     bool             `json:"save,omitempty"`
	SavedTo  string           `json:"saved_to,omitempty"`
}

type state struct {
	Version  int      `json:"version"`
	Releases []Record `json:"releases"` // queue order
}

type Store struct {
	dir string
}

// Open uses dir for the state file and the torrents directory, creating them
// as needed.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(dir, torrentsDir), 0o755); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

// Load returns the stored releases in queue order; none on first start.
func (s *Store) Load() ([]Record, error) {
	data, err := os.ReadFile(filepath.Join(s.dir, stateFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var st state
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("%s: %w", stateFile, err)
	}
	if st.Version != version {
		return nil, fmt.Errorf("%s: version %d, this build reads %d", stateFile, st.Version, version)
	}
	return st.Releases, nil
}

// Save replaces the stored releases.
func (s *Store) Save(recs []Record) error {
	data, err := json.MarshalIndent(state{Version: version, Releases: recs}, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.dir, stateFile), data)
}

func (s *Store) torrentPath(hash string) string {
	return filepath.Join(s.dir, torrentsDir, hash+".torrent")
}

// SaveTorrent stores a release's metainfo.
func (s *Store) SaveTorrent(hash string, data []byte) error {
	return writeAtomic(s.torrentPath(hash), data)
}

// Torrent returns a stored metainfo, or os.ErrNotExist.
func (s *Store) Torrent(hash string) ([]byte, error) {
	return os.ReadFile(s.torrentPath(hash))
}

// DeleteTorrent forgets a stored metainfo; a missing one is not an error.
func (s *Store) DeleteTorrent(hash string) error {
	err := os.Remove(s.torrentPath(hash))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// PruneTorrents deletes the stored metainfo files not kept, the oldest
// written first, until all of them take limit bytes at most; it returns
// how many it deleted.
func (s *Store) PruneTorrents(limit int64, keep func(hash string) bool) (int, error) {
	dir := filepath.Join(s.dir, torrentsDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	type file struct {
		hash string
		size int64
		at   time.Time
	}
	var total int64
	var spare []file
	for _, e := range entries {
		hash, ok := strings.CutSuffix(e.Name(), ".torrent")
		if !ok || e.IsDir() {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		total += fi.Size()
		if !keep(hash) {
			spare = append(spare, file{hash, fi.Size(), fi.ModTime()})
		}
	}
	slices.SortFunc(spare, func(a, b file) int { return a.at.Compare(b.at) })
	n := 0
	for _, f := range spare {
		if total <= limit {
			break
		}
		if err := os.Remove(s.torrentPath(f.hash)); err != nil {
			return n, err
		}
		total -= f.size
		n++
	}
	return n, nil
}

func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// savedFile keeps the saved tracks and the playlists.
const savedFile = "saved.json"

// Saved is what is kept of the saved tracks and the playlists, other than
// the copies themselves and the .m3u8 files made from it.
type Saved struct {
	Tracks    []domain.SavedTrack `json:"tracks"` // in the order added
	Playlists []SavedPlaylist     `json:"playlists"`
}

// SavedPlaylist is a playlist by the IDs of its tracks.
type SavedPlaylist struct {
	Name    string    `json:"name"`
	Tracks  []string  `json:"tracks"`
	Created time.Time `json:"created,omitzero"`
	Played  time.Time `json:"played,omitzero"` // last opened in the player
}

// LoadSaved returns the saved tracks and playlists; none on first start.
func (s *Store) LoadSaved() (Saved, error) {
	var v Saved
	data, err := os.ReadFile(filepath.Join(s.dir, savedFile))
	if errors.Is(err, os.ErrNotExist) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return v, fmt.Errorf("%s: %w", savedFile, err)
	}
	return v, nil
}

// SaveSaved replaces the saved tracks and playlists.
func (s *Store) SaveSaved(v Saved) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.dir, savedFile), data)
}

const importsFile = "imports.json"

// Import is an import of a playlist as stored: its progress and the songs
// it is to look up, so that one cut short by a restart goes on.
type Import struct {
	playlistimport.Job
	Tracks []playlistimport.Track `json:"tracks"`
}

// LoadImports returns the imports stored; none on first start.
func (s *Store) LoadImports() ([]Import, error) {
	var v []Import
	data, err := os.ReadFile(filepath.Join(s.dir, importsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", importsFile, err)
	}
	return v, nil
}

// SaveImports replaces the imports stored.
func (s *Store) SaveImports(v []Import) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.dir, importsFile), data)
}
