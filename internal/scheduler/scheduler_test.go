package scheduler

import (
	"slices"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
)

const (
	none   = domain.PriorityNone
	normal = domain.PriorityNormal
	high   = domain.PriorityHigh
)

func tracks(n int) []domain.Track {
	out := make([]domain.Track, n)
	for i := range out {
		out[i] = domain.Track{InfoHash: "h", FileIndex: i}
	}
	return out
}

func prios(plans []Plan) [][2]domain.Priority {
	out := make([][2]domain.Priority, len(plans))
	for i, p := range plans {
		out[i] = [2]domain.Priority{p.File, p.Edges}
	}
	return out
}

func eq(t *testing.T, got []Plan, want [][2]domain.Priority) {
	t.Helper()
	g := prios(got)
	if len(g) != len(want) {
		t.Fatalf("len %d, want %d", len(g), len(want))
	}
	for i := range want {
		if g[i] != want[i] {
			t.Fatalf("plan = %v, want %v", g, want)
		}
	}
}

func TestComputeNothingOpened(t *testing.T) {
	got := Compute(tracks(5), -1, nil, nil, ModeListened, 2, 0)
	eq(t, got, [][2]domain.Priority{
		{normal, high}, {normal, high}, {none, none}, {none, none}, {none, none},
	})
}

func TestComputeListened(t *testing.T) {
	tr := tracks(6)
	opened := map[domain.TrackRef]bool{tr[0].Ref(): true, tr[2].Ref(): true}
	got := Compute(tr, 2, opened, nil, ModeListened, 2, 0)
	eq(t, got, [][2]domain.Priority{
		{normal, high}, // played earlier: keep finishing it, it will be seeded
		{none, none},   // skipped
		{normal, high}, // current
		{normal, high}, // next
		{normal, high}, // next
		{none, none},
	})
}

func TestComputeAlbum(t *testing.T) {
	got := Compute(tracks(5), 0, nil, nil, ModeAlbum, 1, 0)
	eq(t, got, [][2]domain.Priority{
		{normal, high}, {normal, high}, {normal, normal}, {normal, normal}, {normal, normal},
	})
}

type fakeEngine struct{ calls []Plan }

func (f *fakeEngine) SetPlan(hash string, idx int, p domain.FilePlan) error {
	f.calls = append(f.calls, Plan{Ref: domain.TrackRef{InfoHash: hash, FileIndex: idx}, File: p.File, Edges: p.Edges, Starts: p.Starts})
	return nil
}

func TestSchedulerAppliesOnlyChanges(t *testing.T) {
	fe := &fakeEngine{}
	s := New(Config{Mode: ModeListened, Lookahead: 1}, fe)
	tr := tracks(4)

	s.Apply(tr, nil)
	if len(fe.calls) != 4 {
		t.Fatalf("first apply: %d calls", len(fe.calls))
	}
	fe.calls = nil
	s.Apply(tr, nil)
	if len(fe.calls) != 0 {
		t.Fatalf("unchanged apply made %d calls", len(fe.calls))
	}

	// Before anything was opened, only track 0 was upcoming (lookahead 1).
	// The player jumps to track 2: 2 becomes current, 3 upcoming, 0 drops to
	// None because it was never opened. Track 1 stays None and is not touched.
	s.Opened(tr[2])
	s.Apply(tr, nil)
	changed := map[int]Plan{}
	for _, c := range fe.calls {
		changed[c.Ref.FileIndex] = c
	}
	if len(changed) != 3 {
		t.Fatalf("changed %v, want tracks 0, 2, 3", changed)
	}
	if _, ok := changed[1]; ok {
		t.Errorf("track 1 did not change and should not be re-applied")
	}
	for _, i := range []int{2, 3} {
		if c := changed[i]; c.File != normal || c.Edges != high {
			t.Errorf("track %d: %+v", i, c)
		}
	}
	if c := changed[0]; c.File != none || c.Edges != none {
		t.Errorf("track 0: %+v", c)
	}
}

