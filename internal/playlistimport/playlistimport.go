// Package playlistimport reads lists of songs to import as playlists: the
// files of a streaming service's data export (playlists, the library, the
// listening history), a CSV, an M3U, or plain lines of "artist - title".
// Parse reads a file, or a zip of them; a page of a public playlist is read
// by a Link plugged in with RegisterLink.
package playlistimport

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Track is one song of a list as the file names it.
type Track struct {
	Artist string `json:"artist"`
	Title  string `json:"title"`
	Album  string `json:"album,omitempty"`
	// Plays is how many times the history has it played, for a list made
	// from a listening history; zero elsewhere.
	Plays int `json:"plays,omitempty"`
}

// String is "Artist — Title", or the title alone.
func (t Track) String() string {
	if t.Artist == "" {
		return t.Title
	}
	return t.Artist + " — " + t.Title
}

// List is one playlist as the file has it.
type List struct {
	Name string `json:"name"`
	// Kind is where the list came from: KindPlaylist, KindLibrary,
	// KindHistory, KindCSV, KindText.
	Kind   string  `json:"kind"`
	Tracks []Track `json:"tracks"`
}

const (
	KindPlaylist = "playlist" // a playlist of the export
	KindLibrary  = "library"  // the liked songs of the export
	KindHistory  = "history"  // the listening history, the most played first
	KindCSV      = "csv"
	KindText     = "text"
)

// Names the program gives lists that have none in the file.
const (
	LibraryName = "Liked songs"
	HistoryName = "Listening history"
)

var (
	// ErrFormat: the file is none of the formats known here.
	ErrFormat = errors.New("not a playlist file: expected a data export (zip or .json), a CSV, an M3U or lines of \"artist - title\"")
	// ErrEmpty: the file is of a known format and has no songs.
	ErrEmpty = errors.New("no songs in the file")
	// ErrBadLink: the URL is not of a page a Link reads.
	ErrBadLink = errors.New("not a link to a public playlist")
)

// minPlay is how long a track has to have sounded to count as played, as
// the service's own statistics count it.
const minPlay = 30 * time.Second

// Limits on what is read: a data export is tens of megabytes of history.
const (
	maxEntry = 256 << 20 // one file, in a zip too
	maxZip   = 1 << 30   // all the files of a zip
)

// Parse reads the file name with contents data: a zip of an export, a JSON
// file of it, a CSV, an M3U or plain text. The lists come in the file's
// order; the history's songs come most played first. Files of a zip that
// are none of these are skipped.
func Parse(name string, data []byte) ([]List, error) {
	if bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		return parseZip(data)
	}
	text, isText := decodeText(data)
	if !isText {
		return nil, ErrFormat
	}
	trimmed := strings.TrimLeftFunc(text, unicode.IsSpace)
	ext := strings.ToLower(path.Ext(name))
	switch {
	case strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "["):
		return parseJSON(name, trimmed)
	case ext == ".csv" || ext == ".tsv":
		return parseCSV(name, text)
	}
	return parseText(name, text)
}

func parseZip(data []byte) ([]List, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFormat, err)
	}
	var lists []List
	var history []Track
	var total int64
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || f.UncompressedSize64 > maxEntry {
			continue
		}
		total += int64(f.UncompressedSize64)
		if total > maxZip {
			return nil, fmt.Errorf("%w: the zip unpacks to more than %d MB", ErrFormat, maxZip>>20)
		}
		if ext := strings.ToLower(path.Ext(f.Name)); ext != ".json" && ext != ".csv" && ext != ".txt" && ext != ".m3u" && ext != ".m3u8" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(rc, maxEntry+1))
		rc.Close()
		if err != nil || len(b) > maxEntry {
			continue
		}
		ls, err := Parse(path.Base(f.Name), b)
		if err != nil {
			continue
		}
		for _, l := range ls {
			if l.Kind == KindHistory {
				history = append(history, l.Tracks...)
			} else {
				lists = append(lists, l)
			}
		}
	}
	if len(history) > 0 {
		lists = append(lists, List{Name: HistoryName, Kind: KindHistory, Tracks: mergePlays(history)})
	}
	if len(lists) == 0 {
		return nil, fmt.Errorf("%w: nothing in the zip to import", ErrFormat)
	}
	return lists, nil
}

// decodeText returns data as a string, from UTF-8 or UTF-16 with a byte
// order mark; false when it is not text.
func decodeText(data []byte) (string, bool) {
	switch {
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}), bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		be := data[0] == 0xFE
		data = data[2:]
		u := make([]uint16, 0, len(data)/2)
		for i := 0; i+1 < len(data); i += 2 {
			if be {
				u = append(u, uint16(data[i])<<8|uint16(data[i+1]))
			} else {
				u = append(u, uint16(data[i+1])<<8|uint16(data[i]))
			}
		}
		return string(utf16.Decode(u)), true
	case bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}):
		data = data[3:]
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", false
	}
	return string(data), true
}

