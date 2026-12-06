package main

import (
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
)

func TestOnProfile(t *testing.T) {
	const p = `D:\App\data\ui`
	for cmdline, want := range map[string]bool{
		`msedge.exe --app=x --user-data-dir="D:\App\data\ui" --no-first-run`:          true,
		`msedge.exe "--user-data-dir=D:\App\data\ui" --no-first-run`:                  true,
		`msedge.exe --user-data-dir=d:\APP\data\ui`:                                   true,
		`msedge.exe --user-data-dir="D:\App\data\ui2" --app=x`:                        false,
		`msedge.exe --user-data-dir="D:\App\data\ui2" --user-data-dir=D:\App\data\ui`: true,
		`msedge.exe --app=x`: false,
		``:                   false,
	} {
		if got := onProfile(cmdline, p); got != want {
			t.Errorf("onProfile(%q) = %v, want %v", cmdline, got, want)
		}
	}
}

func TestLocalAddr(t *testing.T) {
	for in, want := range map[string]string{
		"127.0.0.1:8080":    "127.0.0.1:8080",
		"0.0.0.0:8080":      "127.0.0.1:8080",
		":8080":             "127.0.0.1:8080",
		"[::]:8080":         "127.0.0.1:8080",
		"192.168.1.10:8080": "192.168.1.10:8080",
	} {
		if got := localAddr(in); got != want {
			t.Errorf("localAddr(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNetworkURLsOnlyForWildcard(t *testing.T) {
	if got := networkURLs("127.0.0.1:8080"); got != nil {
		t.Fatalf("loopback URLs = %v", got)
	}
	if got := networkURLs("192.0.2.1:8080"); got != nil {
		t.Fatalf("specific address URLs = %v", got)
	}
	for _, raw := range networkURLs("0.0.0.0:4321") {
		u, err := url.Parse(raw)
		if err != nil || !strings.HasSuffix(u.Host, ":4321") || u.Path != "/" {
			t.Errorf("network URL = %q, err %v", raw, err)
		}
	}
}

func TestOpenLogsUsesSelectedLevelForFile(t *testing.T) {
	dir := t.TempDir()
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	closer, err := openLogs(dir, false, slog.LevelError)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = debug.SetCrashOutput(os.Stderr, debug.CrashOptions{}) })
	slog.Info("not written")
	slog.Error("written")
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "tas.log"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if strings.Contains(text, "not written") || !strings.Contains(text, "written") {
		t.Fatalf("tas.log = %q", text)
	}
}

// The address of the default route comes first: the others are mostly
// virtual machines' adapters, out of a phone's reach.
func TestPrimaryAddressFirst(t *testing.T) {
	got := primaryFirst([]string{"198.51.100.1", "192.0.2.20", "203.0.113.1"}, "192.0.2.20")
	want := []string{"192.0.2.20", "198.51.100.1", "203.0.113.1"}
	if !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if got := primaryFirst([]string{"10.0.0.2"}, ""); !slices.Equal(got, []string{"10.0.0.2"}) {
		t.Errorf("no route: %v", got)
	}
}
