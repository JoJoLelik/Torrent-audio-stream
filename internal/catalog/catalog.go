// Package catalog keeps the releases the search found and the ones added
// by hand, so that a song is looked up among them before the indexes are
// asked again: what each was called, by which artist, how many seeders it
// had and, once its metadata came, which songs it holds.
//
// Nothing is held in memory. The records are lines of JSON in up to 256
// shard files, by a hash of the artist's key; a lookup reads the shards of
// its artists, a few kilobytes each. A change is a line appended; the last
// line of a release wins, and a shard with more stale lines than live ones
// is written anew. A release of several artists sits in the shard of each.
package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Record is one release as the catalog knows it.
type Record struct {
	InfoHash string   `json:"infohash"`
	Title    string   `json:"title,omitempty"`
	Sources  []string `json:"sources,omitempty"`
	// Artists are the keys of the artists it was found for or holds.
	Artists []string `json:"artists,omitempty"`
	// Album is the album it was found for, "" for the artist's.
	Album   string    `json:"album,omitempty"`
	Seeders int       `json:"seeders,omitempty"`
	SeenAt  time.Time `json:"seen_at,omitzero"` // when an index last listed it
	// Songs are the keys of the titles of its tracks, once Known: its
	// metadata came. A key of a version other than the one released, a
	// live one, an acoustic one, starts with LiveMark.
	Songs   []string  `json:"songs,omitempty"`
	Known   bool      `json:"known,omitempty"`
	Misses  int       `json:"misses,omitempty"` // tries in a row its metadata did not come in time
	TriedAt time.Time `json:"tried_at,omitzero"`
	At      time.Time `json:"at"` // when the record was written: the newest of its shards wins
}

// LiveMark starts the key of a version other than the one released among
// Songs.
const LiveMark = "~"

// Catalog is the shard files in a directory.
type Catalog struct {
	dir string
	now func() time.Time
	mu  sync.Mutex
}

// Open uses dir, creating it as needed.
func Open(dir string) (*Catalog, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Catalog{dir: dir, now: time.Now}, nil
}

func shard(key string) string {
	h := fnv.New32a()
	h.Write([]byte(key))
	return fmt.Sprintf("%02x.jsonl", h.Sum32()&0xff)
}

// shards are the files of the keys, each once.
func shards(keys []string) []string {
	var out []string
	for _, k := range keys {
		if k == "" {
			continue
		}
		if f := shard(k); !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// file is a shard as read: its releases by info hash in the order first
// seen, and how many lines it took.
type file struct {
	recs  map[string]Record
	order []string
	lines int
	nl    bool // ends with a newline, or is empty
}

// read reads a shard; a missing one is empty, a broken line (a write cut
// short) is skipped.
func (c *Catalog) read(name string) file {
	f := file{recs: map[string]Record{}, nl: true}
	data, err := os.ReadFile(filepath.Join(c.dir, name))
	if err != nil {
		if !os.IsNotExist(err) {
			slog.Warn("catalog", "file", name, "err", err)
		}
		return f
	}
	f.nl = len(data) == 0 || data[len(data)-1] == '\n'
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		f.lines++
		var r Record
		if json.Unmarshal(line, &r) != nil || r.InfoHash == "" {
			continue
		}
		if _, ok := f.recs[r.InfoHash]; !ok {
			f.order = append(f.order, r.InfoHash)
		}
		f.recs[r.InfoHash] = r
	}
	return f
}

// Of tells a record is of one of the artists: a key holds the other.
func (r Record) Of(artists []string) bool {
	for _, k := range r.Artists {
		for _, a := range artists {
			if a != "" && (strings.Contains(k, a) || strings.Contains(a, k)) {
				return true
			}
		}
	}
	return false
}

// Find returns the records of the artists, by their keys.
func (c *Catalog) Find(artists []string) []Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	best := map[string]Record{}
	var order []string
	for _, name := range shards(artists) {
		f := c.read(name)
		for _, h := range f.order {
			r := f.recs[h]
			if !r.Of(artists) {
				continue
			}
			old, ok := best[h]
			if !ok {
				order = append(order, h)
			}
			if !ok || r.At.After(old.At) {
				best[h] = r
			}
		}
	}
	out := make([]Record, 0, len(order))
	for _, h := range order {
		out = append(out, best[h])
	}
	return out
}

// Update changes the records of the releases, new ones made as needed, in
// the shards of the artists, which are added to each record's. The record
// f is given is the newest of those shards.
func (c *Catalog) Update(artists []string, hashes []string, f func(*Record)) {
	names := shards(artists)
	if len(names) == 0 || len(hashes) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	files := make(map[string]file, len(names))
	for _, n := range names {
		files[n] = c.read(n)
	}
	now := c.now()
	recs := make([]Record, 0, len(hashes))
	for _, h := range hashes {
		r := Record{InfoHash: h}
		for _, n := range names {
			if old, ok := files[n].recs[h]; ok && (r.At.IsZero() || old.At.After(r.At)) {
				r = old
			}
		}
		r.Artists = slices.Clone(r.Artists)
		f(&r)
		for _, a := range artists {
			if a != "" && !slices.Contains(r.Artists, a) {
				r.Artists = append(r.Artists, a)
			}
		}
		r.At = now
		recs = append(recs, r)
	}
	for _, n := range names {
		if err := c.write(n, files[n], recs); err != nil {
			slog.Warn("catalog", "file", n, "err", err)
		}
	}
}

// write appends the records to a shard, or writes it anew when most of
// its lines would be stale.
func (c *Catalog) write(name string, f file, recs []Record) error {
	var add bytes.Buffer
	if !f.nl {
		add.WriteByte('\n')
	}
	for _, r := range recs {
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		add.Write(b)
		add.WriteByte('\n')
		if _, ok := f.recs[r.InfoHash]; !ok {
			f.order = append(f.order, r.InfoHash)
		}
		f.recs[r.InfoHash] = r
	}
	path := filepath.Join(c.dir, name)
	if lines := f.lines + len(recs); lines > compactFrom && lines > 2*len(f.recs) {
		var all bytes.Buffer
		for _, h := range f.order {
			b, err := json.Marshal(f.recs[h])
			if err != nil {
				return err
			}
			all.Write(b)
			all.WriteByte('\n')
		}
		return writeAtomic(path, all.Bytes())
	}
	out, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if _, err := out.Write(add.Bytes()); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// compactFrom is how many lines a shard may take before stale ones count.
const compactFrom = 64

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
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
