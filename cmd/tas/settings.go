package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"

	"torrent-audio-stream/internal/httpapi"
)

// A setting is one of serve's flags. Its value comes from, the first that
// has it: the command line, the environment (or a .env file), the settings
// file the web UI writes, the default. The settings page changes only the
// settings file, so what is set the other ways it shows but leaves alone.
type setting struct {
	key   string // the flag's name and the key in the settings file
	env   string
	usage string // for -h, in English
	def   func() string
	check func(string) error

	// For the settings page, in Russian.
	group, label, hint string
	choices            []string // a value must be one of them, if any
	suggest            []string // values to pick from, any other goes too
}

func fixed(s string) func() string { return func() string { return s } }

func isInt(min, max int) func(string) error {
	return func(s string) error {
		n, err := strconv.Atoi(s)
		if err != nil || n < min || n > max {
			return fmt.Errorf("целое число от %d до %d", min, max)
		}
		return nil
	}
}

func isRate(s string) error {
	if _, err := parseRate(s); err != nil {
		return errors.New("число байт, можно с K, M, G: 500K, 4M, 20G; 0 — без ограничения")
	}
	return nil
}

func isDays(s string) error {
	if _, err := parseDays(s); err != nil {
		return errors.New("дни (30d) или часы (720h); 0 — без ограничения")
	}
	return nil
}

func notEmpty(s string) error {
	if s == "" {
		return errors.New("не указана папка")
	}
	return nil
}

