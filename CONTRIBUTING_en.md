# Contributing: how to add a feature

> The project is unlikely to be actively developed: issues and pull requests may go unanswered.
> If you rely on the program, keep a fork or a mirror of your own.

How to fit something new into the structure of the program and what to check before a release. The
structure itself — [`ARCHITECTURE_en.md`](docs/ARCHITECTURE_en.md), routes — [`API_en.md`](docs/API_en.md).

## Layers

```
cmd/tas            startup: flags and settings, window and icon, wiring of everything below
  │
internal/server    Service — all logic over torrents, tracks, saved items, import
  │  ├ engine          the only one that knows anacrolix/torrent
  │  ├ scheduler       file priorities
  │  ├ store, catalog  state on disk (JSON)
  │  ├ library, search external services and indexes
  │  └ meta, cue, flacsplit, flactag, ape, flacenc   formats
  │
internal/httpapi   HTTP: thin handlers over interfaces, UI pages (go:embed)
```

Dependencies go only downward. `httpapi` does not know `server`: it sees the `Backend` interface and
the optional interfaces next to it; `cmd/tas` plugs in `*server.Service`.

## Where to put code

| What is added | Where |
|---|---|
| An action on torrents, tracks, playlists, import | a `*server.Service` method, its own file in `internal/server` |
| Work with the torrent library | only `internal/engine`; outward — info hash, file indexes, `io.ReadSeekCloser`, `domain` types |
| A pure rule without network or disk (parsing, selection, policy) | its own package depending only on `domain`, like `seedpolicy`, `cue`, `meta` |
| An external metadata service | `internal/library`: no keys or accounts, cache in `<data>/library/`, request rate limit |
| A torrent index | an implementation of `search.Source`, registered with `search.Register` |
| A playlist link for import | an implementation of `playlistimport.Link`, registered with `playlistimport.RegisterLink` |
| A new file format for import | parsing in `internal/playlistimport` |
| New state that survives a restart | a file in `internal/store` (whole JSON, atomic replacement); if it is needed on another computer — also in `internal/backup` |
| An audio format | `meta`, `flacsplit`, `flactag`; in Go, without cgo and external programs |
| A setting | one entry in `settings` (`cmd/tas/settings.go`): key, `TAS_*` variable, default value, validation, group, label, explanation. The flag, the environment variable and the row on the «Настройки» (Settings) page appear from it by themselves |
| An HTTP route | `internal/httpapi`, next to the routes on the same topic |
| A screen or a button | HTML pages in `internal/httpapi`, no build and no third-party libraries |

Search indexes are `internal/search/sources.go`; a new one is plugged in with `search.Register`,
its test runs on `httptest` with invented answers. Readers of playlist pages go only into
`*_local.go` and `*_local_test.go` files, their data — into `testdata/local/`. These files are not
published; without them the program builds and passes tests, import by link is off.

## The path of a new feature

1. **Types.** If several packages see a type — in `internal/domain`. Errors that must
   become an HTTP code wrap `domain.ErrNotFound`, `ErrNotReady`, `ErrExists`,
   `ErrBadName`, `ErrDisabled`, `ErrUnsupported`: `httpError` itself picks 404, 409, 400, 501,
   415.
2. **Logic and test.** A `Service` method and a test for it. Everything that touches the torrent network
   is checked on an in-process swarm: `enginetest.NewSwarm` (a seeder on localhost) or
   `NewSlowSwarm` (rate-limited seeds), never on a live swarm. External HTTP services
   are replaced with `httptest.Server`. The test must fail if the checked part is removed.
3. **Background.** Long work (import, saving, fixing tags) runs in a `Service` goroutine, and
   the state is exposed for polling: the UI asks every few seconds, there are no push events.
   Periodic work — in `Housekeep` (every 30 s) or in its own loop that ends on
   `s.ctx` at `Close`.
4. **HTTP.** A handler only parses the request, calls the backend and writes JSON (`writeJSON`).
   A new group of methods — its own interface next to the routes (like `Playlists`, `Importer`):
   the handler gets it by type assertion from `Backend`, no implementation — 404 or 501.
   An optional external part (search, library, settings, backup) — a field of `httpapi.Config`;
   `nil` — the route answers 404. A GET that the UI polls answers through `writeTagged`
   (`ETag`, 304).
