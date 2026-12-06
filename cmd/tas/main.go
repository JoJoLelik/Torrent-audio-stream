// Command tas is the Torrent Audio Stream daemon and its command-line client.
//
//	tas                                           run the daemon, open its page
//	tas serve [flags] [magnet|file.torrent ...]   run the daemon
//	tas add [--server URL] magnet|file.torrent    add a release to a running daemon
//	tas version
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/joho/godotenv"

	"torrent-audio-stream/internal/backup"
	"torrent-audio-stream/internal/catalog"
	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine"
	"torrent-audio-stream/internal/httpapi"
	"torrent-audio-stream/internal/library"
	"torrent-audio-stream/internal/player"
	"torrent-audio-stream/internal/playlistimport"
	"torrent-audio-stream/internal/scheduler"
	"torrent-audio-stream/internal/search"
	"torrent-audio-stream/internal/seedpolicy"
	"torrent-audio-stream/internal/server"
	"torrent-audio-stream/internal/store"
	"torrent-audio-stream/internal/version"
	"torrent-audio-stream/pkg/supportreport"
)

func main() {
	// An optional .env in the working directory, then one beside the
	// program; what the first sets the second does not change.
	_ = godotenv.Load()
	_ = godotenv.Load(filepath.Join(programDir(), ".env"))

	if len(os.Args) < 2 {
		// Started with a double click: run the daemon and open its page.
		runApp()
		return
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:], false)
	case "add":
		err = add(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Printf("tas %s\n  built with %s for %s/%s\n", version.Full(), runtime.Version(), runtime.GOOS, runtime.GOARCH)
	case "help", "--help", "-h":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `Torrent Audio Stream: lossless albums from BitTorrent into your audio player.

Usage:
  tas                                           run the daemon and open its page
  tas serve [flags] [magnet|file.torrent ...]   run the daemon
  tas add [--server URL] magnet|file.torrent    add a release to a running daemon
  tas version

Run "tas serve -h" or "tas add -h" for flags. Every serve flag can also be set
with an environment variable (shown in brackets), in a .env file, or on the
settings page of the web UI.
`)
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

// parseRate parses "0", "500K", "2M", "1G" or a plain number of bytes per second.
func parseRate(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToUpper(s))
	s = strings.TrimSuffix(strings.TrimSuffix(s, "/S"), "B")
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "K"):
		mult, s = 1<<10, strings.TrimSuffix(s, "K")
	case strings.HasSuffix(s, "M"):
		mult, s = 1<<20, strings.TrimSuffix(s, "M")
	case strings.HasSuffix(s, "G"):
		mult, s = 1<<30, strings.TrimSuffix(s, "G")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 {
		return 0, fmt.Errorf("bad rate %q", s)
	}
	return int64(f * float64(mult)), nil
}

