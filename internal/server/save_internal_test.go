package server

import (
	"path/filepath"
	"testing"
)

func TestSafePath(t *testing.T) {
	for in, want := range map[string]string{
		"Album: Live?":        "Album_ Live_",
		"CD1/01. Intro.flac":  filepath.Join("CD1", "01. Intro.flac"),
		"../../etc/passwd":    filepath.Join("etc", "passwd"),
		"Scans./con.jpg":      filepath.Join("Scans", "_con.jpg"),
		`a\b|c`:               "a_b_c",
		"":                    "_",
		"Bonus /trailing. . ": filepath.Join("Bonus", "trailing"),
	} {
		if got := safePath(in); got != want {
			t.Errorf("safePath(%q) = %q, want %q", in, got, want)
		}
	}
}
