// Package httpapi serves tracks, playlists and the control API. The full
// description, in Russian, with fields and examples is docs/API.md.
//
//	GET  /                          web UI: add, queue, progress, remove
//	GET  /c/{hash}/{file}/{n}/{name} track n of a FLAC album image, cut by its .cue
//	GET  /t/{hash}/{file}[/{name}]   one track, Range supported; name is cosmetic
//	GET  /p/queue.m3u                the whole queue as a playlist
//	GET  /p/r/{hash}.m3u             one release as a playlist
//	                                 (.m3u8 works too, see writeM3U)
//	GET  /api/health
//	GET  /debug                      diagnostics page: DHT, peers and where they came from
//	GET  /debug/diag                 the same as JSON
//	GET  /debug/status               torrent library status: peers, choking, rates
//	GET  /debug/pprof/               Go profiles: cpu, heap, goroutines
//	GET  /downloads                  page: the files being downloaded now
//	GET  /imports                    page: the imports of playlists, found and not
//	GET  /api/releases[?brief=1]     all releases with transfer and seed stats,
//	                                 plus cache totals; brief: without tracks and albums
//	POST /api/releases               add or queue again: application/x-bittorrent
//	                                 body, or JSON {"magnet": "..."}, or a text/plain magnet
//	GET  /api/releases/{hash}
//	DELETE /api/releases/{hash}      take out of the queue, keep seeding;
//	                                 ?purge=1 deletes the files now
//	POST /api/releases/{hash}/save   download whole and copy to the saved folder
//	DELETE /api/releases/{hash}/save take the mark off; a copy made stays
//	GET  /api/search?q=…[&lossless=1][&prefer=cd|hires] releases on public
//	                                 torrent indexes; add one with POST /api/releases
//	GET  /settings                   settings page
//	GET  /api/settings               the settings: values, defaults, where each comes from
//	PUT  /api/settings               save settings for the next start: {"key": "value"}
//	POST /api/restart                start anew with the saved settings
//	GET  /api/backup                 a zip of the user's data: queue, saved songs, playlists,
//	                                 imports, catalog, .torrent files
//	POST /api/backup                 stage a backup (the zip as the body, or a form's "file")
//	                                 to be put in place at the next start
//	GET  /api/network/qr/{index}     QR code for a local-network URL shown by settings
//	POST /api/support-report         create a local ZIP with the user's request and
//	                                 selected metadata/log; never uploads it
//	GET  /api/genres                 the genres MusicBrainz knows
//	GET  /api/genres/artists?genre=…&genre=…[&offset=N] artists of all the
//	                                 genres, most listened first, a page of 100
//	GET  /api/genres/compilations?genre=…[&offset=N] compilations of them
//	GET  /api/artists?q=…            artists of that name in MusicBrainz, most listened first
//	GET  /api/songs?q=…              songs by title, or artist and title, and their albums
//	GET  /api/artists/{mbid}         an artist's discography: albums, EPs, singles, live…
//	GET  /api/artists/{mbid}/similar artists like them: ListenBrainz and Deezer
//	GET  /api/recommendations        artists like those of the releases here, and in shelves
//	GET  /api/pictures/{id}          an artist's picture on Deezer, by its ID there
//	GET  /api/lyrics/{hash}/{file}[?n=N] words of a track (n: a part of an image), LRCLIB
//	GET  /api/playing                what the player plays now and how far, 204 if nothing
//	GET  /api/downloads              the files being downloaded now and why, and the
//	                                 releases waiting for metadata
//	GET  /api/covers/{mbid}          front cover of an album found in MusicBrainz
//	                                 (albums[].mbid of a release), 404 if none
//	GET  /api/playlists              saved tracks' playlists, the downloads first
//	POST /api/playlists              make one: {"name": "…"}
//	PATCH /api/playlists/{name}      rename: {"name": "…"}
//	DELETE /api/playlists/{name}     delete it; its tracks stay saved
//	PUT  /api/playlists/{name}/order {"tracks": [ids]} in the new order
//	POST /api/playlists/{name}/tracks save a track and put it in:
//	                                 {"infohash", "file", "n"}
//	DELETE /api/playlists/{name}/tracks/{id} out of it; out of the downloads
//	                                 playlist the copy is deleted
//	POST /api/playlists/{name}/move  {"id", "to"}: to the end of another playlist
//	POST /api/playlists/{name}/replace {"id"}: look for another release of
//	                                 the song as released, put in its place; 202
//	POST /api/playlists/{name}/play  open its .m3u8 in the player
//	POST /api/import/parse           the lists in a file (body, ?name=, or multipart "file")
//	POST /api/import/link            {"url"}: the songs of a public playlist
//	POST /api/import                 {"name", "tracks"}: import them into a playlist, 202
//	GET  /api/import                 the imports and their progress
//	DELETE /api/import/{id}          stop one, or forget one that is over
//	GET  /api/player                 the desktop player in use, 404 if none
//	POST /api/player[?release={hash}[&file=N[&n=M]]] open the queue, or one
//	                                 release, from a track of it, in it
package httpapi

import (
	"bytes"
	"context"
	"crypto/sha1"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/pprof"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"torrent-audio-stream/internal/backup"
	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/library"
	"torrent-audio-stream/internal/search"
	"torrent-audio-stream/internal/seedpolicy"
	"torrent-audio-stream/pkg/supportreport"
)

