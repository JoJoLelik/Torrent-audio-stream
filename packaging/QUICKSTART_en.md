# tas — quick start

tas is a BitTorrent client for music: it downloads what you listen to and hands tracks to the
player (AIMP, foobar2000, VLC) before the whole album is downloaded. The sound is not re-encoded:
the player gets the files exactly as they are in the torrent. The program seeds what it downloaded
back, like an ordinary torrent client.

All features: `FEATURES.md` next to the program or «О программе» (About) → «Возможности»
(Features).

## What you need

- Windows 10/11 x64, Linux x86-64 or macOS 13 and later; 1 GB of free memory, 4 is better.
- Disk space for the torrent cache: up to 20 GB by default (the «Размер кэша» (Cache size)
  setting).
- Internet from 1.5 Mbit/s, so that a FLAC track plays without pauses.
- Player: AIMP, foobar2000 or VLC; on macOS, VLC.

## Running (Windows)

1. Unpack the archive into a folder you have write access to, for example Documents or drive `D:`.
   **Not into Program Files**: the program keeps its data next to itself.
2. Run `tas.exe`. The program window opens (Edge or Chrome without the address bar; if neither is
   present, a browser tab). The page is also available in any browser:
   <http://127.0.0.1:8080/>. While the program is loading, the page shows a splash screen.
3. Allow network access when Windows asks. Without it torrents download slowly and are not
   seeded.
4. The program icon is in the notification area, by the clock. Windows first hides new icons
   behind the «^» arrow; you can drag it onto the taskbar. A click opens the window, a right click
   opens the menu «Открыть» (Open), «Открыть в браузере» (Open in browser), «Выход» (Exit).

Closing the window does not stop the program: to stop it, use «Выход» (Exit) in the icon menu.
Running `tas.exe` again opens the same window.

Linux: unpack the archive and run `./tas` in a terminal; the page opens in the browser.

macOS: the `macos-arm64` archive is for Apple silicon (M1 and later), `macos-amd64` is for Intel.
Unpack it into a folder of your own, go to it in Terminal and run `./tas`; the page opens in the
browser. The program is not signed by an Apple developer, so macOS will not run a file downloaded
from the browser: remove the download mark from it once with `xattr -d com.apple.quarantine
tas`. To stop it: Ctrl+C in Terminal.

## First steps

1. **Find.** Type an artist, album or song into the search bar. For an artist there is
   «Дискография» (Discography): albums with covers and years, each with «Искать раздачи»
   (Search torrents).
2. **Add.** «Добавить» (Add) next to a torrent in the results. Your own link or file: «Добавить
   magnet-ссылку или .torrent» (Add magnet link or .torrent) under the search; a `.torrent` file
   can be dragged into the window.
3. **Listen.** «В AIMP» (To AIMP) (or «В foobar2000» (To foobar2000), «В VLC» (To VLC)) in the
   torrent card on the «Очередь» (Queue) tab. The first seconds of a track may take a moment to
   load, after that it plays without pauses. Another player: «Копировать ссылку» (Copy link) at the
   top and open it in the player as an address.
4. **Save.** «+» next to a track saves the song to the `saved` folder and adds it to a playlist.
   Playlists are `.m3u8` files in the same place and open in any player.
5. **Move your playlists over.** «Импорт плейлистов» (Import playlists) under the playlist list
   (below).

## Importing playlists

Supported: links to public Spotify playlists and albums, a Spotify data export, CSV, M3U and
text with "artist — song" lines.

A public playlist or album by link: «Импорт плейлистов» (Import playlists) → paste the link →
«Загрузить» (Load). The first 100 songs are taken; no export needed.

Getting the Spotify export:

1. <https://www.spotify.com/account/privacy/> → "Download your data": tick every item,
   "Request data", confirm with the link from the email.
2. Wait for the email with the archive: account data takes up to 5 days, extended history up to
   30 days, in a separate email.
3. The whole zip goes into «Импорт плейлистов» (Import playlists). Playlists (`Playlist1.json`),
   liked songs (`YourLibrary.json`) and history (`Streaming_History_Audio_*.json`) are read from it.

Songs are searched in the background, a few seconds each. Progress is shown next to the playlist
in the list, details on the «Импорт» (Import) page: songs not found with the reason and
«Повторить» (Retry). If a song was not found, you can add a torrent with it by hand: the song will
go into the playlist by itself.

## Where things are

Everything is kept in the program folder:

| What | Where |
|---|---|
| torrent cache, queue, logs `tas.log` and `crash.log` | `data\` |
| saved songs, playlists, downloaded torrents | `saved\` |
| settings | `settings.json` |

The cache is limited (20 GB by default), the excess is deleted automatically. To remove the
program, delete its folder.

## Settings

«Настройки» (Settings) at the top of the page: folders, cache size, speed, player, ports, seeding
rules.

1. Change the values and press «Сохранить» (Save). An invalid value is highlighted, and then
   nothing is saved.
2. Press «Перезапустить» (Restart). The program restarts in the same window, playback is
   interrupted for a few seconds.

If the program does not start with the new settings (for example, the port is busy), it runs with
the previous ones and shows the reason on the settings page.

**Backup** is at the bottom of the settings. «Скачать копию» (Download backup) saves the torrent
queue, playlists, imports and the torrent library as one zip. «Восстановить» (Restore) puts a
backup in place: playlists come back, songs are downloaded again from the same torrents, the
previous data is kept in `data\replaced-…`. Music files are not included in the backup.

## From a phone

1. In «Настройки» (Settings) set «Адрес веб-интерфейса и потока» (Web interface and stream
   address) to `0.0.0.0:8080`, save and restart.
2. In the same place, under «Доступ из сети» (Network access), are the program's address and a QR
   code. Point the camera of a phone connected to the same Wi-Fi network at it.
3. «В плеер» (To player) and ▶ on the phone hand the playlist to the phone's player (AIMP, VLC);
   the computer's player is not started. Saved playlists on the phone have «Скачать плейлист»
   (Download playlist) and «Копировать ссылку» (Copy link) instead of «В плеер» (To player): the
   playlist file or address for the phone's player.

The music comes from the computer: it must be on, the cache and «Скачать» (Download) stay on it,
nothing is saved to the phone. If the player on the phone waits and gives up, allow it access to
the local network: Android → «Приложения» (Apps) → the player → «Разрешения» (Permissions) →
«Устройства поблизости» (Nearby devices) («Локальная сеть» (Local network)).

## If something is wrong

- «Диагностика» (Diagnostics): whether there are peers and why a torrent is not downloading.
- «Загрузки» (Downloads): what is downloading now, for what and at what speed.
- `tas.log` starts over on every launch and by default contains only errors.

The version number is at the top of the page, changes by version are in `CHANGELOG.md` next to the
program.