// --- the export's JSON files ---

// exportPlaylists is Playlist1.json: the user's playlists.
type exportPlaylists struct {
	Playlists []struct {
		Name  string `json:"name"`
		Items []struct {
			Track *struct {
				TrackName  string `json:"trackName"`
				ArtistName string `json:"artistName"`
				AlbumName  string `json:"albumName"`
			} `json:"track"`
		} `json:"items"`
	} `json:"playlists"`
}

// exportLibrary is YourLibrary.json: the liked songs, among albums, shows…
type exportLibrary struct {
	Tracks []struct {
		Artist string `json:"artist"`
		Album  string `json:"album"`
		Track  string `json:"track"`
	} `json:"tracks"`
}

// historyEntry is one play of Streaming_History_Audio_*.json (the extended
// history) or StreamingHistory*.json (the last year).
type historyEntry struct {
	Track    string `json:"master_metadata_track_name"`
	Artist   string `json:"master_metadata_album_artist_name"`
	Album    string `json:"master_metadata_album_album_name"`
	MsPlayed int64  `json:"ms_played"`
	// The short history's names.
	TrackName     string `json:"trackName"`
	ArtistName    string `json:"artistName"`
	MsPlayedShort int64  `json:"msPlayed"`
}

func parseJSON(name, text string) ([]List, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	if strings.HasPrefix(text, "[") {
		var plays []historyEntry
		if err := dec.Decode(&plays); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrFormat, err)
		}
		return parseHistory(plays)
	}
	var probe map[string]json.RawMessage
	if err := dec.Decode(&probe); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFormat, err)
	}
	if raw, ok := probe["playlists"]; ok {
		var e exportPlaylists
		if err := json.Unmarshal([]byte(`{"playlists":`+string(raw)+`}`), &e); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrFormat, err)
		}
		var lists []List
		for _, p := range e.Playlists {
			l := List{Name: strings.TrimSpace(p.Name), Kind: KindPlaylist}
			for _, it := range p.Items {
				if it.Track == nil || it.Track.TrackName == "" {
					continue // a podcast episode, or a local file of the user's
				}
				l.Tracks = append(l.Tracks, Track{Artist: it.Track.ArtistName, Title: it.Track.TrackName, Album: it.Track.AlbumName})
			}
			if l.Name == "" {
				l.Name = strings.TrimSuffix(name, path.Ext(name))
			}
			if len(l.Tracks) > 0 {
				lists = append(lists, l)
			}
		}
		if len(lists) == 0 {
			return nil, ErrEmpty
		}
		return lists, nil
	}
	if raw, ok := probe["tracks"]; ok {
		var e exportLibrary
		if err := json.Unmarshal([]byte(`{"tracks":`+string(raw)+`}`), &e); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrFormat, err)
		}
		l := List{Name: LibraryName, Kind: KindLibrary}
		for _, t := range e.Tracks {
			if t.Track != "" {
				l.Tracks = append(l.Tracks, Track{Artist: t.Artist, Title: t.Track, Album: t.Album})
			}
		}
		if len(l.Tracks) == 0 {
			return nil, ErrEmpty
		}
		return []List{l}, nil
	}
	return nil, ErrFormat
}

// parseHistory folds the plays into songs, the most played first. A play
// shorter than minPlay is a skip and does not count; a song only skipped is
// left out.
func parseHistory(plays []historyEntry) ([]List, error) {
	var tracks []Track
	known := false
	for _, p := range plays {
		title, artist, played := p.Track, p.Artist, p.MsPlayed
		if title == "" {
			title, artist, played = p.TrackName, p.ArtistName, p.MsPlayedShort
		}
		if title == "" {
			continue // an episode, an audiobook
		}
		known = true
		if time.Duration(played)*time.Millisecond < minPlay {
			continue
		}
		tracks = append(tracks, Track{Artist: artist, Title: title, Album: p.Album, Plays: 1})
	}
	if !known {
		return nil, ErrFormat
	}
	if len(tracks) == 0 {
		return nil, ErrEmpty
	}
	return []List{{Name: HistoryName, Kind: KindHistory, Tracks: mergePlays(tracks)}}, nil
}

// mergePlays adds up the plays of one song, the most played first; among
// equals, the one played first in the list first.
func mergePlays(tracks []Track) []Track {
	type key struct{ artist, title string }
	at := map[key]int{}
	var out []Track
	for _, t := range tracks {
		k := key{Key(t.Artist), Key(t.Title)}
		if i, ok := at[k]; ok {
			out[i].Plays += t.Plays
			if out[i].Album == "" {
				out[i].Album = t.Album
			}
			continue
		}
		at[k] = len(out)
		out = append(out, t)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Plays > out[j].Plays })
	return out
}

