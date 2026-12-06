# Changelog

Format: [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), versions: [SemVer](https://semver.org/).

## [0.60.0] — 2026-12-06

### Added

- The GitHub build imports by link to a public Spotify playlist or album:
  «Импорт плейлистов» (Import playlists) → link → «Загрузить» (Load).

## [0.59.0] — 2026-12-06

### Added

- `QUICKSTART.md` explains how to request the playlists export from Spotify and what to do with it.

### Fixed

- Release search works in the GitHub build: before, any query got «Поиск раздач выключен»
  (Release search is off).

## [0.58.1] — 2026-12-06

### Changed

- Debugging and release preparation.

## [0.58.0] — 2026-12-06

### Changed

- On a phone, a saved playlist shows «Скачать плейлист» (Download playlist) and «Копировать ссылку»
  (Copy link) instead of «В плеер» (To player); on a computer, only «В плеер» (To player) again.

## [0.57.0] — 2026-12-06

### Added

- «Копировать ссылку» (Copy link) on a saved playlist: its address can be added to a phone's player
  by hand.

### Fixed

- «Копировать ссылку» (Copy link) also works on a page opened from a phone.

## [0.56.2] — 2026-12-06

### Fixed

- A long playlist opens in the phone's player as a list of songs, not as a single radio-like entry.

## [0.56.1] — 2026-12-06

### Fixed

- A saved playlist played from a phone plays in full, not just the first song.

## [0.56.0] — 2026-12-06

### Added

- Saved playlists play from a phone: «В плеер» (To player) hands them to the phone's player, and the
  songs come from the saved folder on the computer even when the release is no longer in the cache.

## [0.55.0] — 2026-12-06

### Added

- From a phone, «В плеер» (To player) and ▶ hand the playlist to the phone's player: on Android the
  system offers to choose an app. The computer's player is no longer launched from another device.
- A page opened from another device says that the cache and «Скачать» (Download) are on the
  computer running the program.
- «Выход» (Exit) in the tray icon menu also closes the program window.

## [0.54.1] — 2026-12-05

### Fixed

- «Доступ из сети» (Network access) in «Настройки» (Settings): the local network address comes first
  with its QR code shown right away, the other addresses are collapsed into «Другие адреса»
  (Other addresses); QR codes are no longer blurry.

## [0.54.0] — 2026-12-05

### Added

- With network access, «Настройки» (Settings) shows the program's addresses and QR codes for them.

### Changed

- Only errors are written to the console and `tas.log` by default.

## [0.53.0] — 2026-12-05

### Added

- Builds for macOS 13 and later: `macos-arm64` for Apple silicon, `macos-amd64` for Intel; the
  default player is VLC from «Программы» (Applications).

## [0.52.0] — 2026-12-05

### Added

- `/debug`: how many releases are currently in the torrent client and how many are unloaded.

### Changed

- A release with nothing left to download that has seeded its share is unloaded from the torrent
  client while nobody is listening to it: many times less memory, connections and tracker requests.
- A stuck release that has received no data for 15 minutes is unloaded and retried after a random
  delay that grows with each attempt, without taking connections from others.

### Fixed

- A release no longer freezes forever if the disk refused writes for a while.
- Headers of tracks waiting for data no longer take up memory in advance.

### Security

- The torrent library is updated: a corrupted `.torrent` or metadata from a peer no longer crashes
  the program.
- Cover art and artist photos are served only if they are images.
- A backup that unpacks to more than 2 GB is not restored.

## [0.51.1] — 2026-12-05

### Added

- `QUICKSTART.md`: what is needed to run the program — system, memory, disk, network, player.
- A `SHA256SUMS` file with checksums of the release archives.

### Fixed

- A release that failed to write a piece to disk no longer stops downloading forever, and saving
  songs from it no longer wastes CPU.

### Security

- Libraries with known vulnerabilities are updated; the program is built with Go 1.27.4.

## [0.51.0] — 2026-12-05

### Added

- `FEATURES.md` — all program features by section: in the archive and on the «Возможности»
  (Features) tab of the «О программе» (About) window.

### Changed

- «Быстрый старт» (Quick start) is shortened to launching, first steps, import, settings and backup.

## [0.50.0] — 2026-12-05

### Added

- Import progress is shown next to the playlist in the list on the left.
- The «Импорт» (Import) page has a «Новый импорт» (New import) button.

### Changed

- Labels, tooltips and messages are rewritten to be short and consistent; «Качается» (Downloading)
  is now «Загрузки» (Downloads), «Вам может понравиться» (You may like) is «Рекомендации»
  (Recommendations), «Починить теги» (Repair tags) is «Исправить теги» (Fix tags).
- Settings have clearer names: «Папка данных» (Data folder), «Режим загрузки» (Download mode),
  «Норма отдачи (ratio)» (Seeding ratio) and others.
- Messages at the bottom of the window disappear after a few seconds.

### Fixed

- After an import starts, the page no longer sends you to look for progress where there is none.
- Dragging a `.torrent` into the window expands the add field.
- Track counts use the correct word form: «1 трек» (1 track), «3 трека» (3 tracks).

## [0.49.2] — 2026-12-04

### Fixed

- There is now only one program window: in 0.49.1 clicking the icon or starting again still opened
  a new one.

## [0.49.1] — 2026-12-01

### Fixed

- Clicking the icon or starting `tas.exe` again no longer opens a second window: an open window
  comes to the front, a minimized one is restored.

## [0.49.0] — 2026-12-01

### Added

- A notification area icon: a click opens the window, the menu has «Открыть» (Open), «Открыть в
  браузере» (Open in browser) and «Выход» (Exit).

### Changed

- Double-clicking `tas.exe` no longer opens a black console window; the program runs until it is
  stopped with «Выход» (Exit).

## [0.48.0] — 2026-12-01

### Changed

- Double-clicking `tas.exe` opens the page in a separate window without tabs or an address bar
  (Edge or Chrome); closing the window does not stop the program.

## [0.47.0] — 2026-11-18

### Added

- If the program crashes, the cause and stack trace are written to `crash.log` in the data folder;
  this file is not cleared on startup.

## [0.46.0] — 2026-11-16

### Added

- «Найти другой релиз» (Find another release) on a playlist song asks what to do with this version:
  remove it from the playlist, keep it (the found one goes right after it) or move it to another
  playlist.
- `POST /api/playlists/{name}/replace` accepts `keep` and `to`.

## [0.45.0] — 2026-11-12

### Changed

- «Вам может понравиться» (You may like) shows shelves instead of a list: «Для вас» (For you)
  (similar to several of your artists at once) and «Похоже на …» (Similar to …) for each; artists
  have a photo from Deezer, a click opens the discography; `/api/recommendations` also returns the
  shelves (`shelves`).

## [0.44.0] — 2026-11-12

### Added

- «Резервная копия» (Backup) in «Настройки» (Settings): «Скачать копию» (Download backup) returns a
  zip with the release queue and their .torrent files, playlists, imports and the release library;
  «Загрузить и перезапустить» (Upload and restart) puts such a backup in place of the previous data,
  which moves to `replaced-…` in the data folder.
- After a backup is uploaded, playlist songs whose files are missing from the saved folder are
  downloaded again; routes `GET` and `POST /api/backup`.

## [0.43.0] — 2026-11-12

### Added

- Import songs that were not found because releases gave no metadata, time ran out or search failed
  are searched again automatically after a day — up to seven times; «Искать снова» (Search again)
  restarts the count.

### Changed

- From a discography, a song is taken from the album named in the list, not from the first one
  that matches.

### Fixed

- The startup splash screen spins even when animation is turned off in the system.

## [0.42.0] — 2026-11-12

### Added

- Not-found songs of finished imports go into their playlists automatically when a release with them
  enters the program: added by hand or found by another import.

### Changed

- A song unknown to MusicBrainz and Deezer is still searched on the indexes: by the album from the
  file, then by the artist.
- At the end of an import, not-found songs are searched again among saved songs, the cache and the
  release library: a release taken later for another song may contain them.

### Fixed

- A cached release that the import tried for a song and did not take no longer returns to the
  queue.

## [0.41.1] — 2026-11-06

### Fixed

- Importing again into a playlist whose import is still running no longer creates a second job: new
  songs are added to the same one without duplicates; previously duplicated jobs merge on startup.
- An import that has gone through all songs stays «готово» (done) and does not start over after a
  restart.
- A song that cannot be found is searched for no longer than 5 minutes and goes to the not-found
  list instead of holding up the whole import.

## [0.41.0] — 2026-11-06

### Changed

- Import takes songs of one artist from one release: songs from one album from the album release,
  songs from two or more albums from a discography; missing ones are searched by album.

## [0.40.1] — 2026-11-05

### Fixed

- In «Настройки» (Settings) the folder is called «Папка сохранённого» (Saved folder), and its
  description says what it holds: playlist songs, the playlists themselves and downloaded releases.
- «Быстрый старт» (Quick start) describes the playlist icons, moving a song, «Найти другой релиз»
  (Find another release), the «Импорт» (Import) page and the startup splash screen.

## [0.40.0] — 2026-11-05

### Changed

- Recommendations are also built from the artists of songs in playlists, including imported and
  not-found ones; these artists no longer appear in recommendations.

## [0.39.0] — 2026-11-05

### Added

- While the program is loading, the browser immediately shows a splash screen, which is replaced by
  the regular page once loading finishes.

## [0.38.0] — 2026-11-04

### Added

- A playlist song has «Переместить в другой плейлист…» (Move to another playlist…) (with
  confirmation) and «Найти другой релиз» (Find another release): a version from an album or single,
  not live and not a compilation, takes the old one's place.
- `POST /api/playlists/{name}/move` and `POST /api/playlists/{name}/replace`.

### Changed

- Playlist buttons are icons next to the name: rename, delete, repair tags; deleting asks for
  confirmation.

### Fixed

- Import no longer takes a song from a live album or a live folder when the track name does not show
  it, and does not take acoustic, instrumental, remix or demo versions unless asked.

## [0.37.0] — 2026-11-04

### Added

- A release library in the data folder (`releases/`): releases found by search and added by hand,
  with songs when known; import looks for a song there first and only then in the indexes.
- A release's `.torrent` is kept after the release is removed from the cache (up to 64 MB in total,
  oldest go first): import adds a release from the library right away, without waiting for metadata.