// parseDays is time.ParseDuration that also takes whole days, "30d".
func parseDays(s string) (time.Duration, error) {
	if d, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(d)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("bad duration %q", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	if s == "0" {
		return 0, nil
	}
	return time.ParseDuration(s)
}

// errRestart ends a run of the daemon to start it again with the saved
// settings.
var errRestart = errors.New("restart")

// ui is where the running daemon's page is, for the tray icon to open it:
// nil until it listens.
var ui atomic.Pointer[uiTarget]

type uiTarget struct{ base, dataDir string }

// quit stops the daemon as an interrupt does: the tray icon's "exit".
var quit = make(chan struct{})

// serve runs the daemon until it is stopped, again each time the settings
// page asks for a restart. openUI opens the web UI in the browser once it
// is up: the program was started with a double click.
func serve(args []string, openUI bool) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	for _, s := range settings {
		fs.String(s.key, "", fmt.Sprintf("%s (default %q) [%s]", s.usage, s.def(), s.env))
	}
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: tas serve [flags] [magnet|file.torrent ...]\n\n"+
			"A flag overrides the environment variable in brackets (or a .env file), which\n"+
			"overrides %s, which the web UI's settings page writes.\n\n", settingsFile())
		fs.PrintDefaults()
	}
	_ = fs.Parse(args) // ExitOnError: a bad flag ends the program
	flags := map[string]string{}
	fs.Visit(func(f *flag.Flag) { flags[f.Name] = f.Value.String() })
	for k, v := range flags {
		if s, _ := settingByKey(k); s.validate(v) != nil {
			return fmt.Errorf("-%s %q: %w", k, v, s.validate(v))
		}
	}
	var sources []domain.Source
	for _, arg := range fs.Args() {
		src, err := readSource(arg)
		if err != nil {
			return err
		}
		sources = append(sources, src)
	}

	page := &settingsPage{flags: flags, path: settingsFile(), restart: make(chan struct{}, 1)}
	var last resolved // the settings of the run before
	for n := 0; ; n++ {
		file, err := readSettings(page.path)
		if err != nil {
			slog.Error("settings file unreadable, going without it", "err", err)
			page.setFailed(err)
			file = map[string]string{}
		}
		// What to go back to when the saved settings do not work: those of
		// the run before or, at the first start, the defaults. Either way
		// the settings page comes up to put them right.
		back := last
		if back == nil && len(file) > 0 {
			back = resolve(flags, nil)
		}
		cfg := resolve(flags, file)
		if err := check(cfg); err != nil {
			if back == nil {
				return err
			}
			slog.Error("saved settings are wrong, back to the old ones", "err", err)
			page.setFailed(err)
			cfg = back
		}
		page.running = cfg
		page.networkURLs = networkURLs(cfg.get("listen"))
		err = run(cfg, page, sources, n > 0, openUI && n == 0)
		if err != nil && !errors.Is(err, errRestart) && back != nil && !same(cfg, back) {
			// A busy port, a folder that cannot be made.
			slog.Error("could not start with the saved settings, back to the old ones", "err", err)
			page.setFailed(err)
			cfg, page.running = back, back
			page.networkURLs = networkURLs(back.get("listen"))
			err = run(back, page, sources, true, openUI && n == 0)
		}
		if !errors.Is(err, errRestart) {
			return err
		}
		last, sources = cfg, nil
		page.setFailed(nil)
		slog.Info("restarting with the saved settings")
	}
}

func same(a, b resolved) bool {
	for k, v := range a {
		if b.get(k) != v.value {
			return false
		}
	}
	return true
}

// check tells whether every setting has a value it can take: those from the
// environment are not checked anywhere else.
func check(cfg resolved) error {
	for _, s := range settings {
		if err := s.validate(cfg.get(s.key)); err != nil {
			return fmt.Errorf("%s (%s, %s) = %q: %w", s.key, s.env, cfg[s.key].origin, cfg.get(s.key), err)
		}
	}
	return nil
}

