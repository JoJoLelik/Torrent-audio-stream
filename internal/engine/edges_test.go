package engine

import (
	"context"
	"testing"
	"time"

	"github.com/anacrolix/torrent"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine/enginetest"
)

// Three files of 40 000 bytes with 16 KiB pieces:
//
//	piece:  0     1     2     3     4     5     6     7
//	A:      [-----------]
//	B:                  [-----------]
//	C:                              [-----------------]
//
// Piece 2 is shared by A and B, piece 4 by B and C.
func TestEdgePrioritiesWithSharedPieces(t *testing.T) {
	files := []enginetest.File{
		enginetest.RandomFile("a.flac", 40_000, 1),
		enginetest.RandomFile("b.flac", 40_000, 2),
		enginetest.RandomFile("c.flac", 40_000, 3),
	}
	s := enginetest.NewSwarm(t, "Album", files)

	// No peer is added, so nothing completes and priorities stay observable.
	e, err := New(Config{DataDir: t.TempDir(), ListenHost: "127.0.0.1", NoDHT: true, DisableTrackers: true, NoPortMapping: true})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	src, _ := domain.TorrentSource(s.Torrent)
	hash, err := e.Add(src)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.WaitInfo(ctx, hash); err != nil {
		t.Fatal(err)
	}
	tor, _ := e.get(hash)

	idx := map[string]int{}
	for i, f := range tor.Files() {
		idx[f.DisplayPath()] = i
	}
	a, b, c := idx["a.flac"], idx["b.flac"], idx["c.flac"]

	prios := func() []torrent.PiecePriority {
		out := make([]torrent.PiecePriority, tor.NumPieces())
		for i := range out {
			out[i] = tor.PieceState(i).Priority
		}
		return out
	}
	const (
		N = torrent.PiecePriorityNone
		M = torrent.PiecePriorityNormal
		H = torrent.PiecePriorityHigh
	)
	check := func(step string, want []torrent.PiecePriority) {
		t.Helper()
		got := prios()
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s: priorities %v, want %v", step, got, want)
			}
		}
	}

	// Effective priority reads as None while a piece is being hashed, which
	// happens to every piece right after the torrent is added.
	deadline := time.Now().Add(5 * time.Second)
	for i := 0; i < tor.NumPieces(); {
		if !tor.PieceState(i).Checking {
			i++
			continue
		}
		if time.Now().After(deadline) {
			t.Fatalf("piece %d still being checked", i)
		}
		time.Sleep(10 * time.Millisecond)
	}
	check("initial", []torrent.PiecePriority{N, N, N, N, N, N, N, N})

	must(t, e.SetPriority(hash, a, domain.PriorityNone, domain.PriorityHigh, 1))
	check("A edges", []torrent.PiecePriority{H, N, H, N, N, N, N, N})

	must(t, e.SetPriority(hash, b, domain.PriorityNone, domain.PriorityHigh, 1))
	check("A+B edges", []torrent.PiecePriority{H, N, H, N, H, N, N, N})

	// Dropping A must keep piece 2, which is still B's head.
	must(t, e.SetPriority(hash, a, domain.PriorityNone, domain.PriorityNone, 1))
	check("B edges only", []torrent.PiecePriority{N, N, H, N, H, N, N, N})

	// C as a whole file at Normal: its pieces are Normal, piece 4 stays High.
	must(t, e.SetPriority(hash, c, domain.PriorityNormal, domain.PriorityNone, 1))
	check("B edges, C normal", []torrent.PiecePriority{N, N, H, N, H, M, M, M})

	must(t, e.SetPriority(hash, b, domain.PriorityNone, domain.PriorityNone, 1))
	check("C normal", []torrent.PiecePriority{N, N, N, N, M, M, M, M})

	// The head is in bytes, rounded up to whole pieces: 20 000 bytes of A are
	// pieces 0 and 1.
	must(t, e.SetPriority(hash, a, domain.PriorityNone, domain.PriorityHigh, 20_000))
	check("A head of 20000 bytes", []torrent.PiecePriority{H, H, H, N, M, M, M, M})

	// A track about to play from byte 20 000 of C (offset 100 000, piece 6)
	// gets its start at High besides C's edges, pieces 4 and 7.
	must(t, e.SetPlan(hash, c, domain.FilePlan{File: domain.PriorityNormal, Edges: domain.PriorityHigh, Head: 1, Starts: []int64{20_000}, StartBytes: 1}))
	check("C start", []torrent.PiecePriority{H, H, H, N, H, M, H, H})

	// The start reaches into the next piece when it asks for more bytes.
	must(t, e.SetPlan(hash, a, domain.FilePlan{Edges: domain.PriorityHigh, Head: 1, Starts: []int64{30_000}, StartBytes: 10_000}))
	check("A start over two pieces", []torrent.PiecePriority{H, H, H, N, H, M, H, H})
	must(t, e.SetPlan(hash, a, domain.FilePlan{Edges: domain.PriorityHigh, Head: 1, Starts: []int64{10_000}, StartBytes: 1}))
	check("A start in piece 0", []torrent.PiecePriority{H, N, H, N, H, M, H, H})

	// The track has started: C's start goes back to Normal.
	must(t, e.SetPlan(hash, c, domain.FilePlan{File: domain.PriorityNormal, Edges: domain.PriorityHigh, Head: 1}))
	check("C start dropped", []torrent.PiecePriority{H, N, H, N, H, M, M, H})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
