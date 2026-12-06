# Architecture

How the system is built and why. Sections 1–2.5 started as a design; where it was done differently,
this is stated at the start of the section. State as of v0.50. How to add code — `CONTRIBUTING_en.md`.

## 1. The main decision: the "URL per track + M3U" model, not "one endless stream"

The first prototype served a single `/stream` into which files were concatenated. The model is different:

```
Player (foobar2000 / AIMP / VLC)
   │  GET /p/<queue>.m3u                  ← playlist: list of track URLs, titles, durations
   │  GET /t/<infohash>/<idx>  Range: …   ← the player fetches tracks and seeks by itself
   ▼
Daemon (Go, one binary)
   ├─ HTTP: http.ServeContent over torrent.Reader  → Range/seek out of the box
   ├─ Scheduler: piece priorities for the read position and the queue
   ├─ SeedPolicy: ratio, timeouts, what may be deleted
   ├─ Store: queue, ratio, saved items, import (JSON files)
   └─ anacrolix/torrent: DHT, trackers, peers, hash check, disk
```

Why this and not "radio":

| | One stream `/stream` | URL per track + M3U8 |
|---|---|---|
| Seeking | no | `Range`, like a local file |
| Switching tracks | only "next", on the server side | the player, forward and back, on click |
| FLAC headers | a second `fLaC` in the middle of the stream, decoder behaviour not guaranteed | every file whole, bit-for-bit |
| Duration, gapless, ReplayGain | the player does not know | the player reads STREAMINFO/tags itself, as from disk |
| Several listeners | one | any number, one reader per connection |
| What to write | our own streamer | `http.ServeContent` from the standard library |

Torrent video streamers are built the same way: HTTP with
Range over a prioritizing reader, a playlist to move between files. For music it fits even
better, because the files are small.

A "radio" mode (a continuous stream, Icecast-like) is a possible v2 addition on top of the same
base, via an Ogg container with chained streams, where changing the header is legal. Not done.

## 2. Components

```
cmd/tas/                    entry point: serve / add / version, tray icon and window, settings and restart
internal/
  domain/                   Source, Release, Track, Album, SavedTrack, Playlist, errors
  engine/                   the only package importing anacrolix
    enginetest/             in-process seeder for tests (localhost, no DHT)
  meta/                     audio by extension, names and order from paths, FLAC tags and duration
  cue/                      CUE sheets of images
  flacsplit/                a track from a FLAC image without decoding: own header, frames of the image
  ape/                      Monkey's Audio decoder (FFmpeg port, LGPL-2.1+)
  flacenc/                  FLAC encoder: a song from an APE image is stored as FLAC
  flactag/                  tags, cover, lyrics into a FLAC copy; audio frames as is
  scheduler/                queue + what is open → priorities of files and their edges
  seedpolicy/               pure ratio/timeout logic, choosing cache victims
  store/                    state.json, saved.json, imports.json, torrents/<infohash>.torrent
  backup/                   backup: zip of these files and the directory, put in place at startup
  catalog/                  releases/<NN>.jsonl: library of found and added torrents
  library/                  MusicBrainz, Cover Art Archive, ListenBrainz, Deezer, LRCLIB; disk cache
  search/                   torrent search across indexes, merging by info hash; indexes — Register
  playlistimport/           song lists from export files, CSV, M3U, lines; links — RegisterLink
  player/                   find foobar2000, AIMP, VLC and hand them the playlist file
  server/                   Service: queue, engine, accounting, eviction, saved items, import,
                            recommendations
  httpapi/                  tracks (Range), M3U playlists, REST, UI pages and splash (go:embed)
  version/                  release number from CHANGELOG, build id from git
tools/                      commits, wordcheck, licenses: checks for make and hooks
```

