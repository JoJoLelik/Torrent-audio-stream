# Torrent Audio Stream — HTTP API

What the daemon serves over HTTP: tracks, playlists, control, diagnostics. This describes what
is in the code. Routes — `internal/httpapi/httpapi.go`.

## General

- Address — `-listen`, default `http://127.0.0.1:8080`. No authorization: the daemon listens
  only on localhost. Exposing it to a network = giving control to everyone on that network.
- Control (`/api/...`) responds with JSON in UTF-8 without indentation. An error is `{"error": "text"}`
  with a code:

  | Code | When |
  |---|---|
  | 400 | bad source (neither magnet nor .torrent), broken JSON, non-numeric index in the URL |
  | 404 | no such release or track; no player (`/api/player`) |
  | 409 | release still without metadata or broken; the player has nothing to play |
  | 415 | the image piece cannot be cut (FLAC with variable block size, etc.) |
  | 501 | disabled by a setting: «Скачать» (Download) or a song into a playlist with an empty `-saved-dir` |
  | 500 | everything else, details in the log |

  `/t/` and `/c/` respond to 400 with text, not JSON: these are URLs for a player, not for programs.
- `{hash}` — the release info hash, 40 lowercase hex characters, as in the `infohash` field.
- Durations (`start`, `end`, `duration` of a track) are in **nanoseconds** (Go `time.Duration`):
  `342480000000` = 5:42.48. Times (`added_at`, …) — RFC 3339 with a time zone.
- Fields with `omitempty` disappear when empty: `error`, `played_at`, `save`, `saved_to`,
  `save_error`, and for a track `disc`, `number`, `artist`, `album`, `start`, `end`, `duration`.

## Tracks

Track links are taken from playlists or built from track fields; there is no need to build them
by hand. The file name at the end of the URL affects nothing: it is for the player, which picks
a decoder by extension and shows the name.

### `GET /t/{hash}/{file}[/{name}]` — a file from the torrent

`{file}` — the track's `file` field, the file index in the torrent, never changes. Serves the file
as is, bit for bit. `Range` is supported (206, `Content-Range`), `HEAD` responds with size and type
without touching the swarm. Until the piece is downloaded, the response waits for it; closing the
connection cancels the wait.

```
$ curl -I http://127.0.0.1:8080/t/0a1b2c3d…4567/112/x.flac
HTTP/1.1 200 OK
Accept-Ranges: bytes
Content-Length: 38215904
Content-Type: audio/flac
```

Pieces of an APE/WavPack image are served the same way: the URL of every track of the image is the
same whole file, only the name at the end differs. Where to cut is told to the player by the playlist (see below).

### `GET /c/{hash}/{file}/{n}/{name}` — track `n` from a FLAC image

An image with a `.cue` is cut on the fly: a separate FLAC file with its own header and length is
served, `Range` works. The first request to a cold track takes 4–9 s: the daemon reads frames at the
boundaries. `HEAD` cuts too: the size is known only after that.

## Playlists

Extended M3U in UTF-8. `.m3u` starts with a BOM: without it AIMP and Winamp-style players read
the file as ANSI and garble Cyrillic; VLC and foobar2000 skip the BOM. `.m3u8` is served without a BOM,
but it should not be given to players: AIMP with bass_hls and ffmpeg take a `.m3u8` by URL for HLS and
play it as one endless track.

### `GET /p/queue.m3u` — the whole queue

Tracks of all releases in the queue (`queued: true`) with metadata, in the order they were added.

### `GET /p/r/{hash}.m3u[?file=N[&n=M]]` — one release

The same format, only this release, even if it is outside the queue. With `file` (and `n` for a part
of an image) the playlist starts with that track: this is how the phone page hands a track to the
phone's player. The addresses in it are the one the request came to.

```
#EXTM3U
#EXTINF:-1,From Ashfields to Saltmarsh
http://127.0.0.1:8080/t/0a1b2c3d…4567/112/01.%20From%20Ashfields%20to%20Saltmarsh.flac
#EXTINF:320,Iron Lantern - Harbour at Low Tide
http://127.0.0.1:8080/t/0a1b2c3d…4567/113/02.%20Harbour%20at%20Low%20Tide.flac
```

- `#EXTINF` — duration in seconds from the FLAC header or from the `.cue`; `-1` while unknown
  (the header is not downloaded yet). The title is "artist - track" if the artist is known.
- A track of an APE/WavPack image is written as the whole file with VLC options
  `#EXTVLCOPT:start-time=…`/`stop-time=…`, aligned to frames. Other players do not understand
  these options and play the whole image.
- Addresses in the playlist are built from the request's `Host`: a playlist fetched via `127.0.0.1`
  links to `127.0.0.1`.

## Control

### `GET /api/about/{quickstart|features|changelog|log}`

Files of the «О программе» (About) window as is, `text/plain`: `QUICKSTART.md`, `FEATURES.md` and `CHANGELOG.md` next to
the program, `tas.log` from the data folder (the last 512 KB). No file — an empty 200 response.

### `GET /api/health`

```json
{ "ok": true, "version": "0.16.0", "started": "2026-10-13T10:00:00Z" }
```

`started` — when this instance was started; changes after a restart from the settings page.

While the daemon is loading, the response is `{"ok": true, "version": …, "loading": true}`, pages
serve a loading screen, other requests get 503 with `Retry-After`.

