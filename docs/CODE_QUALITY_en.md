# Code quality

What the code is checked with, what the last check showed and how much the program takes while running.
State as of v0.52.0, 2026-12-05.

## Checks

`make audit` runs everything in Docker: the machine needs only Docker. Each check runs in its own
container with a pinned version. Findings do not stop the run: the report of each check
goes to `reports/<check>.txt`, exit codes and timings — to `reports/summary.txt`.

| Check | Tool | What it looks for |
|---|---|---|
| `format` | `gofmt` | unformatted files |
| `vet` | `go vet` | suspicious constructs |
| `modules` | `go mod verify`, `go mod tidy -diff` | modified modules in the cache, extra and missing lines in `go.mod` |
| `test` | `go test -race -shuffle=on`, coverage | bugs, data races, dependence on test order |
| `coverage` | `go tool cover` | coverage by function |
| `lint` | golangci-lint 2.15 (`.golangci.yml`) | errcheck, staticcheck, unused, gosec, errorlint, bodyclose, noctx, gocyclo, etc. |
| `vuln` | govulncheck 1.10 | known vulnerabilities in code that is actually called |
| `deadcode` | deadcode (x/tools 0.53) | functions unreachable from `main` and tests |
| `trivy` | trivy 0.77 | module vulnerabilities by `go.mod`, secrets in files, configuration errors |

Quick checks without Docker — `make lint test`; before a release `make release` runs them
itself, together with `make check-public` and `make wordcheck`.

## Result of the last check

Run of 2026-12-05 on the commit before the 0.52.0 release, Linux.
In parentheses — the run before 0.51.1.

| Check | Result |
|---|---|
| `format`, `vet`, `modules` | clean |
| `test` | 19 packages of 20 passed; in `internal/server` — only the `Engine.Narrow` race (below) |
| `coverage` | 72% of statements |
| `lint` | 0 issues (440) |
| `vuln` | 0 vulnerabilities (1) |
| `deadcode` | only the expected: the `*_local.go` hook points |
| `trivy` | 0 vulnerabilities (1 of medium severity); no secrets |

## Findings and what was done with them

### Fixed in v0.52.0

- **Memory.** There was no leak: memory grew with the number of torrents in the torrent client, about 4 MB per
  torrent. Now the client holds only the torrents needed right now; unneeded and stuck ones
  are unloaded (`docs/ARCHITECTURE_en.md` §2.5.1). Reading headers no longer holds the whole buffer
  while waiting for data.
- **GO-2026-6894.** anacrolix/torrent 1.62.0: recursion in the bencode decoder and other crashes from
  received data are fixed. Its bugs are also worked around in the engine: a reader that spins
  when downloading is disallowed, and a download that stalls when a verified piece frees a slot
  (§2.1). The hang after thousands of consecutive write errors is fixed by the library itself in 1.62.0.
- **XSS via the cover.** The cover and the artist photo come from third-party sites and were served with
  a type sniffed from the content: a page from there would have opened as a page of the program. Now only
  an image is served, with `nosniff` (gosec G705).
- **Unpacking a backup.** Without a limit a backup could fill the disk; now no more than
  2 GB, a file is cut to the size from the archive (gosec G110).
- **Linter.** errorlint, staticcheck, ineffassign, unused, errcheck (delete and save errors
  bypassed the log, tests did not check JSON parsing), noctx, bodyclose — fixed.
  gocyclo: `ape.Open`, `run`, `importOne`, `saveTrack` are split; the parsing of `ape.Open` before and after
  matched on 13 sample files and 200 thousand corrupted headers.

### Excluded in `.golangci.yml`, with the reason

| Rule | Where | Why |
|---|---|---|
| gosec | tests, `enginetest`, `flactest` | test code does not meet an attacker |
| gosec G115 | codecs (`ape`, `flacsplit`, `flacenc`, `flactag`, `meta`) | bit arithmetic within the format limits, checked against reference decoders |
| gosec G301/G302/G306 | everywhere | user folders: the player reads saved items, the usual 0644/0755 with umask |
| gosec G401/G501/G505 | everywhere | MD5 in the FLAC STREAMINFO, SHA-1 for ETag and cache keys — not protection |
| gosec G404 | everywhere | `math/rand` picks ports and wait jitter |
| gocyclo | tests | a test is a top-down scenario |
| errcheck | `binary.Write`, `ResponseWriter.Write` | writing to a buffer does not fail; there is nothing to tell a client that has left |

