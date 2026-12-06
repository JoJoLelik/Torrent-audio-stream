// Package scheduler decides which files to download and how urgently, from the
// queue and from what the player has opened. Readers handle the exact position
// inside the playing file themselves; the scheduler works at file level.
package scheduler

import (
	"log/slog"
	"slices"
	"strings"
	"sync"

	"torrent-audio-stream/internal/domain"
)

type Mode string

const (
	// ModeListened downloads only what is played or about to be played.
	ModeListened Mode = "listened"
	// ModeAlbum downloads every track of every queued release in the background.
	ModeAlbum Mode = "album"
)

func ParseMode(s string) (Mode, bool) {
	switch Mode(s) {
	case ModeListened, ModeAlbum:
		return Mode(s), true
	}
	return "", false
}

// Plan is the desired priority of one file.
type Plan struct {
	Ref   domain.TrackRef
	File  domain.Priority // whole file
	Edges domain.Priority // pieces covering the first HeadBytes, the last piece and Starts
	// Starts are where the tracks about to play start in the file: the
	// first StartBytes from each are wanted at Edges.
	Starts []int64
}

func (p Plan) equal(q Plan) bool {
	return p.Ref == q.Ref && p.File == q.File && p.Edges == q.Edges && slices.Equal(p.Starts, q.Starts)
}

// Compute returns the plan for every track in play order.
//
//   - current and previously opened tracks: whole file Normal, edges High;
//   - the next lookahead tracks after current: whole file Normal, edges High,
//     so the player finds the header and the tags ready when it moves on;
//   - everything else: Normal in album mode, None in listened mode;
//   - a release being saved is downloaded whole whatever the mode: at least
//     Normal, images included.
//
// A file bigger than maxWhole is not a track but a whole album in one file
// (an image with a .cue). Downloading it whole in listened mode would put
// hundreds of megabytes ahead of the pieces the player is waiting for after a
// seek, so only its edges get a priority and the reader's readahead does the
// rest. maxWhole <= 0 means no limit.
//
// current < 0 means nothing has been opened yet; the first lookahead tracks of
// the queue are then the upcoming ones.
func Compute(tracks []domain.Track, current int, opened map[domain.TrackRef]bool, keep map[string]bool, mode Mode, lookahead int, maxWhole int64) []Plan {
	plans := make([]Plan, len(tracks))
	for i, t := range tracks {
		ref := t.Ref()
		p := Plan{Ref: ref}
		switch {
		case i == current || opened[ref]:
			p.File, p.Edges = domain.PriorityNormal, domain.PriorityHigh
		case i > current && i <= current+lookahead:
			p.File, p.Edges = domain.PriorityNormal, domain.PriorityHigh
		case mode == ModeAlbum:
			p.File, p.Edges = domain.PriorityNormal, domain.PriorityNormal
		default:
			p.File, p.Edges = domain.PriorityNone, domain.PriorityNone
		}
		if mode != ModeAlbum && maxWhole > 0 && t.Size > maxWhole {
			p.File = domain.PriorityNone
		}
		if keep[t.InfoHash] {
			p.File = max(p.File, domain.PriorityNormal)
			p.Edges = max(p.Edges, domain.PriorityNormal)
		}
		plans[i] = p
	}
	return plans
}

// StartsOf returns, for the tracks after the current one in play order, the
// offsets in their files where they start; a track whose start is not known
// yet is left out. current < 0 means nothing has been opened yet.
//
// A player moving on opens the next track at its start, and on a slow swarm
// the pieces there take longer to arrive than a player waits (AIMP 5 s).
// The head of a file is not enough: a track cut from an album image starts
// in the middle of it, and the first piece of an ordinary track holds a few
// seconds of sound at most.
func StartsOf(tracks []domain.Track, current, lookahead int, startOf func(domain.Track) (int64, bool)) map[domain.TrackRef][]int64 {
	out := map[domain.TrackRef][]int64{}
	for i := current + 1; i < len(tracks) && i <= current+lookahead; i++ {
		t := tracks[i]
		off, ok := int64(0), true
		if startOf != nil {
			off, ok = startOf(t)
		}
		if ok && !slices.Contains(out[t.Ref()], off) {
			out[t.Ref()] = append(out[t.Ref()], off)
		}
	}
	for _, s := range out {
		slices.Sort(s)
	}
	return out
}

// Engine is what the scheduler needs from the torrent engine.
type Engine interface {
	SetPlan(hash string, idx int, plan domain.FilePlan) error
}

type Config struct {
	Mode       Mode
	Lookahead  int   // tracks after the current one to prefetch
	HeadBytes  int64 // start of a file treated as its head: header, seek table, cover art
	StartBytes int64 // start of a track about to play fetched first; default 8 MiB, ~50 s of CD FLAC
	// MaxWholeFile is the largest file downloaded whole in listened mode;
	// bigger ones are album images and are read on demand. Default 100 MiB.
	MaxWholeFile int64
}

// Scheduler applies plans to the engine, remembering what it applied so that
// unchanged files are not touched.
type Scheduler struct {
	cfg    Config
	engine Engine

	mu      sync.Mutex
	current *cursor
	opened  map[domain.TrackRef]bool
	// focus: only the current file is downloaded, see Focus.
	focus   bool
	keep    map[string]bool // releases being saved
	applied map[domain.TrackRef]Plan
}

func New(cfg Config, engine Engine) *Scheduler {
	if cfg.Mode == "" {
		cfg.Mode = ModeListened
	}
	if cfg.Lookahead <= 0 {
		cfg.Lookahead = 2
	}
	if cfg.HeadBytes <= 0 {
		cfg.HeadBytes = 1 << 20
	}
	if cfg.StartBytes <= 0 {
		cfg.StartBytes = 8 << 20
	}
	if cfg.MaxWholeFile <= 0 {
		cfg.MaxWholeFile = 100 << 20
	}
	return &Scheduler{
		cfg:     cfg,
		engine:  engine,
		opened:  map[domain.TrackRef]bool{},
		keep:    map[string]bool{},
		applied: map[domain.TrackRef]Plan{},
	}
}