Dependency direction: `httpapi` → `domain`, `library`, `playlistimport` and the `Backend`
interface (plus the optional `Playlists`, `Importer`, which it gets by type assertion,
and parts of `Config`: search, library, settings, backup; a part is missing — the route answers 404 or
501); `scheduler` → `domain` and an interface with a single method `SetPriority`; `server` assembles
`engine`, `scheduler`, `meta`, `store`, `catalog`, `library`, `search`, image and tag parsing;
`engine` → `domain` + anacrolix; `seedpolicy` and `store` → only `domain`. Search indexes are
`search/sources.go`. Pages for import by link live in `*_local.go` files, which are not in the
public tree: without them import by link is off.

### 2.1 Engine (anacrolix/torrent adapter)

A thin wrapper hiding the library from the rest of the code. Library features used
(checked against `v1.62.0`):

- `Client.AddMagnet / AddTorrent / AddTorrentFromFile`, `<-t.GotInfo()`.
- `File.SetPriority(PiecePriorityNone|Normal|High|Now)` — instead of `DownloadAll()`. By default
  all files are `None`, that is, nothing downloads until the scheduler asks.
- `File.NewReader()` → `Reader` (`io.ReadSeekCloser` + `SetReadahead(int64)` +
  `ReadContext`). Reading from a position raises the priority of the needed pieces by itself (`Now`, `Readahead`);
  `Seek` moves the focus. A plain `Read` waits for data with no deadline, so the engine exposes a
  wrapper where every read goes through `ReadContext` with the HTTP request context: the player
  disconnected — reading stopped.
- **Bug in v1.58.1:** the file reader does not trim the buffer to the rest of the file. If the next file of the torrent
  is already downloaded, the last read picks up its bytes, and someone else's beginning ends up in the tail of the track.
  The engine wrapper trims the read to the file length; covered by a test. In v1.62.0 the library trims
  by itself; we do not remove the trimming in the wrapper.
- **Bug in v1.62.0:** requests to a peer are recalculated when a piece becomes needed, but not when a
  verified piece frees a slot among pieces in progress (there are few of them, see `Narrow`). If
  the last block arrived while all pieces in progress were waiting for the hash check, the single seed sends
  nothing more, and the download stalls. The engine subscribes to piece state changes: if within
  300 ms after the last verified piece not a single byte arrived, the peers recalculate requests
  (`DisallowDataUpload` + `AllowDataUpload` — the only public calls that
  do this). Caught by `TestAddPlayListened` on a single core.
- **We do not use `SetResponsive()`.** It serves pieces before the hash check, and the goal is
  bit-for-bit bytes. The cost: the first byte waits for the whole piece to be verified; with 256 KB–4 MB pieces this is fractions
  of a second on a live swarm.
- `Torrent.Stats()` → `ConnStats`: `BytesWrittenData` (uploaded) and `BytesReadUsefulData`
  (useful downloaded). The basis of ratio.
- `Torrent.DisallowDataDownload()` / `AllowDataUpload()` — "seed only".
- `ClientConfig`: `UploadRateLimiter`/`DownloadRateLimiter` (`*rate.Limiter` from `x/time/rate`),
  `NoDHT`, `DisablePEX`, `Seed: true`, `PeerID`/`ExtendedHandshakeClientVersion` (client name),
  `DefaultStorage` (file storage in `DataDir`), `ListenPort`.
- The library respects the torrent's `private` flag by itself (does not announce to DHT/PEX).

One `Client` per process, many `Torrent`s. The client lives for the whole lifetime of the daemon.

### 2.2 HTTP: serving a track

```go
// GET /t/{infohash}/{file}/{name}   — name is cosmetic: the player sees the file name and extension
rc, track, err := backend.OpenTrack(req.Context(), hash, file)  // reader with 4 MB readahead
defer rc.Close()
w.Header().Set("Content-Type", track.MIME)   // explicitly, otherwise ServeContent reads the start to sniff
http.ServeContent(w, req, "", time.Time{}, rc)
```