5. **Handler test** — with `fakeBackend` and fakes in `internal/httpapi/*_test.go`.
6. **Wiring.** In `serve` (`cmd/tas/main.go`) build the new part and pass it into
   `server.Options` or `httpapi.Config`.
7. **Interface.** Edit the HTML page. A name that appears in the interface is written the same way
   in `FEATURES.md`, `QUICKSTART.md` and `CHANGELOG.md`, in «guillemets».
8. **Documents.** A route — in `docs/API.md`; a user-visible feature — in
   `packaging/FEATURES.md`; a new user path — in `packaging/QUICKSTART.md`; a change in
   the structure — in `docs/ARCHITECTURE.md`; everything notable — in `CHANGELOG.md`.
9. **Check.** `make lint test`, `make check-public`, `make wordcheck`, a manual run
   (below).

## Fixed decisions

- No cgo, ffmpeg or libtorrent: one static binary. The player decodes the sound, the program
  serves the bytes bit-for-bit.
- Serving — a URL per track with `Range` and an M3U playlist that the player steps through. Do not go back to one
  endless stream (`ARCHITECTURE_en.md` §1).
- Tracks are read only through the engine wrapper: the request context and trimming to the file length
  (`ARCHITECTURE_en.md` §2.1). Do not enable `SetResponsive`.
- The default address is `127.0.0.1`.
- Logs and code comments — in English; the interface and documents — in Russian.
- Names of files and folders that the program makes up — in English, spaces and
  special characters are replaced with `_` (`Downloaded_tracks.m3u8`). Names given by the user,
  and names from torrents and tags — as is.

## Dependencies, licenses, publicity

- The program's license is MIT. The exception is `internal/ape`, a port of the FFmpeg decoder under
  LGPL-2.1+: its own `LICENSE` and an SPDX header in every file. Third-party code is not moved
  into the MIT part: only as a separate package with its own license.
- New dependencies — only MIT, BSD, ISC, Apache-2.0, MPL-2.0. The license texts of all
  modules are collected by `make licenses`; a module without a license file stops the release.
- The repository has no real names: of artists, albums, songs, labels, MusicBrainz IDs,
  info hashes of real torrents, index addresses. Tests and examples use only made-up ones.
  Check — `make wordcheck` (and the `pre-commit` hook).
- The public tree builds and passes tests without the files from `.gitignore`:
  `make check-public`.

## Commits, CHANGELOG, release

- Hooks once per clone: `make hooks`. They must not be bypassed.
- [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/):
  `type(scope): subject`, types `feat`, `fix`, `perf`, `refactor`, `test`, `docs`, `build`,
  `ci`, `chore`, `revert`. Subject — English, imperative mood, lowercase first letter, no
  period, line up to 72 characters. One commit — one change; each one builds, `gofmt -l .`
  is empty.
- [`CHANGELOG_en.md`](CHANGELOG_en.md) — [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
  Sections in order: «Добавлено» (Added), «Изменено» (Changed), «Исправлено» (Fixed),
  «Удалено» (Removed), «Безопасность» (Security).
  An item is one sentence about what changed for the user: no reasons, function names
  or code paths; UI names, flags, settings, API routes are allowed. Internal-only changes
  (refactoring, tests, repository documents) are not written.
- The version number is only the top entry `## [x.y.z]` in `CHANGELOG.md`; it must
  match the commits since the previous tag: breaking — major (before 1.0 — minor), `feat` —
  minor, the rest — patch.
- Release: an entry in `CHANGELOG.md` → commit → `make release` (checks, tests, the `vX.Y.Z` tag,
  build and archives in `dist/`). A released tag is not moved: a fix is a new version.

## Manual check

```
make build-windows
dist/windows_amd64/tas.exe serve -listen 127.0.0.1:8090 -bt-port 42070 -data <temporary folder>
```

- A separate port and data folder — so as not to interfere with an already running program.
- Without arguments `tas.exe` opens a window; for a run — only `serve`.
- A torrent is added with `POST /api/releases` (magnet as text), then — `curl` over the API and
  `ffprobe` on the track URL.
- ffmpeg does not open plain M3U, only HLS: playlists are checked in a player or with `curl`.
- "Does not download" — first `GET /debug/status` and the «Диагностика» (Diagnostics) page.
