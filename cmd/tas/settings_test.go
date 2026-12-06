package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"torrent-audio-stream/internal/httpapi"
)

func TestSettings(t *testing.T) {
	dir := t.TempDir()
	old := programDir
	programDir = func() string { return dir }
	t.Cleanup(func() { programDir = old })
	t.Setenv("TAS_SEED_RATIO", "2")

	path := filepath.Join(dir, "settings.json")
	p := &settingsPage{flags: map[string]string{"bt-port": "5555"}, path: path, restart: make(chan struct{}, 1)}

	// Nothing saved: the program's folder, the environment, the flag.
	r := resolve(p.flags, map[string]string{})
	p.running = r
	p.networkURLs = []string{"http://192.0.2.10:8080/"}
	if r.get("log-level") != "error" {
		t.Fatalf("default log level = %q", r.get("log-level"))
	}
	if r.get("data") != filepath.Join(dir, "data") || r["data"].origin != fromDefault {
		t.Errorf("data %+v", r["data"])
	}
	if r.get("seed-ratio") != "2" || r["seed-ratio"].origin != fromEnv || r.get("bt-port") != "5555" || r["bt-port"].origin != fromFlag {
		t.Errorf("env %+v, flag %+v", r["seed-ratio"], r["bt-port"])
	}
	if err := check(r); err != nil {
		t.Fatal(err)
	}

	// Saved: checked first, nothing written when one is wrong.
	err := p.Save(map[string]string{"cache-limit": "lots", "mode": "album", "nope": "1"})
	if !errors.Is(err, httpapi.ErrBadSettings) || !strings.Contains(err.Error(), "Размер кэша") || !strings.Contains(err.Error(), "nope") {
		t.Errorf("bad values: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("written though wrong")
	}
	if err := p.Save(map[string]string{"cache-limit": "50G", "mode": "listened", "data": "cache", "seed-ratio": "3"}); err != nil {
		t.Fatal(err)
	}
	file, _ := readSettings(path)
	if len(file) != 3 || file["cache-limit"] != "50G" || file["data"] != "cache" {
		t.Errorf("file %v: the default left out", file)
	}
	r = resolve(p.flags, file)
	if r.get("data") != filepath.Join(dir, "cache") || r.get("cache-limit") != "50G" || r["cache-limit"].origin != fromFile {
		t.Errorf("from the file: data %+v, cache %+v", r["data"], r["cache-limit"])
	}
	if r.get("seed-ratio") != "2" {
		t.Error("the file over the environment")
	}

	// The page: what runs and what will after a restart.
	v, err := p.View()
	if err != nil {
		t.Fatal(err)
	}
	sv := v.(settingsView)
	if !sv.Restart || sv.File != path || len(sv.NetworkURLs) != 1 || sv.NetworkURLs[0] != "http://192.0.2.10:8080/" {
		t.Errorf("view %+v", sv)
	}
	for _, s := range sv.Settings {
		if s.Key == "cache-limit" && (s.Value != "50G" || s.Running != "20G" || s.Default != "20G") {
			t.Errorf("cache-limit %+v", s)
		}
	}

	// A restart is asked for once the new address is free.
	if err := p.Restart(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.restart:
	default:
		t.Error("no restart")
	}
}