`http.ServeContent` parses `Range` by itself, sets `Content-Length`, `206 Partial Content`,
`Accept-Ranges`. The player opens the track, reads the header (the first kilobytes), seeks —
every move shifts the download priority. Nothing from the PoC "wait for 1 MB" logic is needed.

`HEAD` answers from metadata (the length is known from the torrent) and does not open a reader, so it does not
make the track current for the scheduler. `GET` with `Range` opens a reader and does.

### 2.3 Playlist

`GET /p/queue.m3u` — the whole queue; `GET /p/r/{infohash}.m3u` — one release. We serve `.m3u` in
UTF-8 with a BOM. `.m3u8` answers too, but we do not hand it out: AIMP (the `bass_hls` plugin) and ffmpeg
treat `.m3u8` as an HLS stream and play the whole playlist as one endless track without seeking.
Found in v0.1.0 in AIMP 5. The BOM is needed because without it AIMP reads `.m3u` as ANSI and breaks
Cyrillic in titles. The host address in the links is taken from the request, so a playlist opened by
an IP from the local network links to the same IP.

```
#EXTM3U
#EXTINF:-1,Iron Lantern - Harbour at Low Tide
http://127.0.0.1:8080/t/<infohash>/0/01%20-%20Harbour%20at%20Low%20Tide.flac
```

The duration comes from the FLAC STREAMINFO (total samples / sample rate) — this needs the first
bytes of the file, that is, the first piece; until it is there — `-1`, the player shows the duration when it opens the track.
Names come from tags, otherwise from the file name (`NN - Title`). For AIMP/foobar2000 the encoding is UTF-8,
`Content-Type: audio/x-mpegurl`.

### 2.4 Scheduler (priorities)

Inputs: read positions of open readers (anacrolix handles them by itself), the queue, settings.
Output: file priorities.

| What | File priority | Why |
|---|---|---|
| The track with an open reader and all previously opened ones | the reader itself sets `Now`/`Readahead` at the position; the file gets `Normal`, the edges `High` | playing now; opened ones are completed for seeding |
| The next N tracks in the queue (N=2) | `High` for the file edges, `Normal` for the rest | the player opens them in minutes, by then the header and tags must be there |
| The other tracks of the selected release | `Normal` in the "download album" mode, `None` in "only what is listened to" | user setting |
| Non-audio (cover, cue, log, txt) | `None`, cover — `Normal` (small, the UI needs it) | |
| A release in "save" mode | everything `Normal` | |

"File edges" — the first K pieces (K=4) and the last piece, via `Torrent.Piece(i).SetPriority`.
The last piece is needed because before playback players read the end of the file looking for
APE/ID3v1 tags (measured on ffmpeg: the first request after the header goes to the last kilobytes).
A piece on the boundary of two files is shared, so the engine remembers edge requests per file and
gives the piece the maximum of the requests covering it; otherwise removing the priority from one file
would erase the neighbour's edge.

Measurements on a live swarm (1–2 peers):

| Action | Time |
|---|---|
| Next track from the preload window: open, read tags, decode 5 s | 0.11 s |
| Cold track outside the window: open and decode 5 s | 1.8 s |
| First track right after start, swarm not warmed up | 5.3 s |
| Cold ffmpeg seek to the middle of a track | 6–20 s |

The last row is a consequence of how ffmpeg seeks in FLAC: the tail, then bisection,
14 Range requests, each into a cold piece. foobar2000 and AIMP seek by the SEEKTABLE from the
header, that is, in one jump.

The tail of the current track is fetched by the same reader: `SetReadahead` is large, plus after
playback ends it stays `Normal` — the file is needed for ratio anyway.

#### 2.4.1 Player first: the queue of requests to peers (v0.20.2)

anacrolix never cancels a request sent to a peer, even if the piece is no longer needed, and the peer
serves its queue in order. By default up to 64 MB of pieces are "in progress" (MaxUnverifiedBytes),
spread over the queues of all peers. The piece the player waits for arrives after all of that:
on a 300 KB/s swarm — after 25 s, while AIMP gives up after 5. Besides, some requests of a piece sit
with slow peers, and a fast peer takes them over only when it has nothing else to ask for.

