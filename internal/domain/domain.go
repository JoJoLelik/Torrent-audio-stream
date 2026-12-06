// Package domain holds the core entities. It has no dependencies on the torrent
// library, HTTP or storage.
package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Priority is the download priority of a file or a range of pieces.
type Priority int

const (
	PriorityNone   Priority = iota // do not download
	PriorityNormal                 // download in the background
	PriorityHigh                   // download before Normal
)

// FilePlan is what of one file to download, and how urgently: the whole file
// at File; at Edges its head, its last piece and the start of each track
// about to play in it.
type FilePlan struct {
	File, Edges Priority
	Head        int64   // bytes at the start of the file: header, seek table, art
	Starts      []int64 // where tracks about to play start, as offsets in the file
	StartBytes  int64   // bytes wanted from each of Starts
}

// SourceKind tells how a release was added.
type SourceKind string

const (
	SourceMagnet  SourceKind = "magnet"
	SourceTorrent SourceKind = "torrent"
)

// Source is what the user gives us: a magnet link or the bytes of a .torrent file.
type Source struct {
	Kind    SourceKind
	Magnet  string
	Torrent []byte
}

var (
	ErrBadSource = errors.New("source must be a magnet link or a .torrent file")
	ErrNotFound  = errors.New("not found")
	ErrNotReady  = errors.New("release is not ready")
	// ErrUnsupported: the data cannot be served the way it was asked for,
	// e.g. a FLAC image that cannot be cut into tracks.
	ErrUnsupported = errors.New("unsupported")
	// ErrDisabled: the feature is turned off by the daemon's settings.
	ErrDisabled = errors.New("disabled")
	// ErrExists: a name already taken.
	ErrExists = errors.New("already exists")
	// ErrBadName: a name that cannot be used, as of a playlist.
	ErrBadName = errors.New("bad name")
)

func MagnetSource(uri string) (Source, error) {
	uri = strings.TrimSpace(uri)
	if !strings.HasPrefix(strings.ToLower(uri), "magnet:?") {
		return Source{}, ErrBadSource
	}
	return Source{Kind: SourceMagnet, Magnet: uri}, nil
}

func TorrentSource(data []byte) (Source, error) {
	// A .torrent file is a bencoded dictionary.
	if len(data) == 0 || data[0] != 'd' {
		return Source{}, ErrBadSource
	}
	return Source{Kind: SourceTorrent, Torrent: data}, nil
}

// ReleaseState is the lifecycle of a release inside the daemon.
type ReleaseState string

const (
	StateMetadata ReleaseState = "metadata" // waiting for torrent info (magnet)
	StateReady    ReleaseState = "ready"    // tracks known, playable
	StateFailed   ReleaseState = "failed"   // unusable, see Release.Error
)

// Release is one torrent, treated as one album. The unit of the queue.
type Release struct {
	InfoHash string       `json:"infohash"`
	Name     string       `json:"name"`
	State    ReleaseState `json:"state"`
	Error    string       `json:"error,omitempty"`
	Tracks   []Track      `json:"tracks"`
	// Rev counts the changes to what rarely changes: the name, the state,
	// the tracks and the albums. A reader of the brief list asks for a
	// release again when its Rev differs.
	Rev int `json:"rev"`

	// Queued releases are in the playlist and get downloaded as they are
	// played. A release taken out of the queue stays on disk and keeps seeding
	// until the seed policy lets the cache evict it.
	Queued   bool      `json:"queued"`
	AddedAt  time.Time `json:"added_at"`
	PlayedAt time.Time `json:"played_at,omitzero"` // last time a track was opened
	Seed     SeedStats `json:"seed"`

	// Save asks to keep the release: it is downloaded whole and copied, with
	// its original names, to the folder for saved music, where nothing
	// evicts it. SavedTo is that copy once it is made. The copy in the cache
	// keeps seeding by the general rules.
	Save      bool   `json:"save,omitempty"`
	SavedTo   string `json:"saved_to,omitempty"`
	SaveError string `json:"save_error,omitempty"` // why the last copy failed

	// Albums found in the online library, in play order; filled in when the
	// release is read, never stored.
	Albums []Album `json:"albums,omitempty"`
}