### Changed

- Import no longer tries releases already known not to contain the song, and tries those that did
  not respond before last.

## [0.36.0] — 2026-11-04

### Added

- The «Импорт» (Import) page (`/imports`, link in the header): for each imported playlist — how many
  songs were found, not found and saved, and the not-found songs with the reason.
- Searching for not-found songs again: «Искать снова» (Search again) on a song, «Искать ненайденные
  снова» (Search not found again) on a playlist, «Продолжить» (Continue) on a stopped import
  (`POST /api/import/{id}/retry`).

### Changed

- Imports are no longer shown in the playlist list; the playlist itself has a line with a link to
  the «Импорт» (Import) page.
- The «← На главную» (← Home) button on the «Качается» (Downloading) and «Диагностика» (Diagnostics)
  pages is the same as in «Настройки» (Settings).

### Fixed

- On the «Качается» (Downloading) page the file count uses the correct word form: «0 файлов»
  (0 files), not «0 файла».

## [0.35.1] — 2026-11-04

### Fixed

- Importing again into the same playlist replaces the previous import's summary instead of adding
  another line; accumulated duplicates are removed on startup.
- The playlist list shows only the running import and the number waiting; the summary of an import
  with not-found songs is in the playlist itself.

## [0.35.0] — 2026-11-04