### `GET /api/settings` — settings

```json
{
  "file": "C:\\tas\\settings.json",
  "restart": true,
  "failed": "listen tcp4 :6881: bind: …",
  "settings": [
    {"key": "cache-limit", "env": "TAS_CACHE_LIMIT", "group": "Основное", "label": "Размер кэша",
     "hint": "…", "value": "50G", "running": "20G", "default": "20G", "origin": "file"}
  ]
}
```

- `value` — what it will be after a restart, `running` — what it runs with now; `restart` —
  there is something saved but not applied.
- `origin` — where the value comes from: `flag`, `env` (a variable or `.env`), `file`, `default`.
  `flag` and `env` take precedence over the file: the page does not change them.
- `choices` — allowed values, `suggest` — suggestions (other values are allowed too).
- `failed` — why the daemon did not start with the saved settings and runs with the previous ones (or
  with the defaults on first start); a corrupted `settings.json` is reported here too.

### `PUT /api/settings` — save

Body — `{"key": "value", …}` with keys from `key` above. A value equal to the default is removed
from the file. Everything is checked before writing: if one is invalid, nothing is written, **400** with a list
`{"error": "Размер кэша: …\nПорт BitTorrent: …"}`. Response — as for `GET`.

### `POST /api/restart` — apply

**202** and a restart inside the process: the HTTP server, the engine and everything else are closed and
brought up with the saved settings. A new `listen` address is checked first: if it is taken —
**400**. If the new start fails anyway, the daemon comes up with the previous settings and
writes the reason to `failed`.

### `GET /api/backup` — backup

zip, `Content-Disposition: attachment; filename="tas-backup-YYYY-MM-DD.zip"`: `manifest.json`
(`{"app": "tas", "format": 1, "version", "created", "files"}`), `state.json`, `saved.json`,
`imports.json`, `torrents/*.torrent`, `releases/*.jsonl`. It contains no torrent files, songs, settings or
library cache.

### `POST /api/backup` — upload a backup

Body — the zip as is or a `multipart/form-data` form with a `file` field, up to 512 MB. The backup
is checked (its own `manifest.json`, format 1, only files from the list above) and unpacked into
`<data>/restore`. **200** — the backup's `manifest.json`; **400** — not a backup or another format;
**413** — larger than 512 MB. It takes effect on the next start (`POST /api/restart`): the previous
files move to `<data>/replaced-YYYYMMDD-HHMMSS/`. Saved songs whose files are missing from the
saved folder are saved again, their torrents are added outside the queue.

### `GET /api/releases[?brief=1]` — all releases and cache

```json
{
  "cache": {
    "used": 25165824,
    "limit": 21474836480,
    "downloaded": 25165824,
    "uploaded": 0,
    "ratio": 0
  },
  "playlist": "http://127.0.0.1:8080/p/queue.m3u",
  "releases": [ { …release, as below… } ]
}
```

`cache`: `used` — verified bytes on disk, `limit` — `-cache-limit` (0 — no limit),
`downloaded`/`uploaded`/`ratio` — across all releases for all time. The list also includes releases outside
the queue: they are still seeded until the cache evicts them.

`?brief=1` — releases without `tracks` and `albums`: for polling, tens of times smaller. A release has
`rev` — a counter of changes to its name, state, tracks and albums; when it changes, the release
is requested in full via `GET /api/releases/{hash}`. List responses carry an `ETag`: a repeated
request with `If-None-Match` and the same data gets **304** without a body.

### `GET /api/releases/{hash}` — one release

```json
{
  "infohash": "0a1b2c3d4e5f60718293a4b5c6d7e8f901234567",
  "name": "Iron Lantern (Discography)",
  "state": "ready",
  "rev": 3,
  "tracks": [
    {
      "file": 112,
      "path": "2004 - Grey Shore (EP)/01. From Ashfields to Saltmarsh.flac",
      "number": 1,
      "title": "From Ashfields to Saltmarsh",
      "artist": "Iron Lantern",
      "album": "Grey Shore",
      "size": 38215904,
      "mime": "audio/flac",
      "duration": 342480000000,
      "bits": 16,
      "rate": 44100
    }
  ],
  "queued": true,
  "added_at": "2026-10-11T12:00:00Z",
  "seed": { "downloaded": 20971520, "uploaded": 0 },
  "playlist": "http://127.0.0.1:8080/p/r/0a1b2c3d4e5f60718293a4b5c6d7e8f901234567.m3u",
  "ratio": 0,
  "verdict": "seeding",
  "stats": {
    "peers": 2,
    "seeders": 0,
    "completed": 20971520,
    "length": 3184512640,
    "downloaded": 20971520,
    "uploaded": 0
  }
}
```