// Saving reports whether the release is to be saved and is not yet: it is
// then downloaded whole and not evicted.
func (r Release) Saving() bool { return r.Save && r.SavedTo == "" }

// SeedStats are a release's payload counters over its whole life, across
// restarts. Ratio is Uploaded/Downloaded.
type SeedStats struct {
	Downloaded   int64     `json:"downloaded"`
	Uploaded     int64     `json:"uploaded"`
	LastUploadAt time.Time `json:"last_upload_at,omitzero"`
}

// CacheStats is the disk and transfer picture over all releases.
type CacheStats struct {
	Used       int64   `json:"used"`  // verified bytes on disk
	Limit      int64   `json:"limit"` // 0 = no limit
	Downloaded int64   `json:"downloaded"`
	Uploaded   int64   `json:"uploaded"`
	Ratio      float64 `json:"ratio"`
}

// LastUsed is when the user last cared about the release.
func (r Release) LastUsed() time.Time {
	if r.PlayedAt.After(r.AddedAt) {
		return r.PlayedAt
	}
	return r.AddedAt
}

// Track is one playable audio file inside a release.
type Track struct {
	InfoHash  string `json:"-"`
	FileIndex int    `json:"file"` // index of the file inside the torrent, stable
	Path      string `json:"path"` // path inside the torrent
	Disc      int    `json:"disc,omitempty"`
	Number    int    `json:"number,omitempty"`
	Title     string `json:"title"`
	Artist    string `json:"artist,omitempty"`
	Album     string `json:"album,omitempty"`
	Size      int64  `json:"size"`
	MIME      string `json:"mime"`

	// A track cut from an album image by its .cue: the part of the file from
	// Start to End (zero End means to the end of the file). Several tracks
	// then share one file. Both are zero for an ordinary track.
	Start time.Duration `json:"start,omitempty"`
	End   time.Duration `json:"end,omitempty"`

	// Duration of the track as its file's header tells, once the header has
	// been read; zero until then.
	Duration time.Duration `json:"duration,omitempty"`
	// Bits per sample and sample rate (Hz) from the header; zero until read.
	Bits int `json:"bits,omitempty"`
	Rate int `json:"rate,omitempty"`

	// SeekUnit is the step in which players start and stop inside the file,
	// when it is coarse: a frame of an APE image, whose parts the player
	// cuts itself. Zero if unknown or fine enough not to matter.
	SeekUnit time.Duration `json:"-"`
}

// Length is the track's duration as far as it is known: from the file's
// header, or for a part of an image from its sheet. Zero if unknown.
func (t Track) Length() time.Duration {
	if t.Duration > 0 {
		return t.Duration
	}
	if t.IsPart() && t.End > t.Start {
		return t.End - t.Start
	}
	return 0
}

// Ref identifies a track's file globally; tracks cut from one image share it.
func (t Track) Ref() TrackRef { return TrackRef{InfoHash: t.InfoHash, FileIndex: t.FileIndex} }

// IsPart reports whether the track is a part of an album image.
func (t Track) IsPart() bool { return t.Start > 0 || t.End > 0 }

// DisplayName is what playlists show.
func (t Track) DisplayName() string {
	if t.Artist != "" {
		return t.Artist + " - " + t.Title
	}
	return t.Title
}

// Playing is a track the player plays and the estimated position in it.
type Playing struct {
	InfoHash string        `json:"infohash"`
	Track    Track         `json:"track"`
	Position time.Duration `json:"position"`
	// Since is how long ago the track started playing, as the daemon saw it.
	Since time.Duration `json:"since"`
}

// Album is what an online library (MusicBrainz) knows of one album of a
// release: the tracks in one directory of the torrent. It is looked up in the
// background and shown beside the release; nothing in the torrent changes.
type Album struct {
	Dir    string   `json:"dir"`    // the album's directory in the torrent, "." for the root
	Tracks []int    `json:"tracks"` // indices into Release.Tracks
	Title  string   `json:"title"`
	Artist string   `json:"artist"`
	Year   int      `json:"year,omitempty"`
	Type   string   `json:"type,omitempty"` // Album, EP, Single…, with Live, Compilation…
	Genres []string `json:"genres,omitempty"`
	MBID   string   `json:"mbid"` // MusicBrainz release group

	// Release is the MusicBrainz release whose track list matched ours, and
	// Listing that list; empty when no edition has as many tracks.
	Release string       `json:"release,omitempty"`
	Listing []AlbumTrack `json:"-"`
}