// run is one run of the daemon: until it is stopped (nil), asked to
// restart (errRestart) or fails.
func run(cfg resolved, page *settingsPage, sources []domain.Source, restarted, openUI bool) error {
	listen, dataDir, savedDir := cfg.get("listen"), cfg.get("data"), cfg.get("saved-dir")
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.get("log-level"))); err != nil {
		level = slog.LevelInfo
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	// Checked by check: these parse.
	mode, _ := scheduler.ParseMode(cfg.get("mode"))
	downLimit, _ := parseRate(cfg.get("download-limit"))
	upLimit, _ := parseRate(cfg.get("upload-limit"))
	ahead, _ := parseRate(cfg.get("readahead"))
	limit, _ := parseRate(cfg.get("cache-limit"))
	maxTime, _ := parseDays(cfg.get("seed-max-time"))
	idle, _ := parseDays(cfg.get("seed-idle"))
	btPort, _ := strconv.Atoi(cfg.get("bt-port"))
	lookahead, _ := strconv.Atoi(cfg.get("lookahead"))
	ratio, _ := strconv.ParseFloat(cfg.get("seed-ratio"), 64)

	base := "http://" + localAddr(listen)
	if openUI && healthy(base) {
		// Already running: a second double click only opens the window.
		return openWindow(base+"/", dataDir)
	}

	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	logFile, err := openLogs(dataDir, restarted, level)
	if err != nil {
		return err
	}
	defer logFile.Close()

	// Listen first: a busy address is the likeliest failure, and nothing
	// else has started yet to be undone.
	ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", listen)
	if err != nil {
		return err
	}
	defer ln.Close()

	// Restoring the releases takes a while: until then the loading page
	// answers, and the browser opens on it at once.
	var handler atomic.Pointer[http.Handler]
	loading := httpapi.Loading(version.Full())
	handler.Store(&loading)
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			(*handler.Load()).ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	ui.Store(&uiTarget{base, dataDir})
	defer srv.Close() // a start that fails stops serving the loading page
	if openUI {
		if err := openWindow(base+"/", dataDir); err != nil {
			slog.Warn("could not open the browser", "err", err)
		}
	}

	// A backup staged in the last run goes in place before anything reads
	// the data.
	restored, err := backup.Apply(dataDir, time.Now())
	if err != nil {
		return fmt.Errorf("put the backup in place: %w", err)
	}
	if restored {
		slog.Info("backup put in place: the data replaced is in replaced-* of the data folder")
	}

	eng, err := engine.New(engine.Config{
		DataDir:       dataDir,
		ListenPort:    btPort,
		DownloadLimit: downLimit,
		UploadLimit:   upLimit,
		Readahead:     ahead,
	})
	if err != nil {
		return err
	}
	defer stopTimed("engine", eng.Close)

	sched := scheduler.New(scheduler.Config{Mode: mode, Lookahead: lookahead}, eng)
	st, err := store.Open(dataDir)
	if err != nil {
		return err
	}
	cat, err := catalog.Open(filepath.Join(dataDir, "releases"))
	if err != nil {
		return err
	}
	lib, idx := onlineParts(cfg, dataDir)
	svcOpts := server.Options{
		Store:      st,
		Catalog:    cat,
		Policy:     seedpolicy.Policy{Ratio: ratio, MaxTime: maxTime, Idle: idle},
		CacheLimit: limit,
		SavedDir:   savedDir,
		Library:    lib,
		SaveTags:   cfg.get("save-tags") == "on",
		Restored:   restored,
	}
	if lib != nil {
		svcOpts.Songs = lib
	}
	if idx != nil {
		svcOpts.Search = idx
	}
	svc := server.NewService(eng, sched, svcOpts)
	defer stopTimed("service", func() error { svc.Close(); return nil })
	if err := svc.Restore(); err != nil {
		return fmt.Errorf("restore state: %w", err)
	}

	apiCfg, err := apiConfig(cfg, page, dataDir, base, svc, lib, idx)
	if err != nil {
		return err
	}
	api := httpapi.New(apiCfg, svc)
	handler.Store(&api)

	attrs := []any{"version", version.Full(), "http", listen, "bt_port", eng.Port(), "settings", page.path}
	for _, s := range settings {
		attrs = append(attrs, s.key, cfg.get(s.key)+" ("+cfg[s.key].origin+")")
	}
	slog.Info("started", attrs...)
	fmt.Fprintf(os.Stderr, "\nWeb UI:         %s/\nQueue playlist: %s/p/queue.m3u\nThis window is the daemon: closing it stops the music.\n\n", base, base)
	for _, src := range sources {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			rel, err := svc.Add(ctx, src)
			if err != nil {
				slog.Error("add", "err", err)
				return
			}
			slog.Info("playlist", "name", rel.Name, "url", httpapi.PlaylistURL(base, rel.InfoHash))
		}()
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sig)
	var result error
	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-sig:
		slog.Info("shutting down")
	case <-quit:
		slog.Info("shutting down: exit from the tray")
	case <-page.restart:
		result = errRestart
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = stopTimed("http", func() error {
		if err := srv.Shutdown(ctx); err != nil {
			slog.Debug("http shutdown", "err", err)
		}
		return srv.Close() // the players' streams do not end by themselves
	})
	return result
}