- **Two pieces in progress** (`Engine.Narrow`): limit = 2 pieces of the torrent that is playing or
  was added last. A fast peer quickly picks its requests and takes over others' —
  the piece arrives at the speed of the swarm. One piece is too few: peers sit idle while it is being verified.
  The limit is shared by the client, anacrolix reads it without a lock from our config — it changes
  only when the torrent changes.
- **Focus** (`Scheduler.Focus`, `server/focus.go`): while the playing track is not on disk, only
  its file is needed; the following ones, previously opened ones, other torrents — None. Then — the starts of
  the following tracks. Background reads (headers, `.cue`, cutting other images) wait for both:
  a reader has a higher priority than any file.
- **Response headers right away** (`earlyHeaders`): the status and length go out before the first bytes —
  a player that waits for the server's response for a limited time gets it at once.
- Cancelling all requests (`DisallowDataDownload`+`AllowDataDownload`) was tried — worse:
  the player's requests go too, and a chunk cannot be requested again until the peer confirms the cancel.
- The `TestStreamSlowSwarm` bench (`TAS_STREAM_BENCH=1`): three seeds at 240/40/20 KB/s, 2 MB pieces,
  a player following AIMP's rules (5 s without data — reconnect, 5 more — next track).

### 2.5 SeedPolicy and cache ("seed as much as you downloaded")

> Done in v0.2.0 like this: a verdict by ratio, time since adding and time without uploads
> (`seedpolicy.Policy`); `Housekeep` every 30 s moves the session counters into `Release.Seed`,
> evicts and saves. Release files — `<data>/<infohash>/<name>`, deletion — one folder.
> The saved-items folder (`saved`) does not count toward the limit (§2.8). When the cache is full, torrents
> that were never played go first (taken for individual songs, v0.35), then
> paid-back and expired ones, least recently listened first; the queue is not touched. Below is
> the original design.

A pure function over data, no network:

```
SeedStats{Downloaded, Uploaded int64; AddedAt, LastLeecherAt time.Time; Complete bool}
Policy{TargetRatio float64; MaxSeedTime time.Duration; IdleNoLeechers time.Duration}

Verdict(stats, policy, now) =
  Uploaded >= Downloaded*TargetRatio            → RatioReached   (may be deleted by LRU)
  now - AddedAt > MaxSeedTime                   → Expired        (may be deleted, log "ratio not reached")
  now - LastLeecherAt > IdleNoLeechers          → Expired
  otherwise                                      → Seeding        (do not touch)
```

anacrolix's `Stats()` statistics reset on restart → `store` periodically (every
10–30 s) and on shutdown saves the accumulated values, on startup restores the base and adds
the session delta to it. Ratio is counted over useful data.

Storage keeps two roots: `cache/` (with a limit) and `saved/` (without). Eviction — when the
limit is exceeded or on a timer: candidates = releases with the verdict `RatioReached | Expired`, sorted by
last listen, deleted whole (`Torrent.Drop()` + files). If there are no candidates, but
space is needed for a new one — behaviour by setting (open question): refuse to add or delete
the oldest `Seeding`.

Partial torrents: the selected files are downloaded, the rest `None` — we seed the pieces we have, this is a
regular partial seed. Ratio is counted over what was actually downloaded.

#### 2.5.1 Unloading from the torrent client (v0.52.0)

A torrent in anacrolix/torrent costs about 4 MB of memory, whether it moves or not: the piece map (about
250 bytes per piece), a place in the shared request queue, tracker announces (about 13 goroutines) and DHT announces,
connections. A library of about 300 torrents held 1.2 GB and 15 thousand goroutines. So a torrent
stays in the client only while it is needed there; the rest "rest" (`engine.Rest`).