// AlbumTrack is a track of an album as the library lists it.
type AlbumTrack struct {
	Disc, Number int
	Title        string
	Length       time.Duration
}

type TrackRef struct {
	InfoHash  string
	FileIndex int
}

// FileInfo is a file of a torrent as the engine reports it.
type FileInfo struct {
	Index  int
	Path   string // /-separated, relative to the torrent root
	Length int64
	Pad    bool // a padding file (BEP 47): zeros aligning the next file to a piece
}

// TransferStats is a snapshot of a release's swarm and transfer counters.
// Downloaded and Uploaded are payload bytes of the current session.
type TransferStats struct {
	Peers      int   `json:"peers"`
	Seeders    int   `json:"seeders"`
	Completed  int64 `json:"completed"` // verified bytes on disk
	Length     int64 `json:"length"`
	Downloaded int64 `json:"downloaded"`
	Uploaded   int64 `json:"uploaded"`
}

// Download is a file being downloaded: wanted and not on disk whole yet.
type Download struct {
	InfoHash  string `json:"infohash"`
	Release   string `json:"release"`
	FileIndex int    `json:"file"`
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	Completed int64  `json:"completed"`
	Why       string `json:"why"` // DownloadPlay, DownloadTrack, DownloadRelease
}

const (
	DownloadPlay    = "play"    // the track playing, or one of the next
	DownloadTrack   = "track"   // a track being saved into a playlist
	DownloadRelease = "release" // the release is being saved whole
)

// Pending is a release still waiting for its metadata.
type Pending struct {
	InfoHash string `json:"infohash"`
	Name     string `json:"name"`
}

// Downloads is what the daemon downloads now.
type Downloads struct {
	Files    []Download `json:"files"`
	Metadata []Pending  `json:"metadata"`
}

// SavedTrack is a song kept for good: one track copied out of a release into
// the saved folder, tagged, under Genre/Artist/Year - Album/NN - Title. It
// is in the downloads playlist, and in the playlists it was added to.
type SavedTrack struct {
	ID        string `json:"id"` // TrackID of where it came from
	InfoHash  string `json:"infohash"`
	FileIndex int    `json:"file"`
	Number    int    `json:"n,omitempty"` // a part of an album image: its number
	Title     string `json:"title"`
	Artist    string `json:"artist,omitempty"`
	Album     string `json:"album,omitempty"`
	// Path is where the copy is, relative to the saved folder, with slashes;
	// empty until it is made.
	Path    string    `json:"path,omitempty"`
	State   string    `json:"state"` // TrackSaving, TrackSaved, TrackFailed
	Error   string    `json:"error,omitempty"`
	AddedAt time.Time `json:"added_at"`
}

const (
	TrackSaving = "saving"
	TrackSaved  = "saved"
	TrackFailed = "failed"
)

// TrackID names a track of a release: its file, and for a part of an album
// image its number.
func TrackID(hash string, file, number int) string {
	return fmt.Sprintf("%s/%d/%d", hash, file, number)
}

// Playlist is a list of saved tracks in the user's order. The downloads
// playlist is every saved track; taking one out of it deletes the copy.
type Playlist struct {
	Name      string       `json:"name"`
	Downloads bool         `json:"downloads,omitempty"`
	Tracks    []SavedTrack `json:"tracks"`
	// File is the playlist's .m3u8 in the saved folder, for any player.
	File string `json:"file,omitempty"`
	// PlayedAt is when the playlist was last opened in the player.
	PlayedAt time.Time `json:"played_at,omitzero"`
	// Fix is the fixing of its songs, while it runs and after.
	Fix *FixJob `json:"fix,omitempty"`
}

// FixJob is a pass over a playlist's saved songs that brings their files to
// what saving does now: the words in the tags, the rip's links out.
type FixJob struct {
	Running bool `json:"running"`
	Done    int  `json:"done"`
	Total   int  `json:"total"`
	Fixed   int  `json:"fixed"`
	Failed  int  `json:"failed,omitempty"`
}