// stopTimed runs one step of stopping the daemon. A slow one is a warning,
// so that it shows in the log at its default level: a stop or a restart
// that seems to do nothing is one of them taking long.
func stopTimed(step string, stop func() error) error {
	start := time.Now()
	err := stop()
	if d := time.Since(start); d > 3*time.Second {
		slog.Warn("slow to stop", "step", step, "took", d.Round(100*time.Millisecond), "err", err)
	} else {
		slog.Debug("stopped", "step", step, "took", d.Round(time.Millisecond), "err", err)
	}
	return err
}

// openLogs makes the log of this run go to tas.log at the selected level,
// and a crash to crash.log. The next start begins tas.log
// anew: enough to look back at what just happened, never growing past one
// run; a restart from the settings page goes on in the same file. A
// crash, a panic or a fatal error of the runtime, is printed to the
// console only, so it goes to crash.log too, which no start clears.
func openLogs(dataDir string, restarted bool, level slog.Level) (io.Closer, error) {
	logMode := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if restarted {
		logMode = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	}
	logFile, err := os.OpenFile(filepath.Join(dataDir, "tas.log"), logMode, 0o644)
	if err != nil {
		return nil, fmt.Errorf("log file: %w", err)
	}
	if crash, err := os.OpenFile(filepath.Join(dataDir, "crash.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		fmt.Fprintf(crash, "\n=== %s %s\n", time.Now().Format(time.RFC3339), version.Full())
		if err := debug.SetCrashOutput(crash, debug.CrashOptions{}); err != nil {
			slog.Warn("crash log", "err", err)
		}
		crash.Close()
	}
	slog.SetDefault(slog.New(slog.NewMultiHandler(
		slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}),
		slog.NewTextHandler(logFile, &slog.HandlerOptions{Level: level}),
	)))
	return logFile, nil
}

// onlineParts are the online library and the search over the indexes, as
// the settings have them; nil when off.
func onlineParts(cfg resolved, dataDir string) (*library.Client, *search.Searcher) {
	var lib *library.Client
	if cfg.get("library") == "on" {
		lib = library.New(library.Options{
			CacheDir:  filepath.Join(dataDir, "library"),
			UserAgent: "torrent-audio-stream/" + version.Version + " ( personal player )",
		})
	}
	var idx *search.Searcher
	if cfg.get("search") == "on" {
		if s := search.Default(); len(s.Names()) > 0 {
			idx = s
			slog.Info("search", "indexes", s.Names())
		} else {
			slog.Info("search is off: no indexes built in")
		}
	}
	return lib, idx
}

// apiConfig is the HTTP API's configuration: the service's folders and
// documents, the player, the online parts.
func apiConfig(cfg resolved, page *settingsPage, dataDir, base string, svc *server.Service, lib *library.Client, idx *search.Searcher) (httpapi.Config, error) {
	// Absolute: the player gets the playlist's path and runs elsewhere.
	playlists, err := filepath.Abs(filepath.Join(dataDir, "playlists"))
	if err != nil {
		return httpapi.Config{}, err
	}
	apiCfg := httpapi.Config{
		Version:     version.Full(),
		PlaylistDir: playlists,
		SavedDir:    cfg.get("saved-dir"),
		LocalURL:    base,
		Settings:    page,
		Backup:      backupOf{dataDir, svc},
		NetworkURLs: page.networkURLs,
		Docs: map[string]string{
			"quickstart": filepath.Join(programDir(), "QUICKSTART.md"),
			"features":   filepath.Join(programDir(), "FEATURES.md"),
			"changelog":  filepath.Join(programDir(), "CHANGELOG.md"),
			"log":        filepath.Join(dataDir, "tas.log"),
		},
	}
	apiCfg.CreateReport = func(ctx context.Context, req supportreport.Request) (supportreport.Result, error) {
		result, err := supportreport.Create(ctx, supportreport.Options{
			OutputDir: filepath.Join(dataDir, "support_reports"),
			LogPath:   filepath.Join(dataDir, "tas.log"),
			DiskPath:  dataDir,
			Version:   version.Full(),
		}, req)
		if err != nil {
			return supportreport.Result{}, err
		}
		if err := supportreport.Reveal(result.Path); err != nil {
			slog.Warn("could not reveal support report", "path", result.Path, "err", err)
		}
		return result, nil
	}
	playerSpec := cfg.get("player")
	if p, err := player.Resolve(playerSpec); err == nil {
		apiCfg.Player = p
		slog.Info("player", "kind", p.Kind, "path", p.Path)
	} else if !errors.Is(err, player.ErrNotFound) || playerSpec != "none" {
		slog.Warn("no player, \"open in player\" is off", "err", err)
	}
	// Set only when there: a nil pointer in an interface is no nil.
	if lib != nil {
		apiCfg.Library = lib
	}
	if idx != nil {
		apiCfg.Search = idx
	}
	if l := playlistimport.Links(&http.Client{Timeout: 30 * time.Second}); l != nil {
		apiCfg.Links = l
		slog.Info("import by link is on")
	}
	return apiCfg, nil
}