### Changed

- When the cache is full, releases that have never been played are evicted first: those taken by
  import or «+» for individual songs. Saved songs stay.

## [0.34.1] — 2026-11-04

### Fixed

- A song from a rip whose tracks are in a different order than in the MusicBrainz release no longer
  gets the title, number and lyrics of a neighboring song: a track with the same title is looked for
  first.
- In saved song names, `?` and `*` are removed instead of replaced with `_`.

## [0.34.0] — 2026-11-04

### Added

- A «Починить теги» (Repair tags) button on a playlist (`POST /api/playlists/{name}/fix`): for
  already saved FLAC songs it adds lyrics to the tags and `.lrc` and removes rip links from the tags.

### Changed

- All rip tags containing a link are removed from a saved song, not only comments and descriptions.

## [0.33.1] — 2026-11-04

### Fixed

- A track added to a playlist while the release was a single image file no longer fails with
  «the track is gone from the release» once the image is split by CUE: its tracks are saved.
- A saved FLAC song gets a `LYRICS` tag with the lyrics, not only an `.lrc` next to it.
- Rip comments and descriptions with links are removed from a saved song.

## [0.33.0] — 2026-11-03

### Added

- The «Качается» (Downloading) page (`/downloads`, link in the header): files being downloaded now
  with progress, speed and reason, and releases waiting for metadata; it refreshes only while open.