var settings = []setting{
	{key: "data", env: "TAS_DATA_DIR", def: func() string { return filepath.Join(programDir(), "data") },
		usage: "directory for downloaded data and the daemon's state", check: notEmpty,
		group: "Основное", label: "Папка данных",
		hint: "Кэш раздач, очередь и журнал. При смене очередь начинается с нуля; прежняя папка остаётся на месте."},
	{key: "saved-dir", env: "TAS_SAVED_DIR", def: func() string { return filepath.Join(programDir(), "saved") },
		usage: "where the songs of the playlists, the playlists and the downloaded releases go; empty = saving is off",
		group: "Основное", label: "Папка сохранённого",
		hint: "Песни из плейлистов, файлы плейлистов .m3u8 и раздачи, скачанные кнопкой «Скачать». Кэш её не очищает. Пусто — сохранение выключено."},
	{key: "save-tags", env: "TAS_SAVE_TAGS", def: fixed("on"), choices: []string{"on", "off"},
		usage: "add to songs saved into playlists what MusicBrainz and LRCLIB know: tags and cover in FLAC files, lyrics as .lrc, cover.jpg; off = the track as it is; saved releases are always byte for byte",
		group: "Основное", label: "Теги сохранённых песен",
		hint: "on — в песню из плейлиста дописываются недостающие теги, обложка и текст, рядом сохраняются .lrc и cover.jpg; имеющиеся теги и звук не меняются. off — файл как в раздаче. Раздача, скачанная целиком, всегда сохраняется байт в байт."},
	{key: "cache-limit", env: "TAS_CACHE_LIMIT", def: fixed("20G"), check: isRate,
		usage: "disk space for releases, e.g. 50G; 0 = unlimited",
		group: "Основное", label: "Размер кэша", hint: "Например 20G, 100G. Когда кэш полон, удаляются отданные раздачи вне очереди."},
	{key: "mode", env: "TAS_MODE", def: fixed("listened"), choices: []string{"listened", "album"},
		usage: "what to download: listened (played and upcoming tracks) or album (everything queued)",
		group: "Основное", label: "Режим загрузки",
		hint: "listened — играющий трек и несколько следующих; album — раздачи из очереди целиком."},
	{key: "player", env: "TAS_PLAYER", def: fixed("auto"), suggest: []string{"auto", "foobar2000", "aimp", "vlc", "none"},
		usage: `desktop player for "open in player": auto (foobar2000, AIMP, VLC, the first installed), foobar2000, aimp, vlc, a path to its .exe, or none`,
		group: "Основное", label: "Плеер",
		hint: "auto — первый установленный из foobar2000, AIMP, VLC; можно указать путь к .exe; none — без открытия в плеере."},

	{key: "download-limit", env: "TAS_DOWNLOAD_LIMIT", def: fixed("0"), check: isRate,
		usage: "download limit in bytes/s, e.g. 4M; 0 = unlimited",
		group: "Сеть", label: "Ограничение загрузки", hint: "Байт в секунду: 4M — 4 МБ/с. 0 — без ограничения."},
	{key: "upload-limit", env: "TAS_UPLOAD_LIMIT", def: fixed("0"), check: isRate,
		usage: "upload limit in bytes/s, e.g. 1M; 0 = unlimited",
		group: "Сеть", label: "Ограничение отдачи", hint: "Байт в секунду: 1M — 1 МБ/с. 0 — без ограничения."},
	{key: "bt-port", env: "TAS_BT_PORT", def: fixed("42069"), check: isInt(0, 65535),
		usage: "BitTorrent listen port, 0 = random",
		group: "Сеть", label: "Порт BitTorrent", hint: "Входящие соединения пиров. 0 — случайный при каждом запуске."},
	{key: "listen", env: "TAS_LISTEN", def: fixed("127.0.0.1:8080"),
		check: func(s string) error {
			if _, _, err := net.SplitHostPort(s); err != nil {
				return errors.New("адрес:порт, например 127.0.0.1:8080")
			}
			return nil
		},
		usage: "HTTP address for the player and the API",
		group: "Сеть", label: "Адрес веб-интерфейса и потока",
		hint: "127.0.0.1:8080 — только с этого компьютера; 0.0.0.0:8080 — из всей сети, без пароля. После смены страница открывается по новому адресу."},

	{key: "seed-ratio", env: "TAS_SEED_RATIO", def: fixed("1"),
		check: func(s string) error {
			if f, err := strconv.ParseFloat(s, 64); err != nil || f < 0 {
				return errors.New("число, например 1 или 1.5")
			}
			return nil
		},
		usage: "upload this many times what was downloaded before a release may be evicted",
		group: "Раздача", label: "Норма отдачи (ratio)", hint: "1 — отдать столько же, сколько скачано. До этого раздача из кэша не удаляется."},
	{key: "seed-max-time", env: "TAS_SEED_MAX_TIME", def: fixed("30d"), check: isDays,
		usage: "or until this long after it was added, e.g. 30d or 720h; 0 = no limit",
		group: "Раздача", label: "Или срок раздачи", hint: "От добавления: 30d — 30 дней. 0 — без ограничения."},
	{key: "seed-idle", env: "TAS_SEED_IDLE", def: fixed("7d"), check: isDays,
		usage: "or until nothing was uploaded for this long; 0 = no limit",
		group: "Раздача", label: "Или срок без отдачи", hint: "Раздачу, которую никто не качает столько времени, можно удалить. 0 — без ограничения."},

	{key: "lookahead", env: "TAS_LOOKAHEAD", def: fixed("2"), check: isInt(0, 100),
		usage: "tracks after the current one to prefetch",
		group: "Дополнительно", label: "Треков вперёд", hint: "Сколько следующих треков качать заранее в режиме listened."},
	{key: "readahead", env: "TAS_READAHEAD", def: fixed("4M"), check: isRate,
		usage: "how far ahead of the player to download, e.g. 32M",
		group: "Дополнительно", label: "Опережение плеера", hint: "Сколько качать впереди играющего места: 4M, 32M."},
	{key: "library", env: "TAS_LIBRARY", def: fixed("on"), choices: []string{"on", "off"},
		usage: "look albums up in MusicBrainz for year, genres, cover and lengths: on or off",
		group: "Дополнительно", label: "MusicBrainz", hint: "Год, жанры, обложки альбомов и подбор по жанрам."},
	{key: "search", env: "TAS_SEARCH", def: fixed("on"), choices: []string{"on", "off"},
		usage: "search torrent indexes from the web UI, those built in: on or off",
		group: "Дополнительно", label: "Поиск раздач", hint: "Поиск раздач на индексах."},
	{key: "log-level", env: "TAS_LOG_LEVEL", def: fixed("error"), choices: []string{"debug", "info", "warn", "error"},
		usage: "debug, info, warn or error, for the console and tas.log",
		group: "Дополнительно", label: "Уровень журнала", hint: "Действует для консоли и tas.log. По умолчанию записываются только ошибки."},
}

func settingByKey(key string) (setting, bool) {
	i := slices.IndexFunc(settings, func(s setting) bool { return s.key == key })
	if i < 0 {
		return setting{}, false
	}
	return settings[i], true
}

func (s setting) validate(v string) error {
	if len(s.choices) > 0 && !slices.Contains(s.choices, v) {
		return fmt.Errorf("одно из: %v", s.choices)
	}
	if s.check != nil {
		return s.check(v)
	}
	return nil
}

// programDir is the directory of the program: where its data, saved
// releases and settings go unless told otherwise, so that a copy of it is
// whole in one folder.
var programDir = sync.OnceValue(func() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	return filepath.Dir(exe)
})

func settingsFile() string { return filepath.Join(programDir(), "settings.json") }

// Origins of a value.
const (
	fromFlag    = "flag"
	fromEnv     = "env"
	fromFile    = "file"
	fromDefault = "default"
)

// resolved is the value of every setting and where it came from.
type resolved map[string]struct{ value, origin string }