// Backend is what the API needs from the service.
type Backend interface {
	Add(ctx context.Context, src domain.Source) (domain.Release, error)
	Remove(hash string) error
	Delete(hash string) error
	Save(hash string) error
	Unsave(hash string) error
	Releases() []domain.Release
	ReleasesBrief() []domain.Release // without tracks and albums
	Release(hash string) (domain.Release, bool)
	Stats(hash string) (domain.TransferStats, error)
	Track(hash string, file int) (domain.Track, error)
	OpenTrack(ctx context.Context, hash string, file int) (io.ReadSeekCloser, domain.Track, error)
	OpenPart(ctx context.Context, hash string, file, number int) (io.ReadSeekCloser, int64, domain.Track, error)
	Verdict(r domain.Release) seedpolicy.Verdict
	Cache() domain.CacheStats
	Downloads() domain.Downloads
	Cover(ctx context.Context, mbid string) ([]byte, error)
	Lyrics(ctx context.Context, hash string, file, number int) (library.Lyrics, error)
	SimilarArtists(ctx context.Context, mbid string) ([]library.Similar, error)
	Recommendations(ctx context.Context) ([]library.Similar, error)
	Playing() (domain.Playing, bool)
}

type Config struct {
	Version string
	// AddWait is how long POST /api/releases waits for metadata by default.
	AddWait time.Duration

	// Player is the desktop player on this machine that /api/player hands
	// playlists to; nil if there is none. It is shown to the UI as JSON.
	Player Player
	// PlaylistDir is where the playlists for the player are written.
	PlaylistDir string
	// SavedDir is the saved folder, whose songs /s/ and /p/s/ serve to
	// other devices; "" turns them off.
	SavedDir string
	// LocalURL is the daemon's address as the player on this machine
	// reaches it, e.g. http://127.0.0.1:8080.
	LocalURL string

	// Search finds releases on torrent indexes; nil: /api/search is 404.
	Search Searcher
	// Library finds artists, their discographies, and artists and
	// compilations by genre; nil: /api/genres and /api/artists are 404.
	Library Library
	// Settings reads and writes the daemon's settings; nil: /settings and
	// /api/settings are 404.
	Settings Settings
	// Links reads public playlists by URL for POST /api/import/link; nil:
	// 501.
	Links Linker
	// Backup writes and stages backups for /api/backup; nil: 404.
	Backup Backup
	// NetworkURLs are the addresses other devices can use when the daemon
	// listens on a wildcard address. QR codes are generated locally.
	NetworkURLs []string
	// CreateReport creates a local support archive on an explicit request.
	// Nil disables the endpoint; the API never schedules report collection.
	CreateReport func(context.Context, supportreport.Request) (supportreport.Result, error)

	// Docs are the files of the about page by name: quickstart, features,
	// changelog, log. GET /api/about/{name} serves them.
	Docs map[string]string
}

// Settings are the daemon's settings as the settings page shows them.
type Settings interface {
	// View is the settings, as JSON.
	View() (any, error)
	// Save writes settings, key to value, for the next start. An error
	// that wraps ErrBadSettings is the values' fault.
	Save(values map[string]string) error
	// Restart starts the daemon anew with the saved settings, soon after
	// it returns.
	Restart() error
}

// Backup writes a backup of the user's data and stages one to be put in
// place at the next start.
type Backup interface {
	// Name is the name the backup is offered under.
	Name() string
	Write(w io.Writer) error
	// Stage checks a backup and unpacks it for the next start. An error
	// that wraps backup.ErrBad is the file's fault.
	Stage(data []byte) (backup.Manifest, error)
}

// ErrBadSettings is a setting with a value it cannot take.
var ErrBadSettings = errors.New("bad settings")

// Library is a music library: artists, their discographies, genres.
type Library interface {
	FindArtists(ctx context.Context, q string) ([]library.Artist, error)
	FindSongs(ctx context.Context, q string) ([]library.Song, error)
	Discography(ctx context.Context, mbid string) (library.Discography, error)
	Genres(ctx context.Context) ([]string, error)
	ArtistsOf(ctx context.Context, genres []string, offset int) (library.Page[library.Artist], error)
	CompilationsOf(ctx context.Context, genres []string, offset int) (library.Page[library.Compilation], error)
}

// Searcher finds releases on torrent indexes.
type Searcher interface {
	Search(ctx context.Context, query string, lossless bool) (search.Answer, error)
}

// Player opens a playlist file in a desktop player.
type Player interface {
	Open(playlist string) error
}

type API struct {
	cfg Config
	b   Backend
	// started tells one run of the daemon from the next: the settings page
	// waits for it to change after a restart.
	started time.Time
}