func TestForget(t *testing.T) {
	fe := &fakeEngine{}
	s := New(Config{}, fe)
	tr := tracks(2)
	s.Opened(tr[1])
	s.Apply(tr, nil)
	s.Forget("h")
	if s.current != nil || len(s.opened) != 0 || len(s.applied) != 0 {
		t.Fatal("state not cleared")
	}
}

// Album images (one big file per album) are never downloaded whole in
// listened mode: they keep only their edges, the reader fetches the rest.
func TestComputeImagesOnlyEdges(t *testing.T) {
	tr := tracks(4)
	tr[1].Size = 300 << 20 // image, current
	tr[2].Size = 300 << 20 // image, lookahead
	tr[3].Size = 30 << 20  // ordinary track, lookahead
	got := Compute(tr, 1, nil, nil, ModeListened, 2, 100<<20)
	eq(t, got, [][2]domain.Priority{{none, none}, {none, high}, {none, high}, {normal, high}})

	// Album mode still asks for everything.
	got = Compute(tr, 1, nil, nil, ModeAlbum, 2, 100<<20)
	eq(t, got, [][2]domain.Priority{{normal, normal}, {normal, high}, {normal, high}, {normal, high}})
}

// A release being saved is downloaded whole in listened mode, its images
// too; the edges of what is about to play stay High.
func TestComputeKeep(t *testing.T) {
	tr := append(tracks(3), domain.Track{InfoHash: "s", FileIndex: 0, Size: 300 << 20}, domain.Track{InfoHash: "s", FileIndex: 1})
	got := Compute(tr, 1, nil, map[string]bool{"s": true}, ModeListened, 2, 100<<20)
	eq(t, got, [][2]domain.Priority{{none, none}, {normal, high}, {normal, high}, {normal, high}, {normal, normal}})
}

// image is n tracks cut from one album image, file 7.
func image(n int) []domain.Track {
	out := make([]domain.Track, n)
	for i := range out {
		out[i] = domain.Track{InfoHash: "h", FileIndex: 7, Number: i + 1, Size: 300 << 20,
			Start: time.Duration(i) * time.Minute, End: time.Duration(i+1) * time.Minute}
	}
	return out
}

func partStart(t domain.Track) (int64, bool) {
	if !t.IsPart() {
		return 0, true
	}
	if t.Number == 3 {
		return 0, false // not cut yet
	}
	return int64(t.Number-1) * 100, true
}

func byNumber(t domain.Track) (int64, bool) {
	if !t.IsPart() {
		return 0, true
	}
	return int64(t.Number-1) * 100, true
}

// The tracks after the current one are counted in play order, not by file:
// the next parts of an image are in the file playing.
func TestStartsOf(t *testing.T) {
	tr := append(image(4), domain.Track{InfoHash: "h", FileIndex: 8}, domain.Track{InfoHash: "h", FileIndex: 9})
	got := StartsOf(tr, 0, 2, partStart)
	if len(got) != 1 || !slices.Equal(got[tr[0].Ref()], []int64{100}) {
		t.Fatalf("after part 1: %v, want file 7 at 100 (part 3 is not cut)", got)
	}
	got = StartsOf(tr, 3, 2, partStart)
	if len(got) != 2 || !slices.Equal(got[tr[4].Ref()], []int64{0}) || !slices.Equal(got[tr[5].Ref()], []int64{0}) {
		t.Fatalf("after the last part: %v, want files 8 and 9 at 0", got)
	}
	got = StartsOf(tr, -1, 2, partStart)
	if len(got) != 1 || !slices.Equal(got[tr[0].Ref()], []int64{0, 100}) {
		t.Fatalf("nothing opened: %v, want file 7 at 0 and 100", got)
	}
}

