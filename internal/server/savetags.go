package server

import (
	"fmt"
	"path"
	"strings"

	"torrent-audio-stream/internal/library"
)

// lrc writes synced words as an .lrc file has them.
func lrc(lines []library.LyricLine) string {
	var b strings.Builder
	for _, l := range lines {
		cs := l.At.Milliseconds() / 10
		fmt.Fprintf(&b, "[%02d:%02d.%02d]%s\n", cs/6000, cs/100%60, cs%100, l.Text)
	}
	return b.String()
}

func isFLAC(p string) bool { return strings.EqualFold(path.Ext(p), ".flac") }