func New(cfg Config, b Backend) http.Handler {
	if cfg.AddWait <= 0 {
		cfg.AddWait = 30 * time.Second
	}
	a := &API{cfg: cfg, b: b, started: time.Now()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// A new version of the daemon brings a new page: never from the cache.
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(uiPage)
	})
	mux.HandleFunc("GET /c/{hash}/{file}/{n}/{name...}", a.part)
	mux.HandleFunc("GET /t/{hash}/{file}", a.track)
	mux.HandleFunc("GET /t/{hash}/{file}/{name...}", a.track)
	mux.HandleFunc("GET /p/queue.m3u8", a.queuePlaylist)
	mux.HandleFunc("GET /p/queue.m3u", a.queuePlaylist)
	mux.HandleFunc("GET /p/r/{name}", a.releasePlaylist)
	mux.HandleFunc("GET /api/health", a.health)
	mux.HandleFunc("GET /api/about/{name}", a.about)
	mux.HandleFunc("GET /api/releases", a.listReleases)
	mux.HandleFunc("POST /api/releases", a.addRelease)
	mux.HandleFunc("GET /api/releases/{hash}", a.getRelease)
	mux.HandleFunc("DELETE /api/releases/{hash}", a.deleteRelease)
	mux.HandleFunc("GET /api/covers/{mbid}", a.cover)
	mux.HandleFunc("GET /api/lyrics/{hash}/{file}", a.lyrics)
	mux.HandleFunc("GET /api/playing", a.playing)
	mux.HandleFunc("GET /api/downloads", func(w http.ResponseWriter, r *http.Request) { writeTagged(w, r, a.b.Downloads()) })
	mux.HandleFunc("GET /downloads", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(downloadsPage)
	})
	mux.HandleFunc("GET /imports", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(importsPage)
	})
	mux.HandleFunc("GET /api/search", a.search)
	mux.HandleFunc("GET /settings", a.settingsPage)
	mux.HandleFunc("GET /api/settings", a.getSettings)
	mux.HandleFunc("PUT /api/settings", a.putSettings)
	mux.HandleFunc("POST /api/restart", a.restart)
	mux.HandleFunc("GET /api/backup", a.getBackup)
	mux.HandleFunc("POST /api/backup", a.putBackup)
	mux.HandleFunc("GET /api/network/qr/{index}", a.networkQR)
	mux.HandleFunc("POST /api/support-report", a.createSupportReport)
	mux.HandleFunc("GET /api/artists", a.findArtists)
	mux.HandleFunc("GET /api/songs", a.findSongs)
	a.routePlaylists(mux)
	a.routeSaved(mux)
	a.routeImports(mux)
	mux.HandleFunc("GET /api/artists/{mbid}", a.discography)
	mux.HandleFunc("GET /api/artists/{mbid}/similar", a.similar)
	mux.HandleFunc("GET /api/recommendations", a.recommendations)
	mux.HandleFunc("GET /api/pictures/{id}", a.picture)
	mux.HandleFunc("GET /api/genres", a.genres)
	mux.HandleFunc("GET /api/genres/artists", a.genreArtists)
	mux.HandleFunc("GET /api/genres/compilations", a.genreCompilations)
	mux.HandleFunc("GET /api/player", a.getPlayer)
	mux.HandleFunc("GET /api/client", a.client)
	mux.HandleFunc("POST /api/player", a.openPlayer)
	mux.HandleFunc("POST /api/releases/{hash}/save", a.saveRelease)
	mux.HandleFunc("DELETE /api/releases/{hash}/save", a.saveRelease)
	if st, ok := b.(interface{ WriteStatus(io.Writer) }); ok {
		mux.HandleFunc("GET /debug/status", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			st.WriteStatus(w)
		})
	}
	// The profiles of the Go runtime, on the loopback like all the rest:
	// go tool pprof http://127.0.0.1:8080/debug/pprof/profile
	mux.HandleFunc("GET /debug/pprof/", pprof.Index)
	mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
	if dg, ok := b.(interface{ Diag() domain.Diag }); ok {
		mux.HandleFunc("GET /debug", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(debugPage)
		})
		mux.HandleFunc("GET /debug/diag", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, dg.Diag())
		})
	}
	return logRequests(mux)
}

func (a *API) networkQR(w http.ResponseWriter, r *http.Request) {
	i, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || i < 0 || i >= len(a.cfg.NetworkURLs) {
		http.NotFound(w, r)
		return
	}
	q, err := qrcode.New(a.cfg.NetworkURLs[i], qrcode.Medium)
	if err != nil {
		http.Error(w, "qr code: "+err.Error(), http.StatusInternalServerError)
		return
	}
	// Whole pixels per module, no border of its own: sharp at any size the
	// page scales it to, and the page draws the margin.
	q.DisableBorder = true
	png, err := q.PNG(-8)
	if err != nil {
		http.Error(w, "qr code: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(png)
}

func (a *API) createSupportReport(w http.ResponseWriter, r *http.Request) {
	if a.cfg.CreateReport == nil {
		http.NotFound(w, r)
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "нужен Content-Type application/json"})
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "запрос с другой страницы запрещён"})
			return
		}
	}
	var req supportreport.Request
	if !readJSON(w, r, &req) {
		return
	}
	if req.Kind != "Ошибка" && req.Kind != "Запрос" && req.Kind != "Пожелание" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "неизвестный вид обращения"})
		return
	}
	result, err := a.cfg.CreateReport(r.Context(), req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, result)
}

//go:embed debug.html
var debugPage []byte

//go:embed downloads.html
var downloadsPage []byte

//go:embed imports.html
var importsPage []byte

//go:embed settings.html
var settingsHTML []byte

//go:embed ui.html
var uiPage []byte

// --- tracks ---

func (a *API) track(w http.ResponseWriter, r *http.Request) {
	hash := r.PathValue("hash")
	file, err := strconv.Atoi(r.PathValue("file"))
	if err != nil {
		http.Error(w, "bad file index", http.StatusBadRequest)
		return
	}

	if r.Method == http.MethodHead {
		t, err := a.b.Track(hash, file)
		if err != nil {
			a.httpError(w, err)
			return
		}
		w.Header().Set("Content-Type", t.MIME)
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.FormatInt(t.Size, 10))
		return
	}

	rc, t, err := a.b.OpenTrack(r.Context(), hash, file)
	if err != nil {
		a.httpError(w, err)
		return
	}
	defer rc.Close()
	title := t.DisplayName()
	if t.IsPart() {
		// One file holds the whole album; which part plays is up to the player.
		title = path.Base(t.Path)
	}
	slog.Log(r.Context(), openedLevel(r), "track opened", "torrent", hash, "file", file, "title", title,
		"range", r.Header.Get("Range"), "agent", r.UserAgent())
	// Content-Type is set explicitly so ServeContent does not sniff, which would
	// read the start of the file before answering.
	w.Header().Set("Content-Type", t.MIME)
	http.ServeContent(earlyHeaders{w}, r, "", time.Time{}, rc)
}