// --- CSV: an export tool's, or any with named columns ---

// Column names as the tools write them, lower case.
var (
	titleCols  = []string{"track name", "track", "title", "name", "song", "song name", "track title"}
	artistCols = []string{"artist name(s)", "artist name", "artist", "artists", "artist(s)", "performer"}
	albumCols  = []string{"album name", "album", "release"}
)

func parseCSV(name, text string) ([]List, error) {
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	if strings.ToLower(path.Ext(name)) == ".tsv" {
		r.Comma = '\t'
	}
	rows, err := r.ReadAll()
	if err != nil || len(rows) < 2 {
		return nil, ErrFormat
	}
	col := func(names []string) int {
		for i, h := range rows[0] {
			if slices.Contains(names, strings.ToLower(strings.TrimSpace(h))) {
				return i
			}
		}
		return -1
	}
	ti, ai, bi := col(titleCols), col(artistCols), col(albumCols)
	if ti < 0 {
		return nil, ErrFormat
	}
	l := List{Name: strings.TrimSuffix(name, path.Ext(name)), Kind: KindCSV}
	for _, row := range rows[1:] {
		get := func(i int) string {
			if i < 0 || i >= len(row) {
				return ""
			}
			return strings.TrimSpace(row[i])
		}
		if t := get(ti); t != "" {
			l.Tracks = append(l.Tracks, Track{Artist: get(ai), Title: t, Album: get(bi)})
		}
	}
	if len(l.Tracks) == 0 {
		return nil, ErrEmpty
	}
	return []List{l}, nil
}

// --- text: lines, an M3U among them ---

// separators between the artist and the title of a line, the longest first.
var separators = []string{" — ", " – ", " - ", "\t", " —", "— ", " –", "– "}

// parseText reads a song a line: "artist - title", with a dash of any
// kind or a tab between; a line without one is a title. Lines starting
// with # are comments, but #EXTINF of an M3U names the song, and the file
// names after it are ignored.
func parseText(name, text string) ([]List, error) {
	l := List{Name: strings.TrimSuffix(name, path.Ext(name)), Kind: KindText}
	m3u := false
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
			continue
		case strings.HasPrefix(line, "#EXTM3U"):
			m3u = true
			continue
		case strings.HasPrefix(line, "#EXTINF:"):
			m3u = true
			_, line, _ = strings.Cut(line, ",")
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
		case strings.HasPrefix(line, "#"):
			continue
		case m3u:
			continue // a path or a URL
		}
		if t, ok := splitLine(line); ok {
			l.Tracks = append(l.Tracks, t)
		}
	}
	if len(l.Tracks) == 0 {
		return nil, ErrFormat
	}
	return []List{l}, nil
}

// splitLine reads "artist - title"; false for a line that cannot be a
// song, as a URL or a path.
func splitLine(line string) (Track, bool) {
	if strings.Contains(line, "://") || strings.ContainsAny(line, "\\") || strings.HasSuffix(strings.ToLower(line), ".flac") || strings.HasSuffix(strings.ToLower(line), ".mp3") {
		return Track{}, false
	}
	for _, sep := range separators {
		if a, t, ok := strings.Cut(line, sep); ok {
			a, t = strings.TrimSpace(a), strings.TrimSpace(t)
			if a != "" && t != "" {
				return Track{Artist: a, Title: t}, true
			}
		}
	}
	return Track{Title: line}, true
}

// --- matching ---

// Key reduces a title or a name for matching: lower case, letters and
// digits only, ё as е, Greek letters in Latin as titles spell them.
func Key(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r == 'ё':
			b.WriteRune('е')
		case greek[r] != "":
			b.WriteString(greek[r])
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(unicode.ToLower(stripAccent(r)))
		}
	}
	return b.String()
}

// Base is a title without what the exports and the tags add after it: a
// bracketed note or one after a dash. "Rain (Live)" and "Rain - 2011
// Remaster" are "Rain". A title that is all note stays as it is.
func Base(title string) string {
	t := title
	for _, sep := range []string{" (", " [", " - ", " – ", " — "} {
		if i := strings.Index(t, sep); i > 0 {
			t = t[:i]
		}
	}
	if t = strings.TrimSpace(t); t == "" {
		return strings.TrimSpace(title)
	}
	return t
}

