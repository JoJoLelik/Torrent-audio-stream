// Package meta turns a torrent's file list into an album: which files are audio,
// in what order they play, and what they are called. Phase 1 works from paths
// only; reading tags from the audio data comes later.
package meta

import (
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"torrent-audio-stream/internal/domain"
)

var audioMIME = map[string]string{
	".flac": "audio/flac",
	".ape":  "audio/x-ape",
	".wv":   "audio/x-wavpack",
	".m4a":  "audio/mp4",
	".alac": "audio/mp4",
	".wav":  "audio/wav",
	".aif":  "audio/aiff",
	".aiff": "audio/aiff",
	".dsf":  "audio/x-dsf",
	".dff":  "audio/x-dff",
	".tak":  "audio/x-tak",
	".ogg":  "audio/ogg",
	".opus": "audio/ogg",
	".mp3":  "audio/mpeg",
}

// MIME returns the content type for an audio file, or "" if the file is not audio.
func MIME(p string) string {
	return audioMIME[strings.ToLower(path.Ext(p))]
}

var (
	// "CD1", "CD 2", "Disc 3", "Disk-1", "disc_02"
	discDirRe = regexp.MustCompile(`(?i)^(?:cd|dis[ck])[\s._-]*(\d{1,2})\b`)
	// "1-01 Title", "2.05 - Title" (disc-track)
	discTrackRe = regexp.MustCompile(`^(\d)[-.](\d{1,3})(?:\s*[-.)]\s*|\s+)(.+)$`)
	// "01 - Title", "01. Title", "01) Title", "01 Title"
	trackRe = regexp.MustCompile(`^(\d{1,3})(?:\s*[-.)]\s*|\s+)(.+)$`)
	// trailing " - 2023", " (2023)", " [FLAC]", " [24-96]" and combinations
	tailNoiseRe = regexp.MustCompile(`(?:\s*(?:\([^)]*\)|\[[^\]]*\]|-\s*\d{4}))+\s*$`)
	// leading "1959 - ", "(2001) "
	leadYearRe = regexp.MustCompile(`^\(?\d{4}\)?\s*[-.]?\s*`)
	// "1995", "(1995)", "[1995]"
	yearRe = regexp.MustCompile(`^[(\[]?\d{4}[)\]]?$`)
)

// ParseFileName extracts disc, track number and title from a file name (no directories).
func ParseFileName(name string) (disc, number int, title string) {
	base := strings.TrimSuffix(name, path.Ext(name))
	base = strings.TrimSpace(strings.ReplaceAll(base, "_", " "))
	if m := discTrackRe.FindStringSubmatch(base); m != nil {
		disc, _ = strconv.Atoi(m[1])
		number, _ = strconv.Atoi(m[2])
		return disc, number, cleanTitle(m[3])
	}
	if m := trackRe.FindStringSubmatch(base); m != nil {
		number, _ = strconv.Atoi(m[1])
		return 0, number, cleanTitle(m[2])
	}
	return 0, 0, base
}

func cleanTitle(s string) string {
	return strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(s), "-. "))
}

// ParseAlbumName splits "Artist - Album (year) [format]" into artist and album.
func ParseAlbumName(name string) (artist, album string) {
	name = strings.TrimSpace(strings.ReplaceAll(name, "_", " "))
	if a, b, ok := strings.Cut(name, " - "); ok && !yearRe.MatchString(strings.TrimSpace(a)) {
		artist = strings.TrimSpace(a)
		album = b
	} else {
		album = name
	}
	album = strings.TrimSpace(tailNoiseRe.ReplaceAllString(album, ""))
	if stripped := strings.TrimSpace(leadYearRe.ReplaceAllString(album, "")); stripped != "" {
		album = stripped
	}
	if album == "" {
		album = strings.TrimSpace(name)
	}
	return artist, album
}

// BuildTracks selects audio files and returns them as tracks in play order.
// torrentName is the torrent's name, used for artist/album when the files sit
// directly in the torrent root.
func BuildTracks(infoHash, torrentName string, files []domain.FileInfo) []domain.Track {
	var tracks []domain.Track
	for _, f := range files {
		mime := MIME(f.Path)
		if mime == "" {
			continue
		}
		disc := 0
		var albumDirs []string
		if dir := path.Dir(f.Path); dir != "." {
			for d := range strings.SplitSeq(dir, "/") {
				if m := discDirRe.FindStringSubmatch(d); m != nil {
					disc, _ = strconv.Atoi(m[1])
					continue
				}
				albumDirs = append(albumDirs, d)
			}
		}
		albumSrc := torrentName
		if len(albumDirs) > 0 {
			albumSrc = albumDirs[len(albumDirs)-1]
		}
		artist, album := ParseAlbumName(albumSrc)
		if artist == "" && albumSrc != torrentName {
			artist, _ = ParseAlbumName(torrentName)
		}

		fDisc, number, title := ParseFileName(path.Base(f.Path))
		if fDisc != 0 {
			disc = fDisc
		}
		tracks = append(tracks, domain.Track{
			InfoHash:  infoHash,
			FileIndex: f.Index,
			Path:      f.Path,
			Disc:      disc,
			Number:    number,
			Title:     title,
			Artist:    artist,
			Album:     album,
			Size:      f.Length,
			MIME:      mime,
		})
	}
	SortTracks(tracks)
	return tracks
}

// SortTracks orders tracks by album directory, disc, track number, then path.
func SortTracks(tracks []domain.Track) {
	sort.SliceStable(tracks, func(i, j int) bool {
		a, b := tracks[i], tracks[j]
		if da, db := AlbumDir(a.Path), AlbumDir(b.Path); da != db {
			return da < db
		}
		if a.Disc != b.Disc {
			return a.Disc < b.Disc
		}
		if a.Number != 0 && b.Number != 0 && a.Number != b.Number {
			return a.Number < b.Number
		}
		return a.Path < b.Path
	})
}

// AlbumDir is the file's directory with a disc subdirectory removed, so that
// CD1/CD2 of one album stay together and sort by disc number.
func AlbumDir(p string) string {
	dir := path.Dir(p)
	if discDirRe.MatchString(path.Base(dir)) {
		return path.Dir(dir)
	}
	return dir
}
