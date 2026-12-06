# Torrent Audio Stream

English · [Русский](README.md)

A BitTorrent client that serves audio to an ordinary desktop player (foobar2000, AIMP, VLC):
tracks go over HTTP before the download finishes, the rest is downloaded in the background, and
what was downloaded is seeded until as much has been uploaded.

Not a player and not a general-purpose torrent client: the player decodes and processes the sound
with its own DSP chain, the program only delivers the bytes bit for bit.

The program is meant for your own music and music that is distributed legally. The author is not
responsible for how it is used.

## Documents

| Document | For whom | What is inside |
|---|---|---|
| [`packaging/QUICKSTART_en.md`](packaging/QUICKSTART_en.md) | user | launch, first steps, import, settings, backup |
| [`packaging/FEATURES_en.md`](packaging/FEATURES_en.md) | user | all features by section |
| [`CHANGELOG_en.md`](CHANGELOG_en.md) | everyone | changes by version |
| [`docs/ARCHITECTURE_en.md`](docs/ARCHITECTURE_en.md) | developer | design: URL per track + M3U, engine, priorities, seeding, storage, import, startup |
| [`CONTRIBUTING_en.md`](CONTRIBUTING_en.md) | developer | how to add a feature: where to put the code, tests, licenses, release |
| [`docs/API_en.md`](docs/API_en.md) | developer | HTTP API: tracks, playlists, control, error codes, examples |
| [`docs/CODE_QUALITY_en.md`](docs/CODE_QUALITY_en.md) | developer | code checks (`make audit`), their results, memory and CPU measurements |

`QUICKSTART.md`, `FEATURES.md` and `CHANGELOG.md` are also in the program archive and in the
«О программе» (About) window.

## System requirements

| | Minimum | Comfortable |
|---|---|---|
| System | Windows 10/11 x64, Linux x86-64 or macOS 13 and later (Apple silicon or Intel) | the same |
| CPU | any x86-64 or Apple silicon | 2 cores |
| Memory | 1 GB free | 4 GB |
| Disk | 40 MB for the program and space for the cache (`-cache-limit`, 20 GB) | a 20 GB cache and saved files separately |
| Network | 1.5 Mbit/s per CD-quality FLAC track | an open BitTorrent port (TCP and UDP) |
| Player | any that plays M3U over HTTP | foobar2000, AIMP, VLC |
| Window | Edge or Chrome; without them, any browser | — |

The main platform is Windows. On Linux the automated tests pass (`make audit`). The macOS version
builds but has not been tested on macOS.