- `GET /api/releases?brief=1` — releases without tracks and albums, for polling; a release has a
  `rev` field that grows when its tracks or albums change. List responses support `ETag` and 304.
- `GET /debug/pprof/` — Go profiles for investigating CPU and memory load.

### Changed

- Release files are kept open instead of being opened and closed for every 16 KB chunk: on Windows
  this ate almost all CPU while downloading and seeding.
- The main page polls the daemon more lightly: releases without tracks every 3 s, imports every
  10 s. The «Качается» (Downloading) tab is removed from the main page: it is a separate page.
- A release from which import saved a song leaves the queue: it seeds by the general rules and gives
  way when the cache is full. Releases outside the queue keep no more than 8 connections.
- API responses are not indented.

### Fixed

- Releases left in the queue by imports in earlier versions are removed from it on startup (added
  during import, never played, with a saved song): because of them the cache could not evict
  anything and downloaded their first tracks ahead of time.

## [0.32.0] — 2026-11-03

### Added

- A «Качается» (Downloading) tab on the left: files being downloaded now with progress, speed and
  reason (for the player, to a playlist, the whole release), and releases waiting for metadata.
- `GET /api/downloads` — the same in JSON.
- A «На главную» (Home) link on the «Диагностика» (Diagnostics) page.

### Changed

- The «Кэш … ratio» (Cache … ratio) line moved from the «Очередь» (Queue) tab to the status bar at
  the bottom right.

## [0.31.1] — 2026-11-03

### Fixed

- Playlist import again searches compilations on which the library knows the song; if the
  compilation is not on the indexes, the search continues through the artist's releases.

## [0.31.0] — 2026-11-03

### Added

- Playlist import: if a song is not on the releases of its albums, it is searched among all of the
  artist's releases — any edition or discography; the album no longer matters.

### Changed

- Playlist import does not take live recordings: neither albums marked live, unplugged, concert,
  bootleg, nor such tracks; compilations are not searched.

## [0.30.3] — 2026-11-03

### Changed

- Playlist import: releases of one album are tried at the same time and wait for metadata up to
  90 seconds instead of 45 one by one; the same release is no longer tried twice.
- An index that answered «429 Too Many Requests» is not queried for ten minutes.

## [0.30.2] — 2026-11-02

### Fixed

- Playlist import survives a program restart: after startup it continues from the song where it
  stopped, and finished imports stay in the list under the playlists.

## [0.30.1] — 2026-11-02

### Fixed

- Playlist import: the listening history from a service data export was treated as empty and not
  shown.
- Playlist import: a release whose name lacks the artist was rejected as «песни в ней нет» (song not
  in it) even though the song was there; a track named «Исполнитель - Песня» (Artist - Song) was
  not recognized either.
- A saved track got the artist and album from the release name if the file's tags had not been read
  yet: now the folder, tags and playlist name come from the file's tags.

## [0.30.0] — 2026-10-18

### Changed

- In «Импорт плейлистов» (Playlist import) several links can be pasted at once, one per line: all
  playlists are read together.

## [0.29.0] — 2026-10-18

### Added

- «Импорт плейлистов» (Playlist import): from a streaming service data export (zip or the JSON
  files from it), from CSV, M3U, «исполнитель — песня»
  (artist — song) lines and by a link to a public playlist; songs are searched and saved to the
  playlist in the background, not-found ones are listed. API `POST /api/import/parse`,
  `/api/import/link`, `/api/import`, `GET /api/import`.

## [0.28.2] — 2026-10-14

### Added

- MIT license. The archives include the license texts of the program and all libraries.

### Changed

- Release search uses the indexes built into the build. Without them — «Поиск раздач выключен»
  (Release search is off).

## [0.28.1] — 2026-10-14