// healthy tells whether a daemon answers at base.
func healthy(base string) bool {
	c := &http.Client{Timeout: time.Second}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, base+"/api/health", nil)
	if err != nil {
		return false
	}
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// openWindow opens a page in an app window of its own: no tabs, no
// address bar, a browser profile of its own in the data folder (ui), so
// that neither the user's browser nor its extensions touch it and the
// window keeps its size and place. The window is a process apart: closing
// it leaves the daemon running. Without such a browser the page opens in
// the default one.
func openWindow(url, dataDir string) error {
	exe := appBrowser()
	if exe == "" {
		return openBrowser(url)
	}
	profile, err := filepath.Abs(filepath.Join(dataDir, "ui"))
	if err != nil {
		return openBrowser(url)
	}
	// One window: the one open comes to the front.
	if focusWindow(profile) {
		return nil
	}
	cmd := exec.CommandContext(context.Background(), exe, "--app="+url, "--user-data-dir="+profile,
		"--no-first-run", "--no-default-browser-check")
	if err := cmd.Start(); err != nil {
		return openBrowser(url)
	}
	go func() { _ = cmd.Wait() }() // only to reap it
	return nil
}

// onProfile tells whether a browser command line was started on the
// profile, quoted or not: Edge relaunches itself with only the path in
// quotes. Case is ignored, as in Windows paths.
func onProfile(cmdline, profile string) bool {
	s := strings.ToLower(strings.ReplaceAll(cmdline, `"`, ""))
	key := "--user-data-dir=" + strings.ToLower(profile)
	for {
		i := strings.Index(s, key)
		if i < 0 {
			return false
		}
		s = s[i+len(key):]
		if s == "" || s[0] == ' ' {
			return true
		}
	}
}

// openBrowser opens a page in the default browser.
func openBrowser(url string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.CommandContext(context.Background(), "rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		return exec.CommandContext(context.Background(), "open", url).Start()
	}
	return exec.CommandContext(context.Background(), "xdg-open", url).Start()
}

// localAddr is the listen address as a client on this machine dials it: a
// wildcard host becomes the loopback.
func localAddr(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

func networkURLs(listen string) []string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return nil
	}
	ip := net.ParseIP(host)
	if host != "" && (ip == nil || !ip.IsUnspecified()) {
		return nil
	}
	urls := make([]string, 0)
	for _, address := range primaryFirst(supportreport.LocalIPs(), routedIP()) {
		urls = append(urls, "http://"+net.JoinHostPort(address, port)+"/")
	}
	return urls
}

// routedIP is the address this computer reaches other networks from: the
// one of the interface with the default route, Wi-Fi or Ethernet, not that
// of a virtual machine's adapter. A UDP "connection" only looks the route
// up; nothing is sent. "" without a route.
func routedIP() string {
	c, err := net.Dial("udp4", "192.0.2.1:9") // TEST-NET-1, never answered
	if err != nil {
		return ""
	}
	defer c.Close()
	if a, ok := c.LocalAddr().(*net.UDPAddr); ok {
		return a.IP.String()
	}
	return ""
}

