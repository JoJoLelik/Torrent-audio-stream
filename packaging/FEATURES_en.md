# tas — features

What the program can do, by section. How to start: `QUICKSTART.md`; what changed in the latest
versions: `CHANGELOG.md`.

## Listening

- A track plays before the album is downloaded: the player gets it by a link, seeks by itself,
  the rest is downloaded in the background.
- The sound is not re-encoded: the player gets the files bit for bit and processes them with its
  own DSP chain.
- AIMP, foobar2000 and VLC are found automatically. The «В AIMP» (To AIMP) button (or
  «В foobar2000» (To foobar2000), «В VLC» (To VLC)) opens a torrent, the whole queue, a playlist or
  a song continuing through the album.
- Any other player: via the link to the queue playlist, «Копировать ссылку» (Copy link) or
  «Скачать .m3u» (Download .m3u) at the top of the page.
- An album as one file (FLAC or APE with `.cue`) is split into tracks for any player.
- What is playing is downloaded, plus a few next tracks. In `album` mode, queue torrents are
  downloaded in full.
- «Сейчас играет» (Now playing): cover, tags, time and song lyrics with the current line
  highlighted. «Синхронизация текста» (Lyrics sync): shift by ±2 s or by clicking a line.
- Lyrics of any song in a torrent: by clicking the track.

## Search

- Torrent search in the connected indexes: format, bit depth and sample rate, source (CD, vinyl,
  web), edition, rip log, image or tracks, seeders, size. The «только lossless» (lossless only)
  filter, the «Сначала» (First) order: more seeders, CD 16 bit or Hi-Res 24 bit. No exact
  matches: similar ones are shown.
- Song search by title or "artist — song": the albums it is on, and «Уже есть» (Already have):
  the song from added torrents, straight to the player.
- Artist and discography from MusicBrainz: albums, EPs, live albums, compilations, singles with
  covers and years; «Искать раздачи» (Search torrents) for an album, «Искать дискографии» (Search
  discographies) for an artist.
- Similar artists in the discography.
- «Рекомендации» (Recommendations): selections of artists similar to those in the queue and
  playlists.
- «Поиск по жанрам» (Search by genre): artists and compilations with one or more genres, the most
  listened first.
- «История» (History): the last 50 searches.

## Torrents

- Adding by magnet link, by a `.torrent` file (with a button or by dragging it into the window) or
  with the «Добавить» (Add) button in the search results.
- Queue: download progress, speed, peers, ratio; «Убрать из очереди» (Remove from queue),
  «В очередь» (To queue), «Удалить с диска» (Delete from disk).
- The torrent's albums are matched against MusicBrainz: cover, year, type, genres, durations.
- «Скачать» (Download): the whole torrent into the saved folder, with the original file names.
- What was downloaded is seeded until the upload ratio, time limit or idle limit is reached. The
  cache is limited, the excess is deleted automatically; the queue is not touched.
- The queue, counters and torrents survive a restart.

## Playlists

- «+» next to a track: the song is saved to the saved folder (`Genre\Artist\Year - Album`) and
  added to a playlist. Missing tags, cover and lyrics are
  added, with `.lrc` and `cover.jpg` next to it; the sound is not changed.
- A song from a FLAC or APE image is saved as a separate lossless FLAC.
- Playlists are `.m3u8` files in the saved folder: they open in any player, even without the
  program.
- Creating, renaming, deleting, song order, moving a song to another playlist.
- «Найти другой релиз» (Find another release): if a live or other version turned up, the one found
  takes the place of the old one or goes right after it.
- «Исправить теги» (Fix tags): song lyrics into the tags, without rip links in the comments.
- «Скачанные треки» (Downloaded tracks): all saved songs; deleting from there deletes the file.

## Importing playlists

- Sources: a Spotify data export (zip, `Playlist1.json`, `YourLibrary.json`, listening
  history), links to public Spotify playlists and albums (up to 100 songs each), CSV, M3U,
  "artist — song" text.
- Each song is searched in MusicBrainz and on the indexes and saved to the playlist. Songs by one
  artist are taken from one torrent. Live versions, remixes and demos are not taken unless the
  song itself names them.
- Runs in the background and survives a restart. Progress is next to the playlist in the list;
  the «Импорт» (Import) page has the songs not found with the reason, «Повторить» (Retry),
  «Продолжить» (Continue).
- What was not found is searched again after a day, up to seven times, and goes into the playlist
  by itself when a torrent with that song appears.

## Program

- Windows: an application window and an icon in the notification area; starting it again opens
  the same window. Linux and macOS: a page in the browser, the program runs in a terminal.
- «Настройки» (Settings): all parameters with explanations, «Сохранить» (Save) and
  «Перезапустить» (Restart). If the program does not start with the new settings, it runs with the
  previous ones and shows the reason.
- «Резервная копия» (Backup): queue, playlists, imports and the torrent library as one zip;
  «Восстановить» (Restore) puts a backup in place.
- «Загрузки» (Downloads): what is downloading now, for what and at what speed.
- «Диагностика» (Diagnostics): peers, address sources, who is choking the upload and why a torrent
  is not downloading.
- «О программе» (About): quick start, features, changes, log.
- The `tas.log` log and `crash.log` with the crash reason are in the data folder.
- Command line: `tas serve` runs without a window, `tas add [-play] <magnet|file>` adds to the
  running program.
- HTTP API: tracks, playlists, queue, search, import, for your own scripts.
- By default the page is available only from this computer; network access is turned on in the
  settings. With the address `0.0.0.0` the settings show the local network address with a QR code,
  and virtual machine addresses collapsed.
- From a phone: «В плеер» (To player) and ▶ hand the playlist to the phone's player (on Android
  the system offers to choose an app), the computer's player is not started. The cache and
  «Скачать» (Download) stay on the computer with the program, nothing is saved to the phone.
- Saved playlists also play from a phone: their songs come from the saved folder on the computer,
  even when the torrent is no longer in the cache. On the phone a playlist has «Скачать плейлист»
  (Download playlist) and «Копировать ссылку» (Copy link) to open it in the phone's player.