### Fixed

- «О программе» (About) shows tables.
- «Быстрый старт» (Quick start) describes playlists, «Скачать» (Download) and the right column.

## [0.28.0] — 2026-10-14

### Added

- An «О программе» (About) button with the tabs «О программе» (About), «Быстрый старт» (Quick
  start), «Изменения» (Changes), «Журнал» (Log); API `GET /api/about/{quickstart|changelog|log}`.

## [0.27.0] — 2026-10-14

### Changed

- The «Скачанные треки» (Downloaded tracks) playlist file is now `Downloaded_tracks.m3u8`; the old
  one is deleted on startup.

## [0.26.1] — 2026-10-14

### Changed

- The warning on a song from an image is shorter.

## [0.26.0] — 2026-10-14

### Added

- A song from an APE+CUE image can be saved: it is written as a separate FLAC, audio bit for bit.
- The «+» menu on a song from an image warns that the song will be cut out and offers «Искать
  раздачу по трекам» (Search for a release with tracks); WavPack, TTA and WAV images — search only.

## [0.25.0] — 2026-10-14

### Changed

- «+» on a track opens the playlist menu: save to a playlist, «Новый плейлист…» (New playlist…) or
  «Только сохранить» (Save only).
- A saved song shows ✓ with the same menu instead of «+»; playlists containing the song are marked
  «✓ уже здесь» (✓ already here).
- Playlists on the left are ordered by when they were last opened in the player, «Скачанные треки»
  (Downloaded tracks) last.
- «Скачанные треки» (Downloaded tracks) shows songs not in your playlists; «Показать все
  сохранённые» (Show all saved) shows all.
- «Очередь в плеер» (Queue to player) moved to «Вся очередь» (Whole queue); while nothing is
  playing, there is no bottom bar.
- API: a playlist has a `played_at` field.

## [0.24.0] — 2026-10-14

### Added

- A «История» (History) tab: the last 50 searches, repeat with a click, «Очистить» (Clear).
- Clicking the bottom bar shows the release that is playing.

### Changed

- The page has three columns: «Плейлисты» (Playlists), «Очередь» (Queue), «История» (History) on the
  left, search or a playlist in the middle, what is playing on the right; at the bottom, a bar with
  the song's progress.
- The «Очередь» (Queue) on the left is compact: release, download and upload speed, ▶ to the player.
- On the right, the playing song has cover art, tags, a MusicBrainz link and «+» to a playlist.

## [0.23.0] — 2026-10-14

### Added

- Playlists: «Скачанные треки» (Downloaded tracks) and your own — create, rename, delete, reorder,
  «В AIMP» (To AIMP).
- The «+» button on a track saves a single song to the folder
  `<Жанр>\<Исполнитель>\<Год> - <Альбом>` with tags, cover art and `.lrc`.
- Playlists are `.m3u8` files in the saved folder and open in any player without the daemon.
- Deleting a song from «Скачанные треки» (Downloaded tracks) deletes its file and removes it from all
  playlists.
- API: `/api/playlists`.

### Changed

- «Сохранить себе» (Save for me) on a release is now «Скачать» (Download): the release is stored as
  is, without added tags.

## [0.22.3] — 2026-10-14

### Changed

- Songs already in added releases come first in the search results.

## [0.22.2] — 2026-10-14

### Fixed

- After the daemon restarts, an open tab reloads itself instead of running old code.

## [0.22.1] — 2026-10-14

### Fixed

- A query that is a song title shows songs by all artists, not just the band of the same name.
- «Уже есть» (Already have) compares the artist too, not only the title.

## [0.22.0] — 2026-10-14

### Added

- Song search by title, «исполнитель — название» (artist — title) or a line from a video title; the
  found song is shown with its albums.
- The album button searches for album and discography releases; the song is highlighted in the
  release card.
- «Уже есть» (Already have): a song from added releases, straight to the player.
- API: `GET /api/songs?q=`, `POST /api/player?release=…&file=N[&n=M]`.

### Fixed

- A search that answers later no longer overwrites the results of the next one.

## [0.21.2] — 2026-10-14

### Changed

- The hint under the lyrics is hidden under «Текст отстаёт или спешит?» (Lyrics behind or ahead?).

