// Package cue parses CUE sheets: the track list of an album ripped as one
// file (an image). Only what is needed to split the image is kept: files,
// track numbers, titles, performers and start times.
package cue

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type Sheet struct {
	Performer string
	Title     string
	Files     []File
}

type File struct {
	Name   string // as written in the sheet, may name a .wav that is now a .flac
	Tracks []Track
}

type Track struct {
	Number    int
	Title     string
	Performer string
	Start     time.Duration // INDEX 01 from the start of the file
}

// Parse reads a sheet in UTF-8 (with or without BOM) or, failing that,
// Windows-1251, which most Russian rips use.
func Parse(data []byte) (Sheet, error) {
	text := decode(data)
	var (
		sh    Sheet
		file  *File
		track *Track
	)
	sc := bufio.NewScanner(strings.NewReader(text))
	for line := 1; sc.Scan(); line++ {
		args := fields(sc.Text())
		if len(args) == 0 {
			continue
		}
		cmd := strings.ToUpper(args[0])
		arg := func(i int) string {
			if i < len(args) {
				return args[i]
			}
			return ""
		}
		switch cmd {
		case "FILE":
			sh.Files = append(sh.Files, File{Name: arg(1)})
			file, track = &sh.Files[len(sh.Files)-1], nil
		case "TRACK":
			if file == nil {
				return Sheet{}, fmt.Errorf("line %d: TRACK before FILE", line)
			}
			n, err := strconv.Atoi(arg(1))
			if err != nil {
				return Sheet{}, fmt.Errorf("line %d: track number %q", line, arg(1))
			}
			file.Tracks = append(file.Tracks, Track{Number: n, Start: -1})
			track = &file.Tracks[len(file.Tracks)-1]
		case "INDEX":
			if track == nil || arg(1) != "01" && arg(1) != "1" {
				continue
			}
			d, err := parseTime(arg(2))
			if err != nil {
				return Sheet{}, fmt.Errorf("line %d: %w", line, err)
			}
			track.Start = d
		case "TITLE":
			if track != nil {
				track.Title = arg(1)
			} else {
				sh.Title = arg(1)
			}
		case "PERFORMER":
			if track != nil {
				track.Performer = arg(1)
			} else {
				sh.Performer = arg(1)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return Sheet{}, err
	}
	for _, f := range sh.Files {
		for _, t := range f.Tracks {
			if t.Start < 0 {
				return Sheet{}, fmt.Errorf("track %d has no INDEX 01", t.Number)
			}
		}
	}
	if len(sh.Files) == 0 {
		return Sheet{}, errors.New("no FILE in the sheet")
	}
	return sh, nil
}

// parseTime reads mm:ss:ff, where ff are CD frames, 75 per second.
func parseTime(s string) (time.Duration, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return 0, fmt.Errorf("index time %q", s)
	}
	var n [3]int
	for i, p := range parts {
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 {
			return 0, fmt.Errorf("index time %q", s)
		}
		n[i] = v
	}
	frames := (n[0]*60+n[1])*75 + n[2]
	return time.Duration(frames) * time.Second / 75, nil
}

// fields splits a line into words; a quoted string is one word.
func fields(line string) []string {
	var out []string
	line = strings.TrimSpace(line)
	for line != "" {
		if line[0] == '"' {
			end := strings.IndexByte(line[1:], '"')
			if end < 0 {
				out = append(out, line[1:])
				break
			}
			out = append(out, line[1:end+1])
			line = strings.TrimSpace(line[end+2:])
			continue
		}
		end := strings.IndexAny(line, " \t")
		if end < 0 {
			out = append(out, line)
			break
		}
		out = append(out, line[:end])
		line = strings.TrimSpace(line[end:])
	}
	return out
}

func decode(b []byte) string {
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	sb.Grow(len(b) * 2)
	for _, c := range b {
		sb.WriteRune(cp1251(c))
	}
	return sb.String()
}

// cp1251 maps a Windows-1251 byte to its rune.
func cp1251(c byte) rune {
	switch {
	case c < 0x80:
		return rune(c)
	case c >= 0xC0:
		return 0x0410 + rune(c-0xC0) // А..я
	}
	return cp1251High[c-0x80]
}

var cp1251High = [64]rune{
	0x0402, 0x0403, 0x201A, 0x0453, 0x201E, 0x2026, 0x2020, 0x2021, 0x20AC, 0x2030, 0x0409, 0x2039, 0x040A, 0x040C, 0x040B, 0x040F,
	0x0452, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014, 0xFFFD, 0x2122, 0x0459, 0x203A, 0x045A, 0x045C, 0x045B, 0x045F,
	0x00A0, 0x040E, 0x045E, 0x0408, 0x00A4, 0x0490, 0x00A6, 0x00A7, 0x0401, 0x00A9, 0x0404, 0x00AB, 0x00AC, 0x00AD, 0x00AE, 0x0407,
	0x00B0, 0x00B1, 0x0406, 0x0456, 0x0491, 0x00B5, 0x00B6, 0x00B7, 0x0451, 0x2116, 0x0454, 0x00BB, 0x0458, 0x0405, 0x0455, 0x0457,
}