// openedLevel is Info for a request that starts a track and Debug for one
// that continues it: VLC reads an APE image with a new request for every
// frame, one every 1.67 s, which would bury everything else in the log.
func openedLevel(r *http.Request) slog.Level {
	rng := r.Header.Get("Range")
	if rng == "" || strings.HasPrefix(rng, "bytes=0-") {
		return slog.LevelInfo
	}
	return slog.LevelDebug
}

// part serves a track cut from a FLAC album image as a FLAC file of its own.
func (a *API) part(w http.ResponseWriter, r *http.Request) {
	hash := r.PathValue("hash")
	file, err1 := strconv.Atoi(r.PathValue("file"))
	n, err2 := strconv.Atoi(r.PathValue("n"))
	if err1 != nil || err2 != nil {
		http.Error(w, "bad file index or track number", http.StatusBadRequest)
		return
	}
	start := time.Now()
	rc, size, t, err := a.b.OpenPart(r.Context(), hash, file, n)
	if err != nil {
		a.httpError(w, err)
		return
	}
	defer rc.Close()
	slog.Log(r.Context(), openedLevel(r), "track opened", "torrent", hash, "file", file, "part", n, "title", t.DisplayName(),
		"range", r.Header.Get("Range"), "agent", r.UserAgent(), "cut", time.Since(start).Round(time.Millisecond))
	w.Header().Set("Content-Type", "audio/flac")
	http.ServeContent(earlyHeaders{w}, r, "", time.Time{}, &sized{rc, size})
}

// earlyHeaders sends the response's headers as soon as they are written,
// not with the first bytes of the body: status, length and type are known
// before the data has come from the swarm. A player that gives up waiting
// for a server's answer (AIMP after 5 s) sees one at once and waits for the
// data instead.
type earlyHeaders struct{ http.ResponseWriter }