How much the running program takes (measurements of v0.51 on Windows 11,
details in [`docs/CODE_QUALITY_en.md`](docs/CODE_QUALITY_en.md#measurements)):

| What | CPU, one core | Memory |
|---|---|---|
| `tas`, nothing added | 0.5% | 25 MB |
| `tas`, a torrent added, a track playing | 1% | 40 MB |
| `tas`, 300 torrents in the cache (v0.52) | — | 250 MB: only those needed now are in the torrent client, the rest are unloaded |
| program window (Edge) | 9% | 250 MB |
| AIMP, playing FLAC over HTTP | 4% | 50 MB |

The program is one file: 34 MB, the archive is 18 MB.

## Running

```
tas                                        program window and icon by the clock (Windows), page in the browser (Linux, macOS)
tas serve [flags] [magnet|file.torrent…]   no window or icon, log to the console
tas add [-play] magnet|file.torrent        add a torrent to the running program (and open it in the player)
tas version
```

The page is `http://127.0.0.1:8080/`. What is on it: [`packaging/FEATURES_en.md`](packaging/FEATURES_en.md).

On Windows a double click on `tas.exe` starts the program without a console: an icon in the
notification area and an application window (Edge or Chrome with `--app` and its own profile in
`data\ui\`). Starting it again brings the open window to the front. From PowerShell `tas.exe serve`
is run as `tas.exe serve | Out-Host`, otherwise the console does not wait for the program. To stop
it: «Выход» (Exit) in the icon menu or Ctrl+C for `serve`.

The player is found automatically: foobar2000, AIMP, VLC, the first one installed (registry and
standard folders), or it is set with `-player`. «В плеер» (To player) writes a playlist to
`<data>/playlists/*.m3u` and hands the file to the player: AIMP gets `AIMP.exe /ADD_PLAY <file>`,
the others get it as an argument. A file, not a URL: AIMP plays a playlist by URL as a single radio
stream.

Without the button: `tas add` prints the address of the torrent's playlist, for example
`http://127.0.0.1:8080/p/r/<infohash>.m3u`; in foobar2000 and VLC it opens as an address
(File → Add Location), in AIMP only as a downloaded file. The whole queue is
`http://127.0.0.1:8080/p/queue.m3u`.

## Settings

The «Настройки» (Settings) page (`/settings`) writes `settings.json` next to the program;
«Перезапустить» (Restart) applies them without closing the window. A `tas serve` flag takes
precedence over a `TAS_*` environment variable (and `.env` in the current folder or next to the
program), a variable takes precedence over the file. Full list: `tas serve -h`.

| Flag | Default | Meaning |
|---|---|---|
| `-listen` | `127.0.0.1:8080` | address of the page, the API and the tracks for the player |
| `-data` | `data\` in the program folder | torrent cache, queue, logs |
| `-saved-dir` | `saved\` in the program folder | playlist songs, `.m3u8` playlist files, torrents downloaded with «Скачать» (Download); empty means off |
| `-save-tags` | `on` | add missing tags, cover and lyrics (FLAC) to a saved song, `.lrc` and `cover.jpg` next to it; `off` keeps the file as in the torrent |
| `-cache-limit` | `20G` | space for torrents; when exceeded, seeded torrents outside the queue are deleted |
| `-mode` | `listened` | `listened`: the playing track and the next ones; `album`: queue torrents in full |
| `-lookahead` | `2` | how many next tracks to download in advance in `listened` |
| `-readahead` | `4M` | how much to download ahead of where the player is playing |
| `-player` | `auto` | `auto`, `foobar2000`, `aimp`, `vlc`, path to the program, `none`; on macOS `auto` finds VLC in «Программы» (Applications) |
| `-download-limit`, `-upload-limit` | `0` | speed limit, for example `4M`; `0` means no limit |
| `-bt-port` | `42069` | BitTorrent port; `0` means random |
| `-seed-ratio` | `1` | how many times to upload what was downloaded before the torrent may be deleted |
| `-seed-max-time`, `-seed-idle` | `30d`, `7d` | or this long after adding, or without uploading |
| `-library` | `on` | MusicBrainz and other libraries: albums, covers, lyrics, recommendations; `off` means without them |
| `-search` | `on` | torrent search in the connected indexes; `off` means without it |
| `-log-level` | `error` | log level in the console and `<data>/tas.log`: `debug`, `info`, `warn`, `error` |

## Data

In the data folder:

| What | Where |
|---|---|
| torrent files | `<infohash>/<torrent name>/` |
| queue and counters | `state.json` |
| saved songs and playlists | `saved.json` |
| imports | `imports.json` |
| `.torrent` files of torrents, including those gone from the cache (up to 64 MB) | `torrents/` |
| library of found and added torrents | `releases/` |
| cache of MusicBrainz and other responses | `library/` |
| playlists for «В плеер» (To player) | `playlists/` |
| startup log; crash reason (not cleared) | `tas.log`; `crash.log` |
| application window profile | `ui/` |

More: [`docs/ARCHITECTURE_en.md`](docs/ARCHITECTURE_en.md) §2.6.

## Diagnostics

- `/debug`: DHT, for each torrent the peers and where they are known from, who is choking the
  upload, a hint on why it is not downloading; JSON is `/debug/diag`, the raw engine status is `/debug/status`.
- `/downloads`: what is downloading now and for what; JSON is `/api/downloads`.
- `/imports`: imports: found, not found and why, saved.
- `/debug/pprof/`: Go profiles.

With `-listen 0.0.0.0:8080` the settings page shows the program's addresses in the local network
and a «QR» button for each.

## Building

Go 1.27+, GNU make and sh (Git Bash on Windows). The tests start a seeder in the same process on
localhost, no network is needed. How to add code: [`CONTRIBUTING_en.md`](CONTRIBUTING_en.md).

| Target | What it does |
|---|---|
| `make build` | windows/amd64, linux/amd64, darwin/arm64 and darwin/amd64 into `dist/` |
| `make test`, `make lint` | `go test ./...`; `gofmt -l`, `go vet`, version check |
| `make check-public` | build and tests without the files from `.gitignore` |
| `make wordcheck` | the repository has no forbidden names |
| `make licenses` | license texts of all modules |
| `make package` | program archives into `dist/` |
| `make version` | what the build will say about itself |
| `make release` | checks → tests → tag `vX.Y.Z` → build and archives |
| `make audit` | tests with `-race`, linters, vulnerabilities, dead code, in Docker, reports in `reports/` |
| `make hooks` | commit hooks, once per clone |

Build into `dist/`: Windows Firewall remembers the permission by the program's path, and every new
path (including `go run`) brings up its window again. Allow it once, from PowerShell as
administrator in the repository root:

```
New-NetFirewallRule -DisplayName "tas" -Direction Inbound -Action Allow -Profile Any -Program "$PWD\dist\windows_amd64\tas.exe"
```

The version number is not written by hand anywhere: it is the top `## [x.y.z]` entry in
[`CHANGELOG_en.md`](CHANGELOG_en.md). The tag is set before the build, so the release binary prints
`tas 0.1.0`, a build from a later commit prints `tas 0.1.0 (v0.1.0-3-g0123456)`, and a plain
`go build` prints `tas dev (<commit>)`.

## Decisions made

- Go, `anacrolix/torrent`, one static binary, without cgo, libtorrent and ffmpeg.
- One URL per track with `Range` plus an M3U playlist that the player steps through itself. One
  endless stream with FLAC concatenation was judged a dead end (`docs/ARCHITECTURE_en.md` §1).
- Seeding continues up to ratio 1.0, with fallback limits by time and by cache space.
- Integration with the player is a playlist file and the player's command line; player plugins are
  not needed: DSP works as it is.

## License

MIT ([`LICENSE`](LICENSE)). `internal/ape` is a port of the FFmpeg decoder, LGPL-2.1+
([`internal/ape/LICENSE`](internal/ape/LICENSE)). The package
`pkg/supportreport` is MIT with its own license file.