## [0.21.1] — 2026-10-14

### Changed

- The hint under the lyrics is shorter.

## [0.21.0] — 2026-10-14

### Added

- Release quality labels in search: bit depth and sample rate, audio source, edition, rip log, image
  or tracks.
- A «Первыми» (First) choice in search: more seeds, CD 16-bit or Hi-Res 24-bit; in the API
  `prefer=cd|hires`.
- Bit depth and sample rate from FLAC and APE headers: a track has `bits` and `rate`, the card shows
  «FLAC 24/96».

## [0.20.2] — 2026-10-14

### Fixed

- On a slow release the player no longer skips track after track: the playing track downloads first.

## [0.20.1] — 2026-10-13

### Added

- `CHANGELOG.md` is included in the program archive.

## [0.20.0] — 2026-10-13

### Added

- Similar artists in the discography; a click opens their discography.
- «Вам может понравиться» (You may like): artists similar to those whose releases you have.
- API: `GET /api/artists/{mbid}/similar`, `GET /api/recommendations`.

### Fixed

- An artist search with a query that names nobody no longer finds an unrelated artist.

## [0.19.0] — 2026-10-13

### Added

- «Сохранить себе» (Save for me) adds missing tags, lyrics, cover art, `.lrc` and `cover.jpg` to the
  copy; the audio does not change.
- The «Теги в сохранённое» (Tags in saved files) setting (`-save-tags`, default `on`); `off` — a
  byte-for-byte copy.

## [0.18.0] — 2026-10-13

### Added

- Lyrics from LRCLIB: clicking a track shows its lyrics.
- «Сейчас играет» (Now playing): track, time and lyrics with the current line highlighted, ±2 s
  adjustment.
- API: `GET /api/lyrics/{hash}/{file}[?n=]`, `GET /api/playing`.

## [0.17.0] — 2026-10-13

### Added

- Artist discography from MusicBrainz: releases by section with cover art and «Искать раздачи»
  (Search releases) for each album.
- API: `GET /api/artists?q=`, `GET /api/artists/{mbid}`.

## [0.16.2] — 2026-10-13

### Fixed

- On a slow release the player no longer skips to the next track after 10–40 s.

## [0.16.1] — 2026-10-13

### Changed

- The archive includes `QUICKSTART.md` instead of `README.txt`.

## [0.16.0] — 2026-10-13

### Added

- A «Настройки» (Settings) page (`/settings`): all settings with descriptions, «Сохранить» (Save)
  and «Перезапустить» (Restart).
- If the daemon does not start with the new settings, it starts with the previous ones and reports
  the reason.
- `tas.exe` without arguments starts the daemon and opens the page in a browser.
- Program archives for Windows and Linux.
- `GET /api/health` returns `started` — the start time.

### Changed

- Data, saved files and `settings.json` are in the program folder by default.
- The `tas.log` log is appended to on a restart from the page instead of starting over.

## [0.15.1] — 2026-10-13

### Changed

- The fuzzy search notice is shorter: «Точно так не нашлось. Ниже похожие:» (No exact match.
  Similar below:).

## [0.15.0] — 2026-10-13

### Added

- Fuzzy release search: if nothing matches exactly, the query is repeated relaxed, tolerating typos;
  the API has a `loose` field.

## [0.14.0] — 2026-10-13

### Added

- Artists by genre, most listened first; a «Сборники» (Compilations) tab.
- API: `GET /api/genres`, `GET /api/genres/artists?genre=…`, `GET /api/genres/compilations?genre=…`.

## [0.13.0] — 2026-10-12

### Added

- Background splitting of an album from an image: moving to the next track is instant.

### Fixed

- A track from the middle of a FLAC+CUE image no longer takes minutes to open.

## [0.12.1] — 2026-10-12

### Changed

- Search labels seeds and leechers; a release without seeds is shown in red.

### Fixed

- A freshly added discography plays instead of skipping from track to track.

## [0.12.0] — 2026-10-11

### Changed

- Search results are grouped: «Дискографии» (Discographies), «Альбомы по годам» (Albums by year),
  «Без года» (No year).
- The `/api/search` response has `year` and `discography` fields.

## [0.11.0] — 2026-10-11

### Added