A resting torrent is its `.torrent`, which pieces are on disk, and the file priority plans. From
these the engine answers without the client: files, status, `Have`, `Head` (read from disk),
`HeadsMissing`. Upload and download counters continue through the rest. A torrent is brought back into the client
(`wake`) by whatever needs the swarm: a reader (`Open`, `ReadHead`) or a plan that
asks for a missing piece. After returning, the plans are applied again, data is not
re-verified: piece state is taken from piece completion.

The rule (`server/rest.go`, in `Housekeep`): a torrent that is not being saved and has not been read for 10 minutes
rests if:

- it has nothing to download and the upload is paid back (verdict of §2.5 — `RatioReached` or `Expired`): until
  the first access;
- it is stuck: there is something to download or the upload is not paid back, but not a single byte has moved for 15 minutes.
  Then it is woken after a random delay that grows with each stall (7.5–15 minutes,
  then doubling, up to 4 hours). It moved — the count starts over. This is how a regular torrent client lets
  other downloads go ahead instead of a stuck one.

Readers of a stuck torrent wait for data that is not there (headers wait up to 30 minutes), so
it is sent to rest even with open readers: their read ends with `ErrRested`, and reading
headers and cue sheets of this torrent stops there and does not wake it again. The headers
are found later by `ScanHeads`.

At startup, torrents with paid-back upload and a saved `.torrent` are added as
resting right away (`AddResting`): the client does not build piece maps for them at all.

### 2.6 Store

Everything is JSON files in the data folder, written whole with atomic replacement: records number in the hundreds, not
millions, and a file can be read by eye. SQLite was not needed.

| File | What |
|---|---|
| `state.json` | torrents in queue order: marks, time of adding and of listening, seeding counters |
| `torrents/<infohash>.torrent` | metadata, so as not to wait for DHT after a restart; they stay even after the torrent is evicted (up to 64 MB in total, old ones go first) |
| `saved.json` | saved songs (where from, where copied to) and playlists of them |
| `imports.json` | import tasks: running ones continue after a restart, of finished ones — the result |
| `releases/<NN>.jsonl` | the torrent library (`catalog`): up to 256 files of JSON lines, not held in memory |
| `library/` | cache of external library responses |
| `playlists/` | `.m3u` files that «В плеер» (To player) hands to the player |
| `tas.log` | startup log, everything down to debug; overwritten at startup |
| `crash.log` | panics and fatal runtime errors (`debug.SetCrashOutput`), appended |
| `ui/` | browser profile for the app window |
| `restore/`, `replaced-<time>/` | an uploaded backup before startup; what it replaced |

`settings.json` is not in the data folder but next to the program: it may contain the data folder itself.

Release tracks are not stored: they are rebuilt from the file list and headers at startup.

The backup (`backup`) is a zip of `state.json`, `saved.json`, `imports.json`, `torrents/`,
`releases/` and `manifest.json` with the format number. An uploaded one is unpacked into `restore/` and
put in place at the next startup, before the engine; what it replaced goes to `replaced-<time>/`.
Saved songs without a file are then saved again from their torrents.

### 2.7 Player (integration with the player)

`player.Resolve` finds the player by the `-player` setting (`auto`: foobar2000, AIMP, VLC — the first
one from the Windows `App Paths` registry and standard folders, or a path to an `.exe`). «В плеер» (To player) writes
a playlist to `<data>/playlists/*.m3u` and hands the file to the player: AIMP — `AIMP.exe /ADD_PLAY <file>`,
the others — as an argument. A file, not a URL: AIMP plays a playlist by URL as one radio stream,
only the first track. beefweb and the players' Remote APIs were not needed: the cli is enough.

### 2.8 Saved items and playlists