| Field | Meaning |
|---|---|
| `state` | `metadata` — waiting for metadata from the magnet, no tracks yet; `ready` — can be played; `failed` — broken, reason in `error` |
| `tracks` | tracks in playback order; an empty array while `metadata` |
| `queued` | in the queue and in `queue.m3u`; `false` — removed, but still seeded |
| `played_at` | when a track was last opened |
| `seed` | downloaded/uploaded over the release's whole life, survives restarts; `last_upload_at` — the last upload |
| `ratio` | `seed.uploaded / seed.downloaded` |
| `verdict` | `seeding` — must seed, the cache does not touch it; `ratio_reached` — uploaded `-seed-ratio`; `expired` — `-seed-max-time` or `-seed-idle` fired. The last two can be evicted |
| `stats` | current state in the engine: peers, seeds, `completed` of `length` bytes on disk; absent while the engine does not know the release |
| `save` | marked «Скачать» (Download) |
| `saved_to` | the folder it was copied to; empty with `save: true` — being downloaded in full or copied |
| `save_error` | why the last copy failed; to retry — `POST …/save` again |
| `albums` | albums found in MusicBrainz (see below); absent while none is found or with `-library off` |

An album is the tracks of one folder of the torrent (`CD1`/`CD2` folders are merged). It is looked up in
the background after the release is ready, by the folder and torrent name: artist, title, year, type (EP, Demo…). If
nothing is found by the torrent's artist, a second pass goes by the top folder (side projects in a
discography: `Тихий Причал/1989 - …`). MusicBrainz responses are stored in `<data>/library/`, after
a restart they are found without the network.

| Album field | Meaning |
|---|---|
| `dir` | folder in the torrent, `.` — the root |
| `tracks` | indexes into the release's `tracks` |
| `title`, `artist`, `year` | as in MusicBrainz; the year is of the first release |
| `type` | `Album`, `EP`, `Single`… and, comma-separated, `Live`, `Compilation`, `Demo`… |
| `genres` | up to five MusicBrainz tags, by vote count |
| `mbid` | the release group in MusicBrainz: `https://musicbrainz.org/release-group/{mbid}`, cover — `/api/covers/{mbid}` |
| `release` | the edition whose track list matched ours by count; absent if there is none |

What MusicBrainz knows is filled into tracks only where the files are silent: `artist` — if
empty; `duration` — for a whole file (not an image piece), when `release` has the same number of tracks and
the number matches. Files are not changed.

Track fields:

| Field | Meaning |
|---|---|
| `file` | file index in the torrent; the same for all tracks of one image |
| `path` | path inside the torrent |
| `disc`, `number` | disc and track number, if known |
| `title`, `artist`, `album` | from FLAC tags or `.cue`; without them — `title` from the file name |
| `size`, `mime` | file size and type; for an image piece — the size of the whole image |
| `start`, `end` | image piece: from and to which point of the file, ns; the last track has no `end` |
| `duration` | from the file header, ns; otherwise from MusicBrainz (see `albums`); absent while neither is available |

### `POST /api/releases[?wait=30s]` — add

The source goes in the body in one of these ways:

| `Content-Type` | Body |
|---|---|
| `application/x-bittorrent` | a `.torrent` file, up to 16 MB |
| `application/json` | `{"magnet": "magnet:?xt=urn:btih:…"}` |
| `text/plain` or any other | a magnet link or `.torrent`, the daemon figures it out |

The response waits for metadata no longer than `wait` (default 30 s; `wait=0s` — do not wait):
**201** with the release in `ready`, or **202** with the release in `metadata` — then poll
`GET /api/releases/{hash}`. Adding an already known release again is not an error: one removed
from the queue returns to its end, the response is the same release.

```
curl -X POST -H "Content-Type: text/plain" --data-binary @album.magnet \
  "http://127.0.0.1:8080/api/releases?wait=60s"
```

### `DELETE /api/releases/{hash}[?purge=1]` — remove

Without `purge` — remove from the queue: nothing more is downloaded (except what is marked «Сохранить
себе» (Save for myself)), files stay and are seeded until the cache evicts them by the seeding rules. A broken
release is deleted immediately. With `purge=1` — delete the files now, regardless of ratio. A finished
copy in `-saved-dir` stays in both cases. Response **204** without a body.

### `POST /api/releases/{hash}/save` — download (for permanent storage)

Marks the release: it is downloaded in full, even outside the queue and in `listened` mode, the cache does not
evict it, and once downloaded it is copied to `-saved-dir` **as is, byte for byte**, under the
original names. Where: a discography (MusicBrainz found more than one album, or the tracks are in
several top-level folders, not counting `CD1`/`Disc 2`) — to `<saved-dir>/<Genre>/<torrent
name>/`; an album — to `<saved-dir>/<Genre>/<Artist>/<torrent name>/`. Genre — the artist's main genre
in MusicBrainz (`Post-Rock`), if not found — `Unknown`. A single-file torrent —
the file itself; if the name is taken, ` (<8 characters of hash>)` is appended. Response — the release (200). A repeated
`POST` when the copy is missing or after `save_error` copies again. **501** — saving is
disabled (`-saved-dir` is empty), **409** — the release is broken.

We do not write tags, cover art or image splitting into a downloaded torrent: it can be seeded further. These
will be separate tools over the saved files. Tags are given to songs saved one by one (see
playlists).

### `DELETE /api/releases/{hash}/save` — unmark

The release is downloaded by the general rules again; an unfinished copy is deleted, a finished one stays.
Response — the release (200).

### Playlists and saved songs

A song from any torrent is saved separately, permanently, and goes into playlists. Everything is in
`-saved-dir`:

```
<saved-dir>/
  Downloaded_tracks.m3u8          — all saved songs
  Дорога.m3u8                     — user playlists
  Post-Rock/Iron Lantern/2004 - Grey Shore/
    01 - From Ashfields to Saltmarsh.flac
    01 - From Ashfields to Saltmarsh.lrc
    cover.jpg
```

