package cue

import (
	"testing"
	"time"
)

const sheet = `REM GENRE Punk
PERFORMER "Тихий Причал"
TITLE "Ржавая осень"
FILE "Тихий Причал - Ржавая осень.wav" WAVE
  TRACK 01 AUDIO
    TITLE "Мы - снег"
    INDEX 01 00:00:00
  TRACK 02 AUDIO
    TITLE "Пусть горит фонарь"
    PERFORMER "Иван Тёмкин"
    INDEX 00 03:00:00
    INDEX 01 03:02:40
`

func TestParse(t *testing.T) {
	sh, err := Parse([]byte(sheet))
	if err != nil {
		t.Fatal(err)
	}
	if sh.Performer != "Тихий Причал" || sh.Title != "Ржавая осень" || len(sh.Files) != 1 {
		t.Fatalf("sheet: %+v", sh)
	}
	f := sh.Files[0]
	if f.Name != "Тихий Причал - Ржавая осень.wav" || len(f.Tracks) != 2 {
		t.Fatalf("file: %+v", f)
	}
	want := 3*time.Minute + 2*time.Second + 40*time.Second/75
	if tr := f.Tracks[1]; tr.Number != 2 || tr.Title != "Пусть горит фонарь" || tr.Performer != "Иван Тёмкин" || tr.Start != want {
		t.Errorf("track 2: %+v, start want %v", tr, want)
	}
	if tr := f.Tracks[0]; tr.Start != 0 || tr.Performer != "" {
		t.Errorf("track 1: %+v", tr)
	}
}

func TestParseWindows1251(t *testing.T) {
	// "TITLE \"Ёлка в снегу\"" in Windows-1251, with CRLF line ends.
	data := []byte("FILE \"a.flac\" WAVE\r\n  TRACK 01 AUDIO\r\n    TITLE \"")
	data = append(data, 0xA8, 0xEB, 0xEA, 0xE0, ' ', 0xE2, ' ', 0xF1, 0xED, 0xE5, 0xE3, 0xF3)
	data = append(data, []byte("\"\r\n    INDEX 01 00:00:00\r\n")...)
	sh, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if got := sh.Files[0].Tracks[0].Title; got != "Ёлка в снегу" {
		t.Errorf("title %q", got)
	}
}

func TestParseUTF8BOM(t *testing.T) {
	sh, err := Parse(append([]byte{0xEF, 0xBB, 0xBF}, sheet...))
	if err != nil || sh.Performer != "Тихий Причал" {
		t.Fatalf("%+v %v", sh, err)
	}
}

func TestParseErrors(t *testing.T) {
	for name, s := range map[string]string{
		"no file":     "TITLE \"x\"\n",
		"no index 01": "FILE \"a.flac\" WAVE\nTRACK 01 AUDIO\nINDEX 00 00:00:00\n",
		"bad time":    "FILE \"a.flac\" WAVE\nTRACK 01 AUDIO\nINDEX 01 0:00\n",
		"track first": "TRACK 01 AUDIO\n",
	} {
		if _, err := Parse([]byte(s)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