"+" on a track copies one song into the saved-items folder: `<Genre>/<Artist>/<Year> - <Album>/`,
with missing tags, cover and lyrics (`flactag`, FLAC only; the rip's own tags take precedence),
`.lrc` and `cover.jpg` next to it. A song from a FLAC image is cut out without decoding (`flacsplit`),
from an APE image — decoded (`ape`) and encoded as FLAC (`flacenc`), sound bit-for-bit.
The song's torrent is not evicted while the song is being copied; afterwards it is seeded by the common rules.

Playlists are lists of saved song IDs in `saved.json` and `.m3u8` files in the saved-items folder with
relative paths: they open in any player without the daemon. «Скачанные треки» (Downloaded tracks)
(`Downloaded_tracks.m3u8`) — all saved songs; deleting from there deletes the file.

### 2.9 External libraries, search and recommendations

`library` queries services without keys or accounts: MusicBrainz — the torrent's albums by folders
(year, type, genres, tracks), discographies, songs, genres; Cover Art Archive — covers;
ListenBrainz and Deezer — popularity and similar artists; LRCLIB — lyrics. MusicBrainz — no
more often than one request per second. Responses are cached in `<data>/library/` (the lifetime depends on the kind of request):
the services periodically answer 503.

`search` queries the connected indexes in parallel and merges the answers by info hash; the torrent's
quality (format, bit depth, rip log) — from the name and the file list. An index that answered 429
is skipped for 10 minutes. Every torrent found goes into the torrent library (`catalog`).

Recommendations: up to 16 of the user's artists, taken in turn from torrents (recently listened
first) and from playlist songs (those with more songs first) → similar to each one →
similar to several first; the user's own artists are dropped. Cache — 30 minutes for
the same set.

### 2.10 Playlist import

`playlistimport` turns a file (a streaming service data export, CSV, M3U, lines) into
a list of "artist — song". An import task runs in the background, one at a time (libraries and indexes
are shared). On an artist's first song — all of their songs in the list: the album of each (MusicBrainz/
Deezer), the one common to most first; with two albums or more — first up to three of the artist's discographies
at once, the one with more of their songs stays, out of turn. Then each song in
list order:

1. The torrent library: there is a torrent with this song — we take it.
2. Otherwise MusicBrainz/Deezer: the song's albums → torrent search by albums, then by artist
   (discographies). Torrents of one album are tried in parallel, metadata is waited for up to 90 s.
3. In the torrent — a track with the same title and the version the song names: live,
   acoustic, remix, demo are rejected by the track title, album, folder and album type in
   MusicBrainz, if the song itself does not have them.
4. The found track is saved (§2.8) into the playlist; a torrent taken for the song leaves the
   queue.

A song the library does not know is still searched for in the indexes: by the album from the file,
then by the artist. At the end of the task, the not-found ones — once more, only locally (saved items,
cache, torrent library). A torrent that became ready (added by hand, by another import, after
a restart) is matched against the not-found songs of finished tasks: matching ones go into the playlist.
Songs not found for a transient reason (no metadata, timeout, search error) are put back into the same
task by the cleanup a day later, up to 7 times. In a torrent, the track from the album in the list is taken
first (comparison by words, without years and numbers).

«Найти другой релиз» (Find another release) is the same task for one song: a studio version, not a compilation, not from the same
torrent; the found one takes the place of the old one.

### 2.11 Startup

The HTTP listener opens first (an address in use is the most common error), immediately serves
the splash screen, and the window opens on it. Then the engine, restoring torrents (hundreds — up to
tens of seconds, one at a time), saved items and imports; after that the handler is swapped for the
API, and the splash screen reloads the page. `/api/health` during loading answers
`loading: true`, so that a second launch finds the first one and only shows its window.

For Windows the program is built without its own console (`-H windowsgui`); launched with a command
from a terminal, it writes to that terminal's console. Without arguments — an icon in the notification area
(menu «Открыть» (Open), «Открыть в браузере» (Open in browser), «Выход» (Exit)) and a window — Edge or Chrome with `--app` and its own profile in `<data>/ui/`. A repeated launch finds the window
by the profile and brings it to the front. `tas serve` — no icon and no window, log to the console. On Linux
and macOS without arguments — `serve` and the page in the browser.