// The image playing gets the start of its next parts at High, though as an
// image it is never downloaded whole; a part opened is current by number.
func TestApplyStartsOfParts(t *testing.T) {
	fe := &fakeEngine{}
	s := New(Config{Mode: ModeListened, Lookahead: 2}, fe)
	tr := append(image(5), domain.Track{InfoHash: "h", FileIndex: 8})
	s.Opened(tr[1])
	s.Apply(tr, byNumber)
	got := map[int]Plan{}
	for _, c := range fe.calls {
		got[c.Ref.FileIndex] = c
	}
	if p := got[7]; p.File != none || p.Edges != high || !slices.Equal(p.Starts, []int64{200, 300}) {
		t.Errorf("image: %+v, want edges High from parts 3 and 4", p)
	}
	if p := got[8]; p.File != normal || p.Edges != high || len(p.Starts) != 0 {
		t.Errorf("next file: %+v, want lookahead by file, no start (not among the next 2 tracks)", p)
	}

	// Moving on to part 4: the image is planned again, the next file's start too.
	fe.calls = nil
	s.Opened(tr[3])
	s.Apply(tr, byNumber)
	got = map[int]Plan{}
	for _, c := range fe.calls {
		got[c.Ref.FileIndex] = c
	}
	if p := got[7]; !slices.Equal(p.Starts, []int64{400}) {
		t.Errorf("image after part 4: %+v", p)
	}
	if p := got[8]; !slices.Equal(p.Starts, []int64{0}) {
		t.Errorf("next file after part 4: %+v", p)
	}
}

// In focus only the file playing is wanted: not the next ones, not those
// played before, not a release being saved. Its own next part still is.
func TestApplyFocus(t *testing.T) {
	fe := &fakeEngine{}
	s := New(Config{Mode: ModeListened, Lookahead: 2}, fe)
	s.Keep("s", true)
	tr := append(image(3), tracks(3)...)
	tr = append(tr, domain.Track{InfoHash: "s", FileIndex: 0})
	s.Opened(tr[3]) // played before
	s.Opened(tr[0])
	if !s.Focus(true) || s.Focus(true) {
		t.Fatal("Focus does not tell a change")
	}
	s.Apply(tr, byNumber)
	got := map[domain.TrackRef]Plan{}
	for _, c := range fe.calls {
		got[c.Ref] = c
	}
	if p := got[tr[0].Ref()]; p.Edges != high || !slices.Equal(p.Starts, []int64{100, 200}) {
		t.Errorf("the image playing: %+v", p)
	}
	for _, i := range []int{3, 4, 6} {
		if p := got[tr[i].Ref()]; p.File != none || p.Edges != none || p.Starts != nil {
			t.Errorf("file %v in focus: %+v", tr[i].Ref(), p)
		}
	}
	if ref, n, ok := s.Current(); !ok || ref != tr[0].Ref() || n != 1 {
		t.Errorf("current %v %d %v", ref, n, ok)
	}

	// Out of focus: as before.
	fe.calls = nil
	s.Focus(false)
	s.Apply(tr, byNumber)
	for _, c := range fe.calls {
		if c.Ref == tr[3].Ref() && c.File != normal {
			t.Errorf("played before, out of focus: %+v", c)
		}
	}
	if len(fe.calls) == 0 {
		t.Error("nothing applied out of focus")
	}
}

func TestNext(t *testing.T) {
	s := New(Config{Lookahead: 2}, &fakeEngine{})
	tr := append(image(3), tracks(2)...)
	if next, n := s.Next(tr); next != nil || n != 8<<20 {
		t.Errorf("nothing opened: %v %d", next, n)
	}
	s.Opened(tr[1])
	if next, _ := s.Next(tr); len(next) != 2 || next[0].Number != 3 || next[1].Ref() != tr[3].Ref() {
		t.Errorf("after part 2: %+v", next)
	}
	s.Opened(tr[4])
	if next, _ := s.Next(tr); len(next) != 0 {
		t.Errorf("after the last: %+v", next)
	}
}