func (w earlyHeaders) WriteHeader(code int) {
	w.ResponseWriter.WriteHeader(code)
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// sized reports a fixed size to ServeContent, which finds the size by
// seeking to the end.
type sized struct {
	io.ReadSeeker
	size int64
}

func (s *sized) Seek(off int64, whence int) (int64, error) {
	if whence == io.SeekEnd {
		return s.ReadSeeker.Seek(s.size+off, io.SeekStart)
	}
	return s.ReadSeeker.Seek(off, whence)
}

// --- playlists ---

func baseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// TrackURL is the stable URL of a track; the file name at the end helps
// players that pick a decoder by extension and shows up in their UI.
func TrackURL(base string, t domain.Track) string {
	if !t.IsPart() {
		return fmt.Sprintf("%s/t/%s/%d/%s", base, t.InfoHash, t.FileIndex, url.PathEscape(path.Base(t.Path)))
	}
	name := fmt.Sprintf("%02d. %s%s", t.Number, strings.ReplaceAll(t.Title, "/", "-"), path.Ext(t.Path))
	if Cuttable(t) {
		return fmt.Sprintf("%s/c/%s/%d/%d/%s", base, t.InfoHash, t.FileIndex, t.Number, url.PathEscape(name))
	}
	// All parts of an image are one file; the cosmetic name tells them apart.
	return fmt.Sprintf("%s/t/%s/%d/%s", base, t.InfoHash, t.FileIndex, url.PathEscape(name))
}

// Cuttable reports whether a part of an album image is served as a file of
// its own (FLAC), rather than as the whole image for the player to cut.
func Cuttable(t domain.Track) bool {
	return t.IsPart() && strings.EqualFold(path.Ext(t.Path), ".flac")
}

// PlaylistURL is the URL of one release's playlist.
func PlaylistURL(base, hash string) string {
	return base + "/p/r/" + hash + ".m3u"
}

// writeM3U writes an extended M3U playlist in UTF-8.
//
// .m3u is what we hand out. Players that support HLS (AIMP with bass_hls,
// ffmpeg) take a .m3u8 URL for an HLS stream and play it as a single endless
// track: no list, no seeking. A .m3u gets a UTF-8 BOM, because without it
// AIMP and Winamp-style players read .m3u in the ANSI code page and garble
// non-Latin titles; VLC and foobar2000 skip the BOM.
func writeM3U(w http.ResponseWriter, name, base string, tracks []domain.Track) {
	writePlaylist(w, name, m3u(name, base, tracks))
}

// writePlaylist sends a playlist text with its length. Without one a long
// playlist goes chunked, and AIMP on Android takes such a response for an
// internet radio stream: one endless item, no list, no seeking.
func writePlaylist(w http.ResponseWriter, name, body string) {
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", name))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Write([]byte(body))
}

// m3u is the playlist text; see writeM3U.
func m3u(name, base string, tracks []domain.Track) string {
	var sb strings.Builder
	if strings.HasSuffix(name, ".m3u") {
		sb.WriteString("\uFEFF")
	}
	sb.WriteString("#EXTM3U\n")
	for _, t := range tracks {
		title := strings.NewReplacer("\n", " ", "\r", " ").Replace(t.DisplayName())
		// -1 until the duration is known: the player finds out itself.
		dur := -1
		if l := t.Length(); l > 0 {
			dur = int(l.Round(time.Second).Seconds())
		}
		fmt.Fprintf(&sb, "#EXTINF:%d,%s\n", dur, title)
		if !t.IsPart() {
			fmt.Fprintf(&sb, "%s\n", TrackURL(base, t))
			continue
		}
		if Cuttable(t) {
			fmt.Fprintf(&sb, "%s\n", TrackURL(base, t))
			continue
		}
		// A part of an image that is not cut (APE, WavPack): the whole file
		// with VLC's start and stop options. Other players ignore them and
		// play the whole image.
		start, stop := vlcTimes(t)
		fmt.Fprintf(&sb, "#EXTVLCOPT:start-time=%.3f\n", start.Seconds())
		if stop > 0 {
			fmt.Fprintf(&sb, "#EXTVLCOPT:stop-time=%.3f\n", stop.Seconds())
		}
		fmt.Fprintf(&sb, "%s\n", TrackURL(base, t))
	}
	return sb.String()
}

// vlcTimes returns the start-time and stop-time for VLC to play a part of an
// image, stop 0 meaning to the end of the file.
//
// In a file it can only seek by frames (APE: 1.67 s), VLC is not exact. It
// starts at the first frame that begins at or after start-time, and stops
// only after the frame that holds stop-time and one more. Given the cue's
// times, consecutive parts overlap by up to two seconds: the start of a
// track is heard at the end of the one before, then again. So each boundary
// is moved to the start of the frame that holds it: a part starts on that
// frame, and the part before stops two frames earlier, which makes it end
// exactly there.
func vlcTimes(t domain.Track) (start, stop time.Duration) {
	f := t.SeekUnit
	if f <= 0 {
		return t.Start, t.End
	}
	first := t.Start / f // the frame that holds the start
	if first > 0 {
		// Just before the frame, so that VLC starts on it and not after it.
		start = first*f - 2*time.Millisecond
	}
	if t.End > 0 {
		next := t.End / f // where the next part starts
		stop = t.End
		if next-2 >= first {
			stop = (next-2)*f + f/2
		}
	}
	return start, stop
}

func (a *API) queuePlaylist(w http.ResponseWriter, r *http.Request) {
	writeM3U(w, path.Base(r.URL.Path), baseURL(r), a.queueTracks())
}

func (a *API) queueTracks() []domain.Track {
	var tracks []domain.Track
	for _, rel := range a.b.Releases() {
		if rel.State == domain.StateReady && rel.Queued {
			tracks = append(tracks, rel.Tracks...)
		}
	}
	return tracks
}

func (a *API) getPlayer(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Player == nil {
		writeJSON(w, http.StatusNotFound, errBody("no player: set -player"))
		return
	}
	writeJSON(w, http.StatusOK, a.cfg.Player)
}

// openPlayer writes the queue's playlist, or one release's, to a file and
// opens it in the player. A file, not the playlist's URL: AIMP plays a URL
// as one stream and expands only a file into tracks.
func (a *API) openPlayer(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Player == nil {
		writeJSON(w, http.StatusNotFound, errBody("no player: set -player"))
		return
	}
	// The player is this computer's: a phone's button must not start it.
	if !fromThisMachine(r) {
		writeJSON(w, http.StatusForbidden, errBody("the player is on the computer the program runs on"))
		return
	}
	name, tracks := "queue.m3u", a.queueTracks()
	if hash := r.URL.Query().Get("release"); hash != "" {
		rel, ok := a.b.Release(hash)
		if !ok {
			writeJSON(w, http.StatusNotFound, errBody("release not found"))
			return
		}
		name = rel.InfoHash + ".m3u"
		if tracks, ok = fromTrack(rel.Tracks, r); !ok {
			writeJSON(w, http.StatusNotFound, errBody("no such track in the release"))
			return
		}
	}
	if len(tracks) == 0 {
		writeJSON(w, http.StatusConflict, errBody("nothing to play yet"))
		return
	}
	base := a.cfg.LocalURL
	if base == "" {
		base = baseURL(r)
	}
	file := filepath.Join(a.cfg.PlaylistDir, name)
	if err := os.MkdirAll(a.cfg.PlaylistDir, 0o755); err != nil {
		a.httpError(w, err)
		return
	}
	if err := os.WriteFile(file, []byte(m3u(name, base, tracks)), 0o644); err != nil {
		a.httpError(w, err)
		return
	}
	if err := a.cfg.Player.Open(file); err != nil {
		a.httpError(w, err)
		return
	}
	slog.Info("opened in player", "playlist", file, "tracks", len(tracks))
	writeJSON(w, http.StatusOK, map[string]any{"playlist": file, "tracks": len(tracks)})
}

func (a *API) releasePlaylist(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	hash, ok := strings.CutSuffix(name, ".m3u8")
	if !ok {
		hash, ok = strings.CutSuffix(name, ".m3u")
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	rel, found := a.b.Release(hash)
	if !found {
		http.NotFound(w, r)
		return
	}
	tracks, ok := fromTrack(rel.Tracks, r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	writeM3U(w, name, baseURL(r), tracks)
}

// fromTrack is the tracks of a release from the one a request names on:
// ?file=7, and &n=3 for a part of an album image; all of them without
// file. False if there is no such track.
func fromTrack(tracks []domain.Track, r *http.Request) ([]domain.Track, bool) {
	f := r.URL.Query().Get("file")
	if f == "" {
		return tracks, true
	}
	file, _ := strconv.Atoi(f)
	n, _ := strconv.Atoi(r.URL.Query().Get("n"))
	i := slices.IndexFunc(tracks, func(t domain.Track) bool {
		return t.FileIndex == file && (n == 0 || !t.IsPart() || t.Number == n)
	})
	if i < 0 {
		return nil, false
	}
	return tracks[i:], true
}

// client tells the page whether it is open on the computer the program
// runs on: elsewhere, a phone, its play buttons hand the playlist to the
// device's own player instead of starting this computer's.
func (a *API) client(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"local": fromThisMachine(r)})
}

// fromThisMachine reports whether a request comes from this computer: from
// loopback or from one of its own addresses.
func fromThisMachine(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}

// --- control API ---

type releaseView struct {
	domain.Release
	Playlist string                `json:"playlist"`
	Ratio    float64               `json:"ratio"`   // lifetime uploaded/downloaded
	Verdict  seedpolicy.Verdict    `json:"verdict"` // seeding, ratio_reached, expired
	Stats    *domain.TransferStats `json:"stats,omitempty"`
}

func (a *API) view(r *http.Request, rel domain.Release) releaseView {
	v := releaseView{
		Release:  rel,
		Playlist: PlaylistURL(baseURL(r), rel.InfoHash),
		Ratio:    seedpolicy.Ratio(rel.Seed),
		Verdict:  a.b.Verdict(rel),
	}
	if rel.Tracks == nil {
		v.Tracks = []domain.Track{}
	}
	if st, err := a.b.Stats(rel.InfoHash); err == nil {
		v.Stats = &st
	}
	return v
}

func (a *API) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": a.cfg.Version, "started": a.started})
}