«Перезапустить» (Restart) in the settings ends one run of the daemon and starts the next one in the same
process, with the settings re-read; if the new one does not come up, it starts with the previous ones,
and the reason is shown on the page.

### 2.12 Interface

Pages are standalone HTML files in `internal/httpapi` (main, «Загрузки» (Downloads), «Импорт» (Import),
«Настройки» (Settings), «Диагностика» (Diagnostics), splash), embedded via `go:embed`; no frontend build and no
third-party libraries. A page gets its state by polling: every 3 s
`/api/releases?brief=1` (without tracks; a torrent has `rev`, which grows when they change — then
it is requested in full), with `ETag` and 304. There are no push events. The theme is light or dark following
the system.

## 3. Data flows: the "pasted a magnet" scenario

1. UI → `POST /api/releases {source}`; Engine `AddMagnet`, we wait for `GotInfo` (the UI polls
   `/api/releases?brief=1`, with `ETag` and 304).
2. Meta: we pick the audio files, sort them, create `Track`s with names from the file names.
3. Scheduler: `High` for the head of the first track (and the head of the second), the rest by setting.
4. Store: we save the release, the tracks, the queue.
5. Player: «В плеер» (To player) — the playlist file to the player (§2.7).
6. The player opens `/t/…/0` with `Range: 0-`; the reader gives the header → the player shows the duration
   and starts playing as soon as `ServeContent` serves the first bytes.
7. Meta (in the background): once the first pieces are there, we parse STREAMINFO and tags, update durations and
   titles; the M3U8 is already accurate on the next request. No need to push the update to the player:
   the player reads the file's tags itself when opening it.
8. Along the way: Stats → SeedStats every 10–30 s; after the end of the queue the release stays in `Seeding` until
   the verdict.

## 4. Configuration

Settings are `tas serve` flags, `TAS_*` variables (and `.env` in the current folder or next to
the program), `settings.json` next to the program (written by the «Настройки» (Settings) page). A flag beats
a variable, a variable beats the file, the file beats the default; where each value came from is
shown on the page and in the log. «Перезапустить» (Restart) brings the daemon up again in the same process;
if it does not come up with the new settings, it starts with the previous ones. The list — `tas serve -h` and
README.

## 5. Build and distribution

- Go 1.27, `CGO_ENABLED=0`, one binary for windows/amd64, linux/amd64, darwin/arm64 and
  darwin/amd64. The linker signs the arm64 binary by itself (ad hoc), without that macOS does not
  run it; there is no Apple developer signature and no notarization. UI pages are
  HTML files in `internal/httpapi`, embedded via `embed`, no frontend build.
- `make release`: commit and CHANGELOG checks, `gofmt`/`vet`, tests, the public tree without
  gitignored files (`make check-public`), the `vX.Y.Z` tag, build and archives with licenses in `dist/`.
- There is no installer and no Docker: the program is a folder, `tas.exe` and data next to it. The archive has
  `QUICKSTART.md`, `FEATURES.md`, `CHANGELOG.md` and the license texts; the first three are shown by the
  «О программе» (About) window.

## 6. Levels of integration with the player (why exactly this way)

| Level | What we do | What the user gets | Cost |
|---|---|---|---|
| 0 | M3U8 + Range HTTP | Works in any player, pasted a URL — it plays | Core of v1, mandatory |
| 1 | Player's cli/REST | Pasted a magnet into our UI — it plays in their foobar/AIMP with their DSP | A couple hundred lines, v1 |
| 2 | Native `foo_input_torrent` / AIMP input plugin | `magnet:` opens right in the player, progress in the player's status bar | C++ + player SDK, a separate build per player, MSVC in CI. v3 or never |

The key idea: **the player's DSP plugins work at any level**, because the player decodes and
processes, we are only the source of bytes. So level 2 gives nothing for the sound, only
convenience of opening a link — and that is cheaper to get by registering the `magnet:` protocol to the daemon in
Windows (one registry entry from the installer).
