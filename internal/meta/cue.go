package meta

import (
	"path"
	"slices"
	"strings"

	"torrent-audio-stream/internal/cue"
	"torrent-audio-stream/internal/domain"
)

// IsCue reports whether a torrent file is a CUE sheet.
func IsCue(p string) bool { return strings.EqualFold(path.Ext(p), ".cue") }

// ApplyCue replaces album images with the tracks their sheet lists. cuePath
// is the sheet's path inside the torrent; the images it describes are looked
// up in the same directory. Files of the sheet with fewer than two tracks are
// left alone: such a sheet only describes files that are already tracks.
// It returns the new list and how many images were split.
func ApplyCue(tracks []domain.Track, cuePath string, sh cue.Sheet) ([]domain.Track, int) {
	tracks = slices.Clone(tracks) // callers may still hold the old slice
	dir := path.Dir(cuePath)
	split := 0
	for _, f := range sh.Files {
		if len(f.Tracks) < 2 {
			continue
		}
		i := findImage(tracks, dir, f.Name, len(sh.Files) == 1)
		if i < 0 || tracks[i].IsPart() {
			continue
		}
		img := tracks[i]
		parts := make([]domain.Track, len(f.Tracks))
		for j, ct := range f.Tracks {
			p := img
			p.Number = ct.Number
			p.Title = ct.Title
			if p.Title == "" {
				p.Title = img.Title
			}
			if ct.Performer != "" {
				p.Artist = ct.Performer
			} else if sh.Performer != "" {
				p.Artist = sh.Performer
			}
			if sh.Title != "" {
				p.Album = sh.Title
			}
			p.Start = ct.Start
			if j+1 < len(f.Tracks) {
				p.End = f.Tracks[j+1].Start
			}
			parts[j] = p
		}
		// The first part starts at zero and must still read as a part.
		if parts[0].Start == 0 && parts[0].End == 0 {
			continue
		}
		tracks = append(tracks[:i], append(parts, tracks[i+1:]...)...)
		split++
	}
	return tracks, split
}

// findImage finds the track a sheet's FILE line names: the same name, or the
// same name with another extension (sheets often still say .wav). If the
// sheet has one file and the directory one audio file, that is it.
func findImage(tracks []domain.Track, dir, name string, single bool) int {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	stem := strings.TrimSuffix(name, path.Ext(name))
	exact, byStem, only, inDir := -1, -1, -1, 0
	for i, t := range tracks {
		if path.Dir(t.Path) != dir {
			continue
		}
		inDir++
		only = i
		base := path.Base(t.Path)
		switch {
		case strings.EqualFold(base, name):
			exact = i
		case strings.EqualFold(strings.TrimSuffix(base, path.Ext(base)), stem):
			byStem = i
		}
	}
	switch {
	case exact >= 0:
		return exact
	case byStem >= 0:
		return byStem
	case single && inDir == 1:
		return only
	}
	return -1
}