func (a *API) listReleases(w http.ResponseWriter, r *http.Request) {
	var rels []domain.Release
	if q := r.URL.Query().Get("brief"); q == "1" || q == "true" {
		rels = a.b.ReleasesBrief()
	} else {
		rels = a.b.Releases()
	}
	out := make([]releaseView, len(rels))
	for i, rel := range rels {
		out[i] = a.view(r, rel)
	}
	writeTagged(w, r, map[string]any{
		"playlist": baseURL(r) + "/p/queue.m3u",
		"cache":    a.b.Cache(),
		"releases": out,
	})
}

func (a *API) getRelease(w http.ResponseWriter, r *http.Request) {
	rel, ok := a.b.Release(r.PathValue("hash"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errBody("release not found"))
		return
	}
	writeJSON(w, http.StatusOK, a.view(r, rel))
}

func (a *API) deleteRelease(w http.ResponseWriter, r *http.Request) {
	remove := a.b.Remove
	if q := r.URL.Query().Get("purge"); q == "1" || q == "true" {
		remove = a.b.Delete
	}
	if err := remove(r.PathValue("hash")); err != nil {
		a.httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) search(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Search == nil {
		writeJSON(w, http.StatusNotFound, errBody("search is off: -search"))
		return
	}
	q := r.URL.Query()
	lossless := q.Get("lossless") == "1" || q.Get("lossless") == "true"
	ans, err := a.cfg.Search.Search(r.Context(), q.Get("q"), lossless)
	if errors.Is(err, search.ErrEmpty) {
		writeJSON(w, http.StatusBadRequest, errBody("empty query: ?q="))
		return
	}
	if err != nil {
		a.httpError(w, err)
		return
	}
	ans.Results = search.Order(ans.Results, search.Prefer(q.Get("prefer")))
	if ans.Results == nil {
		ans.Results = []search.Result{}
	}
	slog.Info("search", "query", ans.Query, "lossless", lossless, "prefer", q.Get("prefer"), "results", len(ans.Results), "failed", len(ans.Errors))
	writeJSON(w, http.StatusOK, ans)
}

func (a *API) settingsPage(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Settings == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(settingsHTML)
}

func (a *API) getSettings(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Settings == nil {
		writeJSON(w, http.StatusNotFound, errBody("no settings"))
		return
	}
	v, err := a.cfg.Settings.View()
	if err != nil {
		a.httpError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *API) putSettings(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Settings == nil {
		writeJSON(w, http.StatusNotFound, errBody("no settings"))
		return
	}
	var values map[string]string
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&values); err != nil {
		writeJSON(w, http.StatusBadRequest, errBody("want a JSON object of strings: "+err.Error()))
		return
	}
	if err := a.cfg.Settings.Save(values); err != nil {
		settingsError(w, err)
		return
	}
	slog.Info("settings saved", "keys", len(values))
	a.getSettings(w, r)
}

func (a *API) restart(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Settings == nil {
		writeJSON(w, http.StatusNotFound, errBody("no settings"))
		return
	}
	if err := a.cfg.Settings.Restart(); err != nil {
		settingsError(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// maxBackup is the largest backup taken: the .torrent files are kept
// within 64 MB, the rest is a fraction of it.
const maxBackup = 512 << 20

func (a *API) getBackup(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Backup == nil {
		writeJSON(w, http.StatusNotFound, errBody("no backup"))
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+a.cfg.Backup.Name()+`"`)
	w.Header().Set("Cache-Control", "no-store")
	if err := a.cfg.Backup.Write(w); err != nil {
		// The answer is under way: the zip is cut short, the log says why.
		slog.Error("backup", "err", err)
		return
	}
	slog.Info("backup written")
}

func (a *API) putBackup(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Backup == nil {
		writeJSON(w, http.StatusNotFound, errBody("no backup"))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBackup)
	var data []byte
	var err error
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct == "multipart/form-data" {
		f, _, ferr := r.FormFile("file")
		if ferr != nil {
			err = ferr
		} else {
			defer f.Close()
			data, err = io.ReadAll(f)
		}
	} else {
		data, err = io.ReadAll(r.Body)
	}
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		writeJSON(w, http.StatusRequestEntityTooLarge, errBody("the file is over 512 MB"))
		return
	case err != nil:
		writeJSON(w, http.StatusBadRequest, errBody("read the file: "+err.Error()))
		return
	}
	m, err := a.cfg.Backup.Stage(data)
	switch {
	case errors.Is(err, backup.ErrBad):
		writeJSON(w, http.StatusBadRequest, errBody(err.Error()))
		return
	case err != nil:
		slog.Error("backup staged", "err", err)
		writeJSON(w, http.StatusInternalServerError, errBody(err.Error()))
		return
	}
	slog.Info("backup staged", "version", m.Version, "created", m.Created, "files", m.Files)
	writeJSON(w, http.StatusOK, m)
}

func settingsError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrBadSettings) {
		// The message without the sentinel's: the list of what is wrong.
		writeJSON(w, http.StatusBadRequest, errBody(strings.TrimPrefix(err.Error(), ErrBadSettings.Error()+": ")))
		return
	}
	slog.Error("settings", "err", err)
	writeJSON(w, http.StatusInternalServerError, errBody(err.Error()))
}

func (a *API) findArtists(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Library == nil {
		writeJSON(w, http.StatusNotFound, errBody("the library is off: -library"))
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, http.StatusBadRequest, errBody("no query: ?q="))
		return
	}
	as, err := a.cfg.Library.FindArtists(r.Context(), q)
	if err != nil {
		libraryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string][]library.Artist{"artists": as})
}