Single places are marked with `//nolint` with the reason where they are.

### Remaining

| Finding | Severity | What to do |
|---|---|---|
| Data race: `Engine.Narrow` changes the piece limit in the client config, which the library reads under its own internal lock | low: one aligned word, no consequences on amd64 and arm64 | the library has no API for the limit (1.62.0); propose one to them |
| deadcode: `search.Register`, `playlistimport.RegisterLink` | none: they are called by `*_local.go` files, which are not in the public tree | — |

## Tests

Statement coverage by package (`make audit`, `reports/coverage.txt` — by function):

| Package | Coverage | Package | Coverage |
|---|---|---|---|
| `search` | 93% | `playlistimport` | 79% |
| `cue` | 92% | `flactag` | 79% |
| `flacsplit` | 90% | `backup` | 78% |
| `flacenc` | 88% | `engine` | 76% |
| `library` | 88% | `player` | 74% |
| `seedpolicy` | 87% | `httpapi` | 72% |
| `meta` | 87% | `version` | 70% |
| `catalog` | 87% | `store` | 67% |
| `scheduler` | 84% | `ape` | 45% |
| `server` | 83% | `cmd/tas` | 33% |

`ape` is a decoder port: tests compare the sound on samples, rare compression modes are not covered.
`cmd/tas` — startup, window and icon: checked by hand.

Tests that go to the torrent network bring up a seeder in the same process on localhost
(`enginetest.NewSwarm`); external HTTP services are replaced with `httptest`. The tests do not
require a live network.

## Measurements

Windows 11; v0.51, `tas serve` with a separate data
folder. CPU — average over the measurement window, in percent of one core; memory — working set
(for the window — private memory of all Edge processes, since their working set counts shared pages
several times).

| What | Window, s | CPU, avg. | CPU, peak | Memory |
|---|---|---|---|---|
| `tas`, nothing added | 20 | 0.5% | 3% | 25 MB |
| `tas`, a discography torrent just added (reading headers) | 30 | 4.5% | 23% | 41 MB |
| `tas`, serving a track at FLAC speed (130 KB/s) | 60 | 0.9% | 9% | 42 MB |
| `tas`, a track downloading at swarm speed | 30 | 1.4% | 14% | 41 MB |
| `tas`, an interface page open (polling every 3 s) | 20 | 0.8% | 3% | 43 MB |
| interface window, Edge headless, after warm-up | 30 | 8.8% | 50% | 246 MB |
| AIMP 5, playing FLAC over HTTP | 45 | 3.9% | 38% | 48 MB |
| `tas` v0.49.2 with about 300 torrents, 4 hours of running | — | — | — | 1.2 GB |
| `tas` v0.52.0, the same queue of torrents (without files), 25 minutes, most of them unloaded | 60 | 6% | — | 250 MB |

Before v0.52 memory grew with the number of torrents in the client, about 4 MB per torrent: of a 480 MB heap with
about 300 torrents, 225 MB was piece state, and about 15 thousand more goroutines were held by trackers and
DHT. In v0.52 the client holds only the torrents needed right now, and the library 1.62.0 itself is lighter: 139
torrents in the client — 147 MB of heap versus 509 MB on 1.58.1. The same queue has 700 goroutines.

Sizes of v0.52: `tas.exe` — 33.7 MB, `tas` (Linux) — 32.8 MB, Windows archive — 17.5 MB,
Linux — 17.0 MB. In v0.51 they were 25.7 and 14.0 MB: anacrolix/torrent 1.62.0 pulls in more
dependencies.

Code — about 30 thousand lines of Go, of which 9.8 thousand are tests; 143 `.go` files; interface
pages — 2.8 thousand lines of HTML. Modules in the binary — 78, all under MIT, BSD, ISC,
Apache-2.0 or MPL-2.0 (`make licenses`).