// cursor is the track playing: its file and, for a part of an album image,
// which part.
type cursor struct {
	ref    domain.TrackRef
	number int
}

func (c cursor) is(t domain.Track) bool {
	return t.Ref() == c.ref && (!t.IsPart() || t.Number == c.number)
}

// Focus turns on or off downloading the current file alone, and tells
// whether that changed. A peer serves requests in the order they were made
// and the library never withdraws one, so on a slow swarm whatever else is
// wanted — the next tracks, the files played before, other releases — comes
// before the piece the player waits for. Until the track playing is on
// disk, nothing else is asked for.
func (s *Scheduler) Focus(on bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.focus == on {
		return false
	}
	s.focus = on
	return true
}

// Current returns the file playing and, for a part of an album image, its
// number; false if nothing was opened.
func (s *Scheduler) Current() (domain.TrackRef, int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil {
		return domain.TrackRef{}, 0, false
	}
	return s.current.ref, s.current.number, true
}

// Next returns the tracks that play after the current one, as many as are
// prefetched, and how much of the start of each is; none if nothing was
// opened.
func (s *Scheduler) Next(tracks []domain.Track) ([]domain.Track, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil {
		return nil, s.cfg.StartBytes
	}
	i := slices.IndexFunc(tracks, s.current.is)
	if i < 0 {
		return nil, s.cfg.StartBytes
	}
	return tracks[i+1 : min(len(tracks), i+1+s.cfg.Lookahead)], s.cfg.StartBytes
}

// Wanted returns the files the plan last applied asks the engine for
// whole. Those wanted at the edges only, the starts of the next tracks,
// are not among them: they stop short of the file and would look stuck.
func (s *Scheduler) Wanted() []domain.TrackRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.TrackRef
	for ref, p := range s.applied {
		if p.File != domain.PriorityNone {
			out = append(out, ref)
		}
	}
	slices.SortFunc(out, func(a, b domain.TrackRef) int {
		if a.InfoHash != b.InfoHash {
			return strings.Compare(a.InfoHash, b.InfoHash)
		}
		return a.FileIndex - b.FileIndex
	})
	return out
}

// Opened records that the player opened a track and makes it current.
func (s *Scheduler) Opened(t domain.Track) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := cursor{ref: t.Ref()}
	if t.IsPart() {
		c.number = t.Number
	}
	s.current = &c
	s.opened[t.Ref()] = true
}

// Keep marks a release to be downloaded whole, or unmarks it. Its files are
// planned again on the next Apply.
func (s *Scheduler) Keep(hash string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if on {
		s.keep[hash] = true
	} else {
		delete(s.keep, hash)
	}
	for ref := range s.applied {
		if ref.InfoHash == hash {
			delete(s.applied, ref)
		}
	}
}

// Forget drops state for a release that left the queue.
func (s *Scheduler) Forget(hash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ref := range s.opened {
		if ref.InfoHash == hash {
			delete(s.opened, ref)
		}
	}
	for ref := range s.applied {
		if ref.InfoHash == hash {
			delete(s.applied, ref)
		}
	}
	if s.current != nil && s.current.ref.InfoHash == hash {
		s.current = nil
	}
}

// Apply recomputes the plan for the given tracks, in play order, and pushes
// changes to the engine. startOf tells where a track starts in its file (see
// StartsOf); nil means at the start, which is right for whole files only.
func (s *Scheduler) Apply(tracks []domain.Track, startOf func(domain.Track) (int64, bool)) {
	s.mu.Lock()
	defer s.mu.Unlock()

	current := -1
	if s.current != nil {
		current = slices.IndexFunc(tracks, s.current.is)
	}
	starts := StartsOf(tracks, current, s.cfg.Lookahead, startOf)

	files := uniqueFiles(tracks)
	currentFile := -1
	if s.current != nil {
		currentFile = slices.IndexFunc(files, func(t domain.Track) bool { return t.Ref() == s.current.ref })
	}
	for _, p := range Compute(files, currentFile, s.opened, s.keep, s.cfg.Mode, s.cfg.Lookahead, s.cfg.MaxWholeFile) {
		// The files of the next tracks are among the next files, whose
		// edges are High already.
		p.Starts = starts[p.Ref]
		if s.focus && s.current != nil && p.Ref != s.current.ref {
			p.File, p.Edges, p.Starts = domain.PriorityNone, domain.PriorityNone, nil
		}
		if prev, ok := s.applied[p.Ref]; ok && prev.equal(p) {
			continue
		}
		plan := domain.FilePlan{File: p.File, Edges: p.Edges, Head: s.cfg.HeadBytes, Starts: p.Starts, StartBytes: s.cfg.StartBytes}
		if err := s.engine.SetPlan(p.Ref.InfoHash, p.Ref.FileIndex, plan); err != nil {
			slog.Warn("set priority", "torrent", p.Ref.InfoHash, "file", p.Ref.FileIndex, "err", err)
			continue
		}
		s.applied[p.Ref] = p
	}
}

// uniqueFiles keeps the first track of each file. Tracks cut from one album
// image share the file, and priorities are per file.
func uniqueFiles(tracks []domain.Track) []domain.Track {
	seen := make(map[domain.TrackRef]bool, len(tracks))
	out := make([]domain.Track, 0, len(tracks))
	for _, t := range tracks {
		if !seen[t.Ref()] {
			seen[t.Ref()] = true
			out = append(out, t)
		}
	}
	return out
}