- Release search in the UI: format, Hi-Res, size, seeds and «Добавить» (Add); a «только lossless»
  (lossless only) checkbox.
- `GET /api/search?q=…&lossless=1`, flag `-search on|off` (`TAS_SEARCH`).

## [0.10.0] — 2026-10-11

### Added

- Albums from MusicBrainz: cover art, year, type, genres and track durations.
- `GET /api/covers/{mbid}`, an `albums` field on a release, flag `-library on|off` (`TAS_LIBRARY`).

## [0.9.2] — 2026-10-11

### Added

- HTTP API description.

## [0.9.1] — 2026-10-11

### Fixed

- «В AIMP» (To AIMP) also works with a relative data folder.

## [0.9.0] — 2026-10-11

### Added

- Open in a player: the daemon finds foobar2000, AIMP or VLC (or `-player`); «В AIMP» (To AIMP)
  buttons, `tas add -play`, `POST /api/player[?release=...]`.

## [0.8.0] — 2026-10-11

### Added

- «Сохранить себе» (Save for me): the release is downloaded in full and copied to `-saved-dir`;
  undo with «Не сохранять» (Don't save).
- API: `POST` and `DELETE /api/releases/{infohash}/save`.

## [0.7.0] — 2026-10-11

### Added

- Log to the file `<data>/tas.log`.
- The last track of an APE image has a duration.

### Fixed

- APE image tracks in VLC no longer repeat the beginning at the junction.

## [0.6.0] — 2026-10-11

### Added

- Track duration, title and artist from FLAC headers.

## [0.5.0] — 2026-10-11

### Added

- Tracks from FLAC images are served as separate FLAC files for any player
  (`/c/{infohash}/{file}/{номер}/…`).

## [0.4.0] — 2026-10-11

### Added

- Single-file albums are split into tracks by `.cue` (in VLC).
- In the web UI such tracks show duration instead of size.

## [0.3.1] — 2026-10-10

### Added

- The `-readahead` flag (`TAS_READAHEAD`, default `4M`).

### Fixed

- Single-file albums are no longer downloaded in full, and seeking in them no longer stalls.

## [0.3.0] — 2026-10-10

### Added

- Web UI at `http://127.0.0.1:8080/`: add a magnet or `.torrent`, queue, tracks, playlists,
  deletion.

## [0.2.2] — 2026-10-10

### Added

- A diagnostics page `GET /debug` and the same in JSON — `GET /debug/diag`.

### Changed

- A peer added by hand is marked with the source «вручную» (manual).

## [0.2.1] — 2026-10-10

### Added

- `GET /debug/status` — torrent client state: peers, speeds, piece map.

### Fixed

- On releases with large pieces, the next tracks are no longer downloaded almost entirely in advance.

## [0.2.0] — 2026-10-10

### Added

- The queue and releases survive a restart.
- Downloaded/uploaded counters and ratio in `GET /api/releases`.
- Seeding policy: `-seed-ratio`, `-seed-max-time`, `-seed-idle`.
- Cache limit `-cache-limit`, 20 GB by default; releases in the queue are not deleted.
- `DELETE /api/releases/{infohash}` removes from the queue, `?purge=1` deletes the files.

### Changed

- Release files are stored in `<data>/<infohash>/<имя>`.

## [0.1.1] — 2026-10-10

### Added

- The log records the player's `User-Agent` when a track is opened.

### Fixed

- AIMP opens a playlist as tracks, not as a single stream: playlists are served as `.m3u`.

## [0.1.0] — 2026-10-10

### Added

- The `tas serve` daemon on `127.0.0.1:8080`: each track at its own URL with `Range`.
- Playlists: an album — `/p/r/<infohash>.m3u8`, the queue — `/p/queue.m3u8`.
- `tas add` adds a magnet link or `.torrent` to a running daemon.
- Download modes `listened` and `album`.
- Queue REST API: `GET/POST /api/releases`, `GET/DELETE /api/releases/{infohash}`, `/api/health`.
- Speed limits `-download-limit`, `-upload-limit`; flags can also be set via `TAS_*` or `.env`.

### Fixed

- The tail of a track no longer captures the start of the next file.
- A piece shared at the boundary of two files no longer loses priority.

### Removed

- The old single concatenated stream (`/stream`).