func (r resolved) get(key string) string { return r[key].value }

// resolve takes each setting from the first that has it: flags, the
// environment, the file, the default. A relative path in the file is
// relative to the program's directory.
func resolve(flags, file map[string]string) resolved {
	r := resolved{}
	for _, s := range settings {
		v, origin := s.def(), fromDefault
		if f, ok := file[s.key]; ok {
			v, origin = f, fromFile
			if (s.key == "data" || s.key == "saved-dir") && v != "" && !filepath.IsAbs(v) {
				v = filepath.Join(programDir(), v)
			}
		}
		if e, ok := os.LookupEnv(s.env); ok && e != "" {
			v, origin = e, fromEnv
		}
		if f, ok := flags[s.key]; ok {
			v, origin = f, fromFlag
		}
		r[s.key] = struct{ value, origin string }{v, origin}
	}
	return r
}

func readSettings(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

func writeSettings(path string, m map[string]string) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// settingsPage is what the web UI's settings page reads and writes.
type settingsPage struct {
	flags       map[string]string
	path        string
	running     resolved // what this run of the daemon uses
	networkURLs []string

	mu      sync.Mutex
	restart chan struct{}
	failed  string // why the last restart went back to the old settings
}

func (p *settingsPage) setFailed(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failed = ""
	if err != nil {
		p.failed = err.Error()
	}
}

type settingView struct {
	Key     string   `json:"key"`
	Env     string   `json:"env"`
	Group   string   `json:"group"`
	Label   string   `json:"label"`
	Hint    string   `json:"hint"`
	Choices []string `json:"choices,omitempty"`
	Suggest []string `json:"suggest,omitempty"`
	// Value is what the daemon will use after a restart, Running what it
	// uses now.
	Value   string `json:"value"`
	Running string `json:"running"`
	Default string `json:"default"`
	// Origin is where Value comes from: flag, env, file or default. A value
	// from a flag or the environment the page cannot change.
	Origin string `json:"origin"`
}

type settingsView struct {
	File    string `json:"file"`
	Restart bool   `json:"restart"` // a saved change waits for a restart
	// Failed is why the daemon could not start with the saved settings
	// and runs with the old ones.
	Failed      string        `json:"failed,omitempty"`
	Settings    []settingView `json:"settings"`
	NetworkURLs []string      `json:"network_urls,omitempty"`
}

// View never fails: a broken settings file is shown as the error.
func (p *settingsPage) View() (any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := settingsView{File: p.path, Failed: p.failed, Settings: []settingView{}, NetworkURLs: p.networkURLs}
	file, err := readSettings(p.path)
	if err != nil {
		// Broken: the page shows why, and saving writes it anew.
		v.Failed, file = err.Error(), nil
	}
	next := resolve(p.flags, file)
	for _, s := range settings {
		sv := settingView{Key: s.key, Env: s.env, Group: s.group, Label: s.label, Hint: s.hint, Choices: s.choices, Suggest: s.suggest,
			Value: next.get(s.key), Running: p.running.get(s.key), Default: s.def(), Origin: next[s.key].origin}
		v.Restart = v.Restart || sv.Value != sv.Running
		v.Settings = append(v.Settings, sv)
	}
	return v, nil
}

// Save writes the values given to the settings file; a value equal to the
// default is taken out of it. Nothing is written if one is wrong.
func (p *settingsPage) Save(values map[string]string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	file, err := readSettings(p.path)
	if err != nil {
		file = map[string]string{} // broken: written anew
	}
	var bad []error
	for k, v := range values {
		s, ok := settingByKey(k)
		if !ok {
			bad = append(bad, fmt.Errorf("%s: нет такой настройки", k))
			continue
		}
		if err := s.validate(v); err != nil {
			bad = append(bad, fmt.Errorf("%s: %w", s.label, err))
			continue
		}
		if v == s.def() {
			delete(file, k)
		} else {
			file[k] = v
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%w: %w", httpapi.ErrBadSettings, errors.Join(bad...))
	}
	return writeSettings(p.path, file)
}

// Restart restarts the daemon with the saved settings, once it has made
// sure the new addresses can be listened on: the page is reached through
// the one and must come back.
func (p *settingsPage) Restart() error {
	p.mu.Lock()
	file, err := readSettings(p.path)
	p.mu.Unlock()
	if err != nil {
		return err
	}
	next := resolve(p.flags, file)
	if l := next.get("listen"); l != p.running.get("listen") {
		ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", l)
		if err != nil {
			return fmt.Errorf("%w: адрес %s занят или недоступен: %w", httpapi.ErrBadSettings, l, err)
		}
		ln.Close()
	}
	select {
	case p.restart <- struct{}{}:
	default:
	}
	return nil
}