func (a *API) findSongs(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Library == nil {
		writeJSON(w, http.StatusNotFound, errBody("the library is off: -library"))
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, http.StatusBadRequest, errBody("no query: ?q="))
		return
	}
	ss, err := a.cfg.Library.FindSongs(r.Context(), q)
	if err != nil {
		libraryError(w, err)
		return
	}
	slog.Info("songs", "query", q, "found", len(ss))
	writeJSON(w, http.StatusOK, map[string][]library.Song{"songs": ss})
}

func (a *API) discography(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Library == nil {
		writeJSON(w, http.StatusNotFound, errBody("the library is off: -library"))
		return
	}
	d, err := a.cfg.Library.Discography(r.Context(), r.PathValue("mbid"))
	if err != nil {
		libraryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (a *API) similar(w http.ResponseWriter, r *http.Request) {
	ss, err := a.b.SimilarArtists(r.Context(), r.PathValue("mbid"))
	similarAnswer(a, w, ss, err)
}

// recommendations answers with the artists like the user's, and the
// same in shelves: those like several, then one shelf for each of the
// user's artists.
func (a *API) recommendations(w http.ResponseWriter, r *http.Request) {
	ss, err := a.b.Recommendations(r.Context())
	if err != nil {
		similarAnswer(a, w, ss, err)
		return
	}
	shelves := library.Shelves(ss)
	if shelves == nil {
		shelves = []library.Shelf{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"artists": ss, "shelves": shelves})
}

// picture serves an artist's picture on Deezer, by its ID there. Pictures
// rarely change: the browser may keep them a week.
func (a *API) picture(w http.ResponseWriter, r *http.Request) {
	lib, ok := a.cfg.Library.(interface {
		ArtistPicture(ctx context.Context, id int) ([]byte, error)
	})
	id, err := strconv.Atoi(r.PathValue("id"))
	if !ok || err != nil {
		writeJSON(w, http.StatusNotFound, errBody("no such picture"))
		return
	}
	b, err := lib.ArtistPicture(r.Context(), id)
	if err != nil {
		if errors.Is(err, library.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, errBody("no such picture"))
			return
		}
		libraryError(w, err)
		return
	}
	if !writeImage(w, b) {
		slog.Warn("artist picture is no image", "id", id)
		writeJSON(w, http.StatusNotFound, errBody("no such picture"))
	}
}

// writeImage serves a picture that came from another site, if it is one:
// a page from there must never run as one of ours. It tells whether it
// was.
func writeImage(w http.ResponseWriter, b []byte) bool {
	ct := http.DetectContentType(b)
	if !strings.HasPrefix(ct, "image/") {
		return false
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "max-age=604800")
	w.Write(b) //nolint:gosec // an image, by its bytes and its type: see above
	return true
}

func similarAnswer(a *API, w http.ResponseWriter, ss []library.Similar, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrDisabled):
		a.httpError(w, err)
	case err != nil:
		libraryError(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string][]library.Similar{"artists": ss})
	}
}

func (a *API) genres(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Library == nil {
		writeJSON(w, http.StatusNotFound, errBody("the library is off: -library"))
		return
	}
	gs, err := a.cfg.Library.Genres(r.Context())
	if err != nil {
		libraryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string][]string{"genres": gs})
}

func (a *API) genreArtists(w http.ResponseWriter, r *http.Request) {
	byGenre(a, w, r, func(g Library, genres []string, offset int) (any, error) {
		return g.ArtistsOf(r.Context(), genres, offset)
	})
}

func (a *API) genreCompilations(w http.ResponseWriter, r *http.Request) {
	byGenre(a, w, r, func(g Library, genres []string, offset int) (any, error) {
		return g.CompilationsOf(r.Context(), genres, offset)
	})
}

// byGenre answers a page of what find finds for ?genre=…&genre=…&offset=.
func byGenre(a *API, w http.ResponseWriter, r *http.Request, find func(g Library, genres []string, offset int) (any, error)) {
	if a.cfg.Library == nil {
		writeJSON(w, http.StatusNotFound, errBody("the library is off: -library"))
		return
	}
	q := r.URL.Query()
	offset := 0
	if s := q.Get("offset"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, errBody("offset: "+s))
			return
		}
		offset = n
	}
	page, err := find(a.cfg.Library, q["genre"], offset)
	if err != nil {
		libraryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// libraryError answers a failure of the music library: the request's fault,
// or the service's.
func libraryError(w http.ResponseWriter, err error) {
	if errors.Is(err, library.ErrNoGenre) {
		writeJSON(w, http.StatusBadRequest, errBody("no genre: ?genre="))
		return
	}
	if errors.Is(err, library.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, errBody("MusicBrainz knows no such thing"))
		return
	}
	slog.Warn("library failed", "err", err)
	writeJSON(w, http.StatusBadGateway, errBody(err.Error()))
}