// Artists splits a field naming several artists: "A, B", "A & B", "A feat.
// B", "A x B". The first is the main one.
func Artists(s string) []string {
	s = strings.ReplaceAll(s, " ", " ")
	for _, sep := range []string{" feat. ", " feat ", " ft. ", " ft ", " featuring ", ", ", " & ", " x ", " × ", "; ", " / "} {
		if i := strings.Index(strings.ToLower(s), sep); i > 0 {
			s = s[:i]
		}
	}
	return []string{strings.TrimSpace(s)}
}

var greek = map[rune]string{
	'α': "a", 'β': "b", 'γ': "g", 'δ': "d", 'ε': "e", 'ζ': "z", 'η': "e", 'θ': "th", 'ι': "i", 'κ': "k", 'λ': "l", 'μ': "m",
	'ν': "n", 'ξ': "x", 'ο': "o", 'π': "p", 'ρ': "r", 'σ': "s", 'ς': "s", 'τ': "t", 'υ': "y", 'φ': "ph", 'χ': "ch", 'ψ': "ps", 'ω': "o",
	'ά': "a", 'έ': "e", 'ή': "e", 'ί': "i", 'ό': "o", 'ύ': "y", 'ώ': "o", 'ϊ': "i", 'ϋ': "y", 'ΐ': "i", 'ΰ': "y",
}

// stripAccent drops the accent of a Latin letter: é is e, as MusicBrainz
// searches it.
func stripAccent(r rune) rune {
	if p, ok := accents[r]; ok {
		return p
	}
	return r
}

var accents = map[rune]rune{
	'à': 'a', 'á': 'a', 'â': 'a', 'ã': 'a', 'ä': 'a', 'å': 'a', 'ą': 'a',
	'è': 'e', 'é': 'e', 'ê': 'e', 'ë': 'e', 'ę': 'e', 'ě': 'e',
	'ì': 'i', 'í': 'i', 'î': 'i', 'ï': 'i', 'ı': 'i',
	'ò': 'o', 'ó': 'o', 'ô': 'o', 'õ': 'o', 'ö': 'o', 'ø': 'o',
	'ù': 'u', 'ú': 'u', 'û': 'u', 'ü': 'u', 'ů': 'u',
	'ý': 'y', 'ÿ': 'y', 'ñ': 'n', 'ń': 'n', 'ň': 'n', 'ç': 'c', 'ć': 'c', 'č': 'c',
	'š': 's', 'ś': 's', 'ş': 's', 'ž': 'z', 'ź': 'z', 'ż': 'z', 'ř': 'r', 'ď': 'd', 'ť': 't',
	'ł': 'l', 'ľ': 'l', 'ğ': 'g', 'ß': 's', 'æ': 'a', 'œ': 'o',
}

// --- an import under way ---

// Job is an import: the songs of a list looked up one by one and put in a
// playlist. Missing are those not found and why.
type Job struct {
	ID       string `json:"id"`
	Playlist string `json:"playlist"`
	// Replace is the ID of the track of the playlist another release of
	// is looked for, the song as released; empty for an import.
	Replace string `json:"replace,omitempty"`
	// Keep keeps the track replaced in the playlist: the one found goes
	// right after it, not in its place.
	Keep     bool      `json:"keep,omitempty"`
	Total    int       `json:"total"`
	Done     int       `json:"done"`
	Found    int       `json:"found"`
	State    string    `json:"state"`             // JobWaiting, JobRunning, JobDone, JobCancelled
	Current  string    `json:"current,omitempty"` // the song being looked up
	Missing  []Missing `json:"missing"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitzero"`
}

const (
	JobWaiting   = "waiting" // for an earlier import to end
	JobRunning   = "running"
	JobDone      = "done"
	JobCancelled = "cancelled"
)

// Missing is a song of the list that was not found.
type Missing struct {
	Track Track  `json:"track"`
	Why   string `json:"why"`
	// Tries counts the looks again on their own, a day apart.
	Tries int `json:"tries,omitempty"`
}

// --- links to public playlists ---

// Link reads the songs of a public playlist by its URL. Fetch returns
// ErrBadLink for a URL that is not one of its pages.
type Link interface {
	Fetch(ctx context.Context, url string) ([]List, error)
}

var links []func(*http.Client) Link

// RegisterLink adds a reader of links to those Links tries, in the order
// added.
func RegisterLink(f func(*http.Client) Link) { links = append(links, f) }

// Links reads a link with every reader registered; nil when none is.
func Links(c *http.Client) Link {
	if len(links) == 0 {
		return nil
	}
	m := make(multiLink, 0, len(links))
	for _, f := range links {
		m = append(m, f(c))
	}
	return m
}

type multiLink []Link

func (m multiLink) Fetch(ctx context.Context, url string) ([]List, error) {
	for _, l := range m {
		lists, err := l.Fetch(ctx, url)
		if errors.Is(err, ErrBadLink) {
			continue
		}
		return lists, err
	}
	return nil, ErrBadLink
}