- Song path: `<Genre>/<Artist>/<Year> - <Album>/<NN> - <Title>.<ext>`, for the second and
  later discs — `<D>-<NN> - …`; without a year — `<Album>`, without a number — `<Title>`. The year before
  the album makes albums sort in release order. Genre — the artist's main genre in MusicBrainz, otherwise `Unknown`. Album, year, number,
  title — from the album found in MusicBrainz, otherwise from tags, the folder, the torrent name. If the name
  is taken — ` (2)`.
- A track of a FLAC+CUE image is cut into a separate FLAC (the same bytes the player gets); a track
  of an APE image is decoded (our own Monkey's Audio 3.80–3.99 decoder, a port of FFmpeg) and encoded to
  FLAC by our own encoder: the same samples, lossless, but the file is no longer from the torrent; only the
  frames of this track are read. A track of an image in another format (WavPack, TTA, WAV) — **415**.
- With `-save-tags on` the FLAC gets missing tags (`TITLE`, `ARTIST`, `ALBUM`, `DATE`,
  `TRACKNUMBER`, `DISCNUMBER`, `GENRE`, `MUSICBRAINZ_RELEASEGROUPID`) and cover art; next to it —
  a `.lrc` with timing from LRCLIB and `cover.jpg` in the album folder. The file's own tags are not changed.
- While a song is being downloaded and copied, its torrent is not evicted from the cache; this reading
  shows up neither in «Сейчас играет» (Now playing) nor in player tracking.
- `.m3u8` — UTF-8, relative paths (with `\` on Windows): the folder can be moved, the playlists
  open in any player without the daemon. Only saved songs go into the file; an empty playlist
  has no file.
- State — `<data>/saved.json`.

#### `GET /api/playlists`

```json
{
  "playlists": [
    {
      "name": "Скачанные треки",
      "downloads": true,
      "file": "C:\\tas\\saved\\Downloaded_tracks.m3u8",
      "tracks": [
        {
          "id": "0a1b2c3d…/112/0",
          "infohash": "0a1b2c3d…",
          "file": 112,
          "title": "From Ashfields to Saltmarsh",
          "artist": "Iron Lantern",
          "album": "Grey Shore",
          "path": "Post-Rock/Iron Lantern/2004 - Grey Shore/01 - From Ashfields to Saltmarsh.flac",
          "state": "saved",
          "added_at": "2026-10-14T09:30:00Z"
        }
      ]
    },
    { "name": "Дорога", "file": "…", "tracks": [ … ] }
  ]
}
```

- User playlists come first: recently opened in the player (`played_at`, set by
  `POST …/play`) higher, never opened ones — by creation date, newest higher. The last one is always
  «Скачанные треки» (Downloaded tracks) (`downloads: true`) — all songs in the order they were added.
- `id` — `<hash>/<file>/<n>`, `n` — the image track number, otherwise 0.
- `state`: `saving` (being downloaded/copied), `saved`, `failed` (+ `error`; adding it again
  retries).
- `fix` — on the playlist whose songs were fixed last: `{"running", "done", "total", "fixed",
  "failed"}`; no field — never fixed.

#### Other requests

| Request | What it does | Errors |
|---|---|---|
| `POST /api/playlists` `{"name"}` | new playlist, 201 | 400 — empty name, `\ / : * ? " < > \|`, the name «Скачанные треки» (Downloaded tracks); 409 — taken |
| `PATCH /api/playlists/{name}` `{"name"}` | rename (and the `.m3u8`), 204 | the same; 404 |
| `DELETE /api/playlists/{name}` | delete the playlist and its `.m3u8`, songs stay; 204 | 400 — «Скачанные треки» (Downloaded tracks) |
| `PUT /api/playlists/{name}/order` `{"tracks": [id…]}` | new order, the same songs; 204 | 400 — not the same songs |
| `POST /api/playlists/{name}/tracks` `{"infohash","file","n"}` | save the song and add it; to «Скачанные треки» (Downloaded tracks) — only save; response — the song | 404 — no torrent/track/playlist; 501 — no `-saved-dir` |
| `DELETE /api/playlists/{name}/tracks/{id}` | remove; from «Скачанные треки» (Downloaded tracks) — **delete the file** (and the `.lrc`, and emptied folders) and remove from all playlists; 204 | 404 |
| `POST /api/playlists/{name}/move` `{"id","to"}` | move the song to the end of playlist `to`; from «Скачанные треки» (Downloaded tracks) — only add to `to`; 204 | 400 — `to` is the same or «Скачанные треки» (Downloaded tracks); 404 |
| `POST /api/playlists/{name}/replace` `{"id","keep","to"}` | look for another release of the song, in the background: a version from an album, EP or single, not live, not a compilation, not from the same torrent. The found one takes the old one's place, the old one stays in «Скачанные треки» (Downloaded tracks); with `"keep": true` the old one also stays in the playlist, the found one goes right after it; `"to"` — immediately add the old one to this playlist. 202, response — an import job with `"replace": id` (and `"keep"`); once found, the job disappears from `GET /api/import` | 400 — «Скачанные треки» (Downloaded tracks), `to` is the same or «Скачанные треки» (Downloaded tracks); 404 — no such song in the playlist or no playlist `to`; 409 — already being searched; 501 — import disabled |
| `POST /api/playlists/{name}/play` | open the `.m3u8` in the player | 404 — no player; 409 — nothing saved |
| `POST /api/playlists/{name}/fix` | fix saved FLACs in the background: write lyrics to `LYRICS` and `.lrc`, remove tags with links; audio is not touched; 202, progress — in `fix` | 404; 409 — already being fixed |

### Playlist import

A list of "artist — song" is turned into a playlist: each song is looked up in the library
(`GET /api/songs`), torrents by its albums (`GET /api/search`), the track in a torrent; it is
saved and put into the playlist, as via `POST /api/playlists/{name}/tracks`. A song that is already
saved or already in a torrent in the cache is taken from there. Songs of one artist
are looked up by the album shared by most of them; with two or more albums — first the
artist's discography, and everything it contains is taken from it. Runs in the background, one
import at a time; progress — in `GET /api/import`. A version the song itself does not name (live,
acoustic, instrumental, remix, demo) is not taken: neither by track title, nor by album, nor by
folder.

#### `POST /api/import/parse[?name=file]` — what is in a file

Body — the file as is, the name in `?name=`; or a `multipart/form-data` form with a `file` field. Up to
64 MB. Formats:

- a streaming service data export zip — all suitable files inside are read, history
  from all years is merged into one list;
- `Playlist1.json` (playlists, each a separate list), `YourLibrary.json` (liked songs,
  the list "Liked songs"), `Streaming_History_Audio_*.json` and `StreamingHistory*.json` (history:
  the list "Listening history", most played first; a play shorter than 30 s does not
  count);
- CSV with columns `Track Name`/`Artist Name(s)`/`Album Name` (or `title`/`artist`/`album`);
- M3U/M3U8 — by `#EXTINF`; plain text — a line "artist — song", any dash or
  a tab, a line without a dash — the title.

```json
{
  "lists": [
    { "name": "Дорога", "kind": "playlist", "tracks": [
      { "artist": "Iron Lantern", "title": "Salt and Ash", "album": "The Lantern" } ] },
    { "name": "Listening history", "kind": "history", "tracks": [
      { "artist": "Grey Harbor", "title": "Rain", "album": "Tides", "plays": 42 } ] }
  ]
}
```

- `kind`: `playlist`, `library`, `history`, `csv`, `text`. `plays` — only for history.
- **400** — format not recognized or no songs, **413** — larger than 64 MB.

#### `POST /api/import/link` `{"url"}` — a public playlist by link

The same response as for `parse`; the first 100 songs are read. **400** — the link is not to a public
playlist, **502** — the page could not be read, **501** — this build has no reading by link.

#### `POST /api/import` `{"name", "tracks": [{"artist","title","album"}…]}` — start

Playlist `name` is created if it does not exist; songs are added to an existing one. If an import into
this playlist is still running, songs not yet in it are added to the same job, and the response is that job.
One song is searched for no longer than 5 minutes. A song the library does not know is searched for on the indexes
by the album from the file, then by the artist. At the end, songs not found are searched for once more among the
saved files, the cache and the torrent library. Songs not found by finished imports are put into the
playlist automatically when a torrent with them gets into the cache (added by hand or by another import).
Songs not found for a reason that passes (torrents did not deliver metadata, time ran out,
search or the library failed) are searched for again automatically a day after the import ends — one
import at a time, when none is running, up to 7 times; such a song has `tries` in `missing`. Response **202** —
the job:

```json
{
  "id": "1", "playlist": "Дорога", "total": 120, "done": 17, "found": 15,
  "state": "running", "current": "Grey Harbor — Rain",
  "missing": [ { "track": { "artist": "…", "title": "…" }, "why": "the library does not know the song" } ],
  "started": "2026-10-18T10:00:00Z"
}
```

- `state`: `waiting` (waiting for the previous import), `running`, `done`, `cancelled` (+ `finished`).
- `why`: `the library does not know the song`, `the library knows no album with it`,
  `no release of its albums on the indexes`, `library: …`, `search: …`.
- **400** — empty list or a bad name; **501** — no `-saved-dir`, `-library`
  or `-search` disabled.

| Request | What it does | Errors |
|---|---|---|
| `GET /api/import` | `{"jobs": [job…]}`, since the daemon started, oldest first | |
| `DELETE /api/import/{id}` | stop (what was found stays) or remove a finished one; 204 | 404 |
| `POST /api/import/{id}/retry[?song=N]` | a finished one — search again: all not found and those a stopped one did not reach; with `song` — one, `N` — the position in `missing`. The job continues in place, in the common queue; what was found stays; 202, response — the job | 404; 409 — still running; 501 — import disabled |

### `GET /api/search?q=…[&lossless=1][&prefer=cd|hires]` — find torrents

There are no built-in indexes. The `internal/search` package queries all indexes registered in
code via `search.Register` at once, for no longer than 20 s, and merges identical torrents by info hash.
A build from this repository registers none: response **404** `search is off`, in the UI —
«Поиск раздач выключен.» (Torrent search is off.)

Order: discographies first (by seeds), then the rest by release year from oldest to newest (within
one year — by seeds), at the end torrents without a year in the title. The response to the same query is taken
from memory for 5 minutes. `prefer` changes the order within one year (and among discographies): `hires` —
lossless above CD first (24 bit, more than 48 kHz, DSD), `cd` — lossless 16 bit up to
48 kHz first; then torrents with a rip log, then by seeds. Lossy is at the end of the year with any `prefer`.

Only torrents whose title contains all words of the query remain (case-insensitive, ё = е).
`lossless=1` keeps lossless: format from the title (FLAC, APE, WV, ALAC, DSD, WAV), without
a format — by the index category.

```json
{
  "query": "iron lantern grey shore",
  "results": [
    {
      "title": "Iron Lantern - Grey Shore (2004) [FLAC]",
      "infohash": "…",
      "magnet": "magnet:?xt=urn:btih:…&dn=…&tr=…",
      "size": 391204118,
      "seeders": 12,
      "leechers": 0,
      "added": "2009-…",
      "url": "https://index-a.example/release/1234",
      "sources": ["Index A"],
      "format": "FLAC",
      "lossless": true,
      "year": 2004,
      "bits": 16,
      "rate": 44100,
      "media": "CD",
      "edition": ["Remaster"],
      "log": true,
      "layout": "image"
    }
  ],
  "errors": { "Index B": "502 Bad Gateway" }
}
```

- `magnet` — to add: `POST /api/releases` with it in the body (`text/plain`).
- `url` — the torrent's page on the index, if any; `sources` — the indexes where it was found.
- `hires` — above CD by the title: 24 bit, more than 48 kHz, DSD. `added` — when it was posted, if
  the index knows.
- Quality from the title, no field — the title does not say: `bits` and `rate` (Hz) — "24/96",
  "24bit/96kHz", "96 кГц / 24 бит", "48/24", "[TR24]"; `media` — the audio source: `CD`,
  `Vinyl` (LP, vinyl rip), `SACD`, `Web`, `Tape`; `edition` — `Remaster`, `Deluxe`, `Japan`,
  `SHM-CD`, `MFSL`, `Box Set`; `log` — there is a rip log (log, EAC, XLD); `layout` — `image`
  (image + cue) or `tracks` (a file per track).
- `year` — release year from the title: the first year in parentheses, otherwise the first in the title; for a
  discography — the earliest. No year — no field.
- `discography` — a torrent of many albums: "discography", "дискография", "альбомов" in the
  title or a collection over several years / from 3 CDs.
- `errors` — indexes that did not respond; the rest is still in `results`.
- `loose` — present when the query as is found nothing and the results come from a relaxed one:
  this is it, "iron lanternn grey shore" for "Iron Lanternn - Grey Shore (2004)". Relaxed means
  the words without stop words, the subtitle after `:`, brackets and years; a title matches if it has
  all these words up to a typo (1 letter in words of 4+ letters, 2 — of 8+, shorter — exactly)
  and the same numbers, Roman and Arabic interchangeably. Nothing found that way either — the exact search response without
  `loose`.
- **400** — empty `q`, **404** — `-search off` or no indexes.

### `GET /api/genres` — genres

`{"genres": ["2 tone", "2-step", …]}` — all MusicBrainz genres (about 2200), in English,
lowercase. From the network once a month, otherwise from `<data>/library/`. **404** — `-library off`,
**502** — MusicBrainz did not respond and there is no older response.

### `GET /api/genres/artists?genre=…&genre=…[&offset=N]` — artists of genres

Artists that have **all** the genres at once. MusicBrainz is searched by tags, a page is 100
of its results from `offset`; from them those whose genre is downvoted or only
similar ("death/thrash-metal" for "thrash metal") are dropped, the rest are sorted by listener count
in ListenBrainz. The order across MusicBrainz pages is its own (most "genre-typical" first), the UI
re-sorts everything loaded.

```json
{
  "items": [
    {"mbid": "7c2e5f10-…", "name": "Iron Lantern", "type": "Group", "country": "CA",
     "begin": 2001, "genres": ["post-rock", "ambient", "shoegaze"], "listeners": 21380}
  ],
  "offset": 0, "next": 100, "total": 412
}
```

- `genres` — up to five of the artist's tags that MusicBrainz considers genres, most
  voted first. `begin`/`end` — years, `disambiguation` — a clarification ("Canadian post-rock
  band"). `listeners` — 0 if ListenBrainz does not know or did not respond.
- `next` — the `offset` of the next page; there are no more pages when `next >= total`.
- The response is cached for a month. **400** — no `genre` or a bad `offset`, **404** —
  `-library off`, **502** — MusicBrainz did not respond.

### `GET /api/genres/compilations?genre=…[&offset=N]` — compilations of genres

The same for various-artists compilations (Various Artists release groups of type
compilation): `items` — `{"mbid", "title", "year", "genres"}`, in MusicBrainz order.

### `GET /api/artists?q=…` — artist by name

MusicBrainz artists whose name is the query (search score from 90 out of 100: "iron lantern"
finds Iron Lantern, but not the tribute "Lanterns – Iron Lantern Tribute"), up to five, most
listened in ListenBrainz first. The MusicBrainz score is relative, so the name, sort-name
or alias must also match the query or start with it (or the query with them: "iron
lantern grey shore" finds Iron Lantern). Fields — as for `/api/genres/artists`. An empty list is not an error:
the query may be an album title. Cached for a month. **400** — no `q`, **404** —
`-library off`, **502** — MusicBrainz did not respond.

```json
{ "artists": [ { "mbid": "7c2e5f10-…", "name": "Iron Lantern", "type": "Group", "country": "CA",
  "begin": 2001, "genres": ["post-rock", "ambient"], "listeners": 21380 } ] }
```

### `GET /api/songs?q=…` — song

A song by title or by artist and title in any order: "iron lantern salt and
ash", "ember". A video title or a line from credits can be pasted: brackets ("(Official
Video)", "[HD]"), "official video/audio", "lyrics", "HD", "4K", "клип", "feat. …" and everything after
`|` are dropped. Every word must be in the song title or the artist name, and
nothing extra in them: "Salt and Ash 2.0" is a different song. If an artist name is given — only
their songs; if nothing matched exactly (a typo) — the first three Deezer found.

Deezer (popularity, album, where the song is known from) and MusicBrainz (a fuller catalog:
not all artists are visible in Deezer; album years and MBIDs) are queried at once. The same song
(artist and title without brackets: "Rain (Live)" is "Rain") is one entry, with albums from both.
Order: Deezer, then up to three songs known only to MusicBrainz; up to 8 in total. The response
is cached for a week.

```json
{
  "songs": [
    {
      "title": "Salt and Ash",
      "artist": "Iron Lantern",
      "length": 245000000000,
      "albums": [
        { "mbid": "…", "title": "The Lantern & The Tide", "year": 2014, "kind": "album" }
      ]
    }
  ]
}
```

- `albums` — up to three, the ones it is most often listened from; an album from Deezer has no `mbid`, `year`, `kind`.
- **400** — empty `q`, **404** — `-library off`, **502** — neither responded.

### `GET /api/artists/{mbid}` — discography

The artist and all their release groups in MusicBrainz, from earliest to latest, those without a date at the
end. `kind` sorts them into sections: `album` (studio), `ep`, `single`, `live`,
`compilation`, `other` (soundtrack, demo, remixes…); `type` — as MusicBrainz calls it.

```json
{ "artist": { "mbid": "7c2e5f10-…", "name": "Iron Lantern", "listeners": 21380 },
  "groups": [ { "mbid": "…", "title": "Ashfields", "year": 2006, "date": "2006-05-20",
                "kind": "album", "type": "Album" } ] }
```

No more than 500 groups: studio albums and EPs are requested first, by a separate search, and
the rest — as many as fit (the best-known artists have more than 1000, mostly
live bootlegs). The first
time 2–6 s (one MusicBrainz page per second), cached for a month. **404** — no such
artist or `-library off`, **502** — MusicBrainz did not respond.

### `GET /api/artists/{mbid}/similar` — similar artists

Up to 30 artists similar to this one: by ListenBrainz (who is listened to in the same sessions,
with MBID) and by Deezer's "related artists" (by name, without MBID). The lists are merged by name:
each source gives a score up to 1 by position in its list, one named by both gets the sum; most
similar first. If one service did not respond — the list from the other; if both — **502**.

```json
{ "artists": [ { "mbid": "e41b9d2a-…", "name": "Hollow Crown", "disambiguation": "US post-rock band",
  "score": 1.95, "fans": 51240, "listeners": 9800 },
  { "name": "Ashen Choir", "score": 0.3, "fans": 9002 } ] }
```

`fans` — followers in Deezer, `listeners` — listeners in ListenBrainz. Cached for a month.

### `GET /api/recommendations` — recommendations

Artists similar to yours: from this daemon's torrents (queued and seeding; artists of
albums found in MusicBrainz, or from the torrent name, most recently listened or added
first) and from songs in playlists (saved and not found by import, those with more songs
first). Taken in turn from both lists, up to 16 in total. First those similar to
several of them, then by total score; your own artists, from torrents and playlists,
are dropped. `because` — whom it is similar to, `deezer` — the Deezer ID (for a photo). Up to 400. The first time —
up to a minute (one MusicBrainz request per second for each artist), then 30 min from
memory while the set of artists is the same.

`shelves` — the same artists in collections: the first, without `like`, is those similar to several at once
(up to 12), then one for each of your artists (`like`) from those not shown yet,
up to 12 per collection and up to 10 collections; collections smaller than three are not shown.

```json
{ "artists": [ { "mbid": "e41b9d2a-…", "name": "Hollow Crown", "score": 2.6, "deezer": 7841,
    "because": ["Iron Lantern", "Тихий Причал"] } ],
  "shelves": [ { "artists": [ … ] }, { "like": "Iron Lantern", "artists": [ … ] } ] }
```

### `GET /api/pictures/{id}` — artist photo

The artist's photo in Deezer by its ID there (`deezer` above), 250 px, through the daemon's cache; the browser
may keep it for a week. **404** — no such artist or `-library off`, **502** — Deezer did not respond.

### `GET /api/lyrics/{hash}/{file}[?n=N]` — song lyrics

Track lyrics from LRCLIB; `n` — the part number of a FLAC/APE image (as in `/c/…`). The LRCLIB request
is built from whatever is known best: track title and album — from MusicBrainz, if the
album is found there (a file name like `03-salt_and_ash` is worse), artist — from tags,
MusicBrainz or the torrent name, length — from the file header or CUE. First an exact LRCLIB search
(artist, title, album, length), then a search by song: from its releases the one
of the same length (±3 s) and with timing is taken, otherwise the closest by length — but then without
timing, it would not match.

```json
{ "plain": "Salt on the shore\n…", "synced": [ { "at": 22650000000, "text": "Salt on the shore" } ] }
```

`synced` — lines with time from the start of the track (ns), only if the timing fits our
length; `instrumental: true` — a song without words. Cached for a month. **404** — LRCLIB has no such
song or there is no such track, **501** — `-library off`, **502** — LRCLIB did not respond.

### `GET /api/playing` — what is playing now

The track the player is reading and the approximate position in it. **204** — nothing is playing.

```json
{ "infohash": "0a1b2c3d…", "track": { "file": 110, "number": 1, "title": "Salt and Ash", … },
  "position": 30000000000, "since": 30000000000 }
```

An estimate from the player's reads: a track is playing when the player has read more than 256 KB of it (less is
a peek at the header, e.g. of the next track), and it runs in real time from the start of
reading. Reading from where the player stopped less than 30 s ago is the same
playback (AIMP reconnects when it waits long for data); reading from another place is
a seek, its position is by the byte fraction. The daemon does not see pauses: the player has a buffer. A whole image
via `/t/…` — the part is chosen by position. The track has ended (position exceeds the length by 5 s) —
204.

### `GET /api/downloads` — what is downloading now

```json
{ "files": [ { "infohash": "0a1b2c3d…", "release": "Iron Lantern (Discography)", "file": 112,
    "path": "2004 - …/01. From Ashfields to Saltmarsh.flac", "size": 38215904, "completed": 4194304,
    "why": "play" } ],
  "metadata": [ { "infohash": "9b2e…", "name": "Grey Harbor - Tides" } ] }
```

`files` — files being waited for: `why` — `play` (the player: the current track and the next ones), `track`
(a song is being saved to a playlist), `release` (the release is being downloaded in full); `completed` —
verified bytes. `metadata` — releases that have no metadata yet. Response with `ETag`.

### `GET /api/covers/{mbid}` — album cover

The release group's cover from the Cover Art Archive, 250 px, usually JPEG. The first time — 1–4 s (goes
to the network), then from `<data>/library/`; the browser is allowed to keep it for a week. **404** — no
cover, `mbid` does not look like an MBID, or `-library off`.

### `GET /p/s/{name}.m3u` — a saved playlist over the network

The playlist's saved songs (already copied to the saved folder) as links to
`/s/…`, from the address the request came to: this way saved songs play on a phone even when
the torrent is no longer in the cache. **404** — no such playlist or saved folder.

### `GET /s/{path}` — a file from the saved folder

Path — as in the saved song's `path`, with slashes. With `Range`. Only inside the saved
folder: `..` and links on disk do not lead outside it (**404**).

### `GET /api/client` — where the page is opened from

```json
{ "local": false }
```

`true` — the request is from this computer (loopback or one of its addresses), `false` — from another
device on the network. On another device the page hands playlists to that device's player, not to the
computer's player.

### `GET /api/player` — the player on this machine

```json
{ "kind": "aimp", "path": "C:\\Program Files\\AIMP\\AIMP.exe" }
```

`kind`: `foobar2000`, `aimp`, `vlc` or `other` (a custom `.exe` via `-player`). **404** if
there is no player or `-player none`.

### `POST /api/player[?release={hash}[&file=N[&n=M]]]` — open in the player

Writes the queue playlist (or one release's) to `<data>/playlists/queue.m3u`
(`<hash>.m3u`) and hands the file to the player: AIMP — `/ADD_PLAY <file>`, others — the file as an
argument. A file, not a URL: by URL AIMP plays a playlist as one stream. The addresses in it are from
`127.0.0.1`, even if the daemon listens on `0.0.0.0`. The player is launched on the daemon's machine, not on
the machine of whoever sent the request.

```json
{ "playlist": "C:\\…\\playlists\\queue.m3u", "tracks": 64 }
```

With `file` (and `n` for a part of an image) the release playlist starts with that track and continues through
the release — this is how a found song is played.

**404** — no player, release or such track in it, **403** — the request is not from this computer
(the computer's player is not launched from a phone), **409** — nothing to play (the queue is empty, the release has no
metadata).

## Diagnostics

Not an API: the format may change without notice.

| URL | What |
|---|---|
| `GET /debug` | page: DHT, how many releases are in the torrent client and how many are unloaded, per release the peers and where they came from, who is choking us, a hint why it is not downloading |
| `GET /debug/diag` | the same in JSON |
| `GET /debug/status` | the anacrolix/torrent text status as is |
| `GET /downloads` | page: files being downloaded now (data — `GET /api/downloads`) |
| `GET /imports` | page: playlist imports — found, not found, saved; searching for what was not found again |
| `GET /debug/pprof/` | Go profiles: `go tool pprof http://127.0.0.1:8080/debug/pprof/profile` — CPU for 30 s, `…/heap` — memory |

### `GET /api/network/qr/{index}` — QR of a network address

PNG with an address from `network_urls` of the `GET /api/settings` response. The list appears only when
the program listens on a wildcard address (`0.0.0.0` or `[::]`). The QR is built inside the program.

## What is not there

- Reordering the queue and deleting individual tracks.
- Push events (SSE/WebSocket): the UI polls `/api/releases?brief=1` every 3 s.