// primaryFirst moves primary to the front of ips, if it is there.
func primaryFirst(ips []string, primary string) []string {
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		if ip == primary {
			out = append([]string{ip}, out...)
		} else {
			out = append(out, ip)
		}
	}
	return out
}

// readSource turns a command-line argument into a source: a magnet link or a
// path to a .torrent file.
func readSource(arg string) (domain.Source, error) {
	if strings.HasPrefix(strings.ToLower(arg), "magnet:") {
		return domain.MagnetSource(arg)
	}
	data, err := os.ReadFile(arg)
	if err != nil {
		return domain.Source{}, err
	}
	src, err := domain.TorrentSource(data)
	if err != nil {
		return domain.Source{}, fmt.Errorf("%s: %w", arg, err)
	}
	return src, nil
}

func add(args []string) error {
	fs := flag.NewFlagSet("add", flag.ExitOnError)
	serverURL := fs.String("server", env("TAS_SERVER", "http://"+env("TAS_LISTEN", "127.0.0.1:8080")), "daemon URL [TAS_SERVER]")
	wait := fs.Duration("wait", 60*time.Second, "how long to wait for metadata of a magnet link")
	play := fs.Bool("play", false, "open the release in the daemon's player once it is added")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: tas add [flags] magnet|file.torrent ...")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args) // ExitOnError: a bad flag ends the program
	if fs.NArg() == 0 {
		fs.Usage()
		os.Exit(2)
	}

	for _, arg := range fs.Args() {
		src, err := readSource(arg)
		if err != nil {
			return err
		}
		var body io.Reader
		ct := "text/plain"
		if src.Kind == domain.SourceMagnet {
			body = strings.NewReader(src.Magnet)
		} else {
			body, ct = bytes.NewReader(src.Torrent), "application/x-bittorrent"
		}
		url := strings.TrimRight(*serverURL, "/") + "/api/releases?wait=" + wait.String()
		client := &http.Client{Timeout: *wait + 10*time.Second}
		resp, err := post(client, url, ct, body)
		if err != nil {
			return fmt.Errorf("is the daemon running? %w", err)
		}
		var rel struct {
			domain.Release
			Playlist string `json:"playlist"`
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode >= 300 && resp.StatusCode != http.StatusAccepted {
			return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(raw)))
		}
		if err := json.Unmarshal(raw, &rel); err != nil {
			return fmt.Errorf("bad response: %w", err)
		}
		switch rel.State {
		case domain.StateReady:
			fmt.Printf("%s\n  %d tracks\n  %s\n", rel.Name, len(rel.Tracks), rel.Playlist)
			if *play {
				if err := openInPlayer(client, *serverURL, rel.InfoHash); err != nil {
					return err
				}
				fmt.Println("  opened in the player")
			}
		case domain.StateMetadata:
			fmt.Printf("%s\n  still fetching metadata; the playlist fills in when it arrives\n  %s\n", rel.InfoHash, rel.Playlist)
		default:
			return fmt.Errorf("%s: %s", rel.InfoHash, rel.Error)
		}
	}
	return nil
}

// post is client.Post: the client's timeout is the deadline.
func post(client *http.Client, url, contentType string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return client.Do(req)
}

// openInPlayer asks the daemon to open a release in its player.
func openInPlayer(client *http.Client, server, hash string) error {
	resp, err := post(client, strings.TrimRight(server, "/")+"/api/player?release="+hash, "", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("open in player: %s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	return nil
}

// backupOf writes and stages the backups of the data directory.
type backupOf struct {
	dir string
	svc *server.Service
}

func (b backupOf) Name() string { return backup.Name(time.Now()) }

func (b backupOf) Write(w io.Writer) error {
	b.svc.Flush()
	return backup.Write(w, b.dir, version.Version, time.Now())
}

func (b backupOf) Stage(data []byte) (backup.Manifest, error) { return backup.Stage(data, b.dir) }