func (a *API) lyrics(w http.ResponseWriter, r *http.Request) {
	file, err := strconv.Atoi(r.PathValue("file"))
	n := 0
	if s := r.URL.Query().Get("n"); s != "" && err == nil {
		n, err = strconv.Atoi(s)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errBody("bad file index or track number"))
		return
	}
	l, err := a.b.Lyrics(r.Context(), r.PathValue("hash"), file, n)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrDisabled) {
			a.httpError(w, err)
			return
		}
		libraryError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "max-age=3600")
	writeJSON(w, http.StatusOK, l)
}

func (a *API) playing(w http.ResponseWriter, r *http.Request) {
	p, ok := a.b.Playing()
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// cover serves an album's cover. Covers do not change, so the browser may
// keep them.
func (a *API) cover(w http.ResponseWriter, r *http.Request) {
	b, err := a.b.Cover(r.Context(), r.PathValue("mbid"))
	if err != nil {
		a.httpError(w, err)
		return
	}
	if !writeImage(w, b) {
		slog.Warn("cover is no image", "mbid", r.PathValue("mbid"))
		a.httpError(w, domain.ErrNotFound)
	}
}

// saveRelease marks a release to be saved (POST) or takes the mark off
// (DELETE), and returns it.
func (a *API) saveRelease(w http.ResponseWriter, r *http.Request) {
	hash := r.PathValue("hash")
	save := a.b.Save
	if r.Method == http.MethodDelete {
		save = a.b.Unsave
	}
	if err := save(hash); err != nil {
		a.httpError(w, err)
		return
	}
	a.getRelease(w, r)
}

const maxTorrentSize = 16 << 20

func (a *API) addRelease(w http.ResponseWriter, r *http.Request) {
	src, err := readSource(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errBody(err.Error()))
		return
	}
	wait := a.cfg.AddWait
	if q := r.URL.Query().Get("wait"); q != "" {
		if d, err := time.ParseDuration(q); err == nil && d >= 0 {
			wait = d
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()

	rel, err := a.b.Add(ctx, src)
	if err != nil {
		if errors.Is(err, domain.ErrBadSource) {
			writeJSON(w, http.StatusBadRequest, errBody(err.Error()))
			return
		}
		a.httpError(w, err)
		return
	}
	status := http.StatusCreated
	if rel.State == domain.StateMetadata {
		status = http.StatusAccepted
	}
	writeJSON(w, status, a.view(r, rel))
}

func readSource(r *http.Request) (domain.Source, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxTorrentSize+1))
	if err != nil {
		return domain.Source{}, err
	}
	if len(body) > maxTorrentSize {
		return domain.Source{}, errors.New("body too large")
	}
	ct := r.Header.Get("Content-Type")
	switch {
	case strings.HasPrefix(ct, "application/x-bittorrent"):
		return domain.TorrentSource(body)
	case strings.HasPrefix(ct, "application/json"):
		var req struct {
			Magnet string `json:"magnet"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			return domain.Source{}, fmt.Errorf("bad json: %w", err)
		}
		return domain.MagnetSource(req.Magnet)
	default:
		if src, err := domain.MagnetSource(string(body)); err == nil {
			return src, nil
		}
		return domain.TorrentSource(body)
	}
}

// --- helpers ---

func (a *API) httpError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errBody(err.Error()))
	case errors.Is(err, domain.ErrNotReady), errors.Is(err, domain.ErrExists):
		writeJSON(w, http.StatusConflict, errBody(err.Error()))
	case errors.Is(err, domain.ErrBadName):
		writeJSON(w, http.StatusBadRequest, errBody(err.Error()))
	case errors.Is(err, domain.ErrDisabled):
		writeJSON(w, http.StatusNotImplemented, errBody(err.Error()))
	case errors.Is(err, domain.ErrUnsupported):
		slog.Warn("unsupported", "err", err)
		writeJSON(w, http.StatusUnsupportedMediaType, errBody(err.Error()))
	default:
		slog.Error("request failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, errBody(err.Error()))
	}
}

func errBody(msg string) map[string]string { return map[string]string{"error": msg} }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // the client may be gone; nothing to tell it
}

// writeTagged answers a GET that is polled: with an ETag of the body, and
// with 304 and no body when the client has that one already. The browser
// does the asking by itself, so the page gets the same answer either way
// and the bytes go over the wire only when they changed.
func writeTagged(w http.ResponseWriter, r *http.Request, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody(err.Error()))
		return
	}
	sum := sha1.Sum(buf.Bytes())
	tag := `"` + hex.EncodeToString(sum[:]) + `"`
	w.Header().Set("ETag", tag)
	w.Header().Set("Cache-Control", "no-cache")
	if r.Header.Get("If-None-Match") == tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	w.Write(buf.Bytes())
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(p []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(p)
	s.bytes += int64(n)
	return n, err
}

func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		slog.Debug("http", "method", r.Method, "path", r.URL.Path, "range", r.Header.Get("Range"),
			"status", sw.status, "bytes", sw.bytes, "dur", time.Since(start).Round(time.Millisecond))
	})
}
