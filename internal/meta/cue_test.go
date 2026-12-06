package meta

import (
	"testing"
	"time"

	"torrent-audio-stream/internal/cue"
	"torrent-audio-stream/internal/domain"
)

func sheet(file string, starts ...time.Duration) cue.Sheet {
	f := cue.File{Name: file}
	for i, s := range starts {
		f.Tracks = append(f.Tracks, cue.Track{Number: i + 1, Title: "Song " + string(rune('A'+i)), Start: s})
	}
	return cue.Sheet{Performer: "Band", Title: "Record", Files: []cue.File{f}}
}

func TestApplyCueSplitsImage(t *testing.T) {
	tracks := BuildTracks("h", "Band - Disco", []domain.FileInfo{
		{Index: 0, Path: "1990 - First/Band - First.flac", Length: 100},
		{Index: 1, Path: "1991 - Second/Band - Second.flac", Length: 200},
	})
	// The sheet still names the .wav it was ripped to.
	got, n := ApplyCue(tracks, "1990 - First/Band - First.cue", sheet("Band - First.wav", 0, time.Minute, 3*time.Minute))
	if n != 1 || len(got) != 4 {
		t.Fatalf("split %d, tracks %+v", n, got)
	}
	want := []struct {
		num        int
		title      string
		start, end time.Duration
	}{
		{1, "Song A", 0, time.Minute},
		{2, "Song B", time.Minute, 3 * time.Minute},
		{3, "Song C", 3 * time.Minute, 0},
	}
	for i, w := range want {
		p := got[i]
		if p.FileIndex != 0 || p.Number != w.num || p.Title != w.title || p.Start != w.start || p.End != w.end ||
			p.Artist != "Band" || p.Album != "Record" || !p.IsPart() || p.Size != 100 {
			t.Errorf("part %d: %+v", i, p)
		}
	}
	if got[3].FileIndex != 1 || got[3].IsPart() {
		t.Errorf("other album touched: %+v", got[3])
	}

	// Applying the same sheet again changes nothing.
	again, n := ApplyCue(got, "1990 - First/Band - First.cue", sheet("Band - First.wav", 0, time.Minute, 3*time.Minute))
	if n != 0 || len(again) != 4 {
		t.Errorf("second apply: %d, %d tracks", n, len(again))
	}
}

func TestApplyCueLeavesTracksAlone(t *testing.T) {
	tracks := BuildTracks("h", "Band - Album", []domain.FileInfo{
		{Index: 0, Path: "Album/01 - A.flac", Length: 10},
		{Index: 1, Path: "Album/02 - B.flac", Length: 10},
	})
	// A sheet for per-track files: one track per FILE.
	sh := cue.Sheet{Files: []cue.File{
		{Name: "01 - A.flac", Tracks: []cue.Track{{Number: 1, Title: "A"}}},
		{Name: "02 - B.flac", Tracks: []cue.Track{{Number: 2, Title: "B"}}},
	}}
	if got, n := ApplyCue(tracks, "Album/Album.cue", sh); n != 0 || len(got) != 2 || got[0].IsPart() {
		t.Errorf("split %d: %+v", n, got)
	}
	// A sheet naming a file that is not there.
	if _, n := ApplyCue(tracks, "Album/Album.cue", sheet("Other.wav", 0, time.Minute)); n != 0 {
		t.Errorf("split a file the sheet does not name")
	}
}

func TestApplyCueOnlyAudioInDir(t *testing.T) {
	tracks := BuildTracks("h", "Band - Album", []domain.FileInfo{{Index: 3, Path: "Album/image.ape", Length: 10}})
	got, n := ApplyCue(tracks, "Album/Band - Album.cue", sheet("CDImage.wav", 0, time.Minute))
	if n != 1 || len(got) != 2 || got[1].FileIndex != 3 {
		t.Errorf("split %d: %+v", n, got)
	}
}
