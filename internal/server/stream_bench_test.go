package server_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/engine"
	"torrent-audio-stream/internal/engine/enginetest"
	"torrent-audio-stream/internal/httpapi"
	"torrent-audio-stream/internal/scheduler"
	"torrent-audio-stream/internal/server"
)

// TestStreamSlowSwarm plays an album on a slow swarm the way AIMP does and
// reports how long each track waited: 2 MiB pieces, seeders giving 200, 50
// and 25 KB/s. Not smaller: a peer is asked for 16 KiB at a time, and a
// 16 KiB request to a seeder made 16 times slower takes 10 s.
// Minutes long and hundreds of MB of temporary files, so only with
// TAS_STREAM_BENCH=1.
func TestStreamSlowSwarm(t *testing.T) {
	if os.Getenv("TAS_STREAM_BENCH") == "" {
		t.Skip("TAS_STREAM_BENCH=1 to run")
	}
	const bitrate = 120 << 10
	piece := 2 << 20
	if p, _ := strconv.Atoi(os.Getenv("TAS_BENCH_PIECE")); p > 0 {
		piece = p
	}
	track := 4 * piece // 68 s at the bitrate with 2 MiB pieces
	var files []enginetest.File
	for i := range 4 {
		files = append(files, enginetest.RandomFile(fmt.Sprintf("A/%02d.flac", i+1), track+i*1000, uint64(i+1)))
	}
	// A discography's other albums: their headers and sheets are what
	// gets downloaded in the background.
	for i := range 11 {
		files = append(files, enginetest.RandomFile(fmt.Sprintf("B%02d/01.flac", i), track, uint64(100+i)),
			enginetest.File{Path: fmt.Sprintf("B%02d/album.cue", i), Data: []byte(`FILE "01.flac" WAVE` + "\n")})
	}
	swarm := enginetest.NewSlowSwarm(t, "Discography", files, int64(piece), []int{200 << 10, 50 << 10, 25 << 10})

	eng, err := engine.New(engine.Config{DataDir: t.TempDir(), ListenHost: "127.0.0.1", NoDHT: true,
		DisableTrackers: true, NoPortMapping: true, Readahead: 4 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	sched := scheduler.New(scheduler.Config{Mode: scheduler.ModeListened, Lookahead: 2, HeadBytes: 1 << 20, StartBytes: 8 << 20}, eng)
	svc := server.NewService(eng, sched, server.Options{Interval: -1})
	defer svc.Close()
	srv := httptest.NewServer(httpapi.New(httpapi.Config{Version: "test", AddWait: 5 * time.Second}, svc))
	defer srv.Close()
	e := &env{t: t, eng: eng, svc: svc, http: srv}
	_, rel := e.add(swarm.Torrent)
	for _, s := range swarm.Seeders {
		if err := eng.AddPeer(rel.InfoHash, s); err != nil {
			t.Fatal(err)
		}
	}
	// Played a while after adding (TAS_BENCH_WAIT seconds), or at once:
	// headers read on adding bring the start of each track.
	wait := 3 * time.Second
	if w, _ := strconv.Atoi(os.Getenv("TAS_BENCH_WAIT")); w > 0 {
		wait = time.Duration(w) * time.Second
	}
	time.Sleep(wait)

	r := release(t, svc, rel.InfoHash)
	url := func(path string) (string, int64) {
		for _, tr := range r.Tracks {
			if tr.Path == path {
				return fmt.Sprintf("%s/t/%s/%d/x.flac", srv.URL, rel.InfoHash, tr.FileIndex), tr.Size
			}
		}
		t.Fatalf("no %s", path)
		return "", 0
	}
	var out []string
	skipped := 0
	play := func(path string, limit time.Duration) {
		u, size := url(path)
		res := aimp(u, size, bitrate, limit)
		if res.skipped {
			skipped++
		}
		out = append(out, fmt.Sprintf("%-10s %s", path, res))
	}
	for i := range 4 {
		play(fmt.Sprintf("A/%02d.flac", i+1), time.Hour)
	}
	for _, b := range []string{"B02", "B07", "B10"} {
		play(b+"/01.flac", 15*time.Second)
	}
	st, _ := eng.Status(rel.InfoHash)
	t.Logf("pieces of %d KiB, %s\n%s\nskipped %d of 7", piece>>10, swarmOf(st), strings.Join(out, "\n"), skipped)
	if skipped > 0 {
		t.Errorf("AIMP would have skipped %d tracks", skipped)
	}
}

func swarmOf(st domain.TransferStats) string {
	return fmt.Sprintf("%d MiB downloaded from %d seeders", st.Downloaded>>20, st.Seeders)
}

type aimpResult struct {
	first, gap time.Duration
	skipped    bool
	got, size  int64
}

func (r aimpResult) String() string {
	s := fmt.Sprintf("first byte %4.1fs, longest wait %4.1fs, %d/%d KiB", r.first.Seconds(), r.gap.Seconds(), r.got>>10, r.size>>10)
	if r.skipped {
		s += "  SKIPPED"
	}
	return s
}

// aimp reads a track as AIMP does: at the bitrate once data comes; after
// 5 s without data it asks again from where it stopped, and after 5 s more
// it goes on to the next track.
func aimp(url string, size int64, bitrate float64, limit time.Duration) aimpResult {
	res := aimpResult{size: size, first: -1}
	start := time.Now()
	var last time.Time
	fails := 0
	for res.got < size && time.Since(start) < limit {
		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if res.got > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", res.got))
		}
		chunks := make(chan int)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(chunks)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			buf := make([]byte, 16<<10)
			for {
				n, err := resp.Body.Read(buf)
				if n > 0 {
					select {
					case chunks <- n:
					case <-ctx.Done():
						return
					}
				}
				if err != nil {
					if err != io.EOF {
						return
					}
					return
				}
			}
		}()
		timer := time.NewTimer(5 * time.Second)
	read:
		for {
			select {
			case n, ok := <-chunks:
				if !ok {
					break read
				}
				now := time.Now()
				if res.first < 0 {
					res.first = now.Sub(start)
				} else if g := now.Sub(last); g > res.gap {
					res.gap = g
				}
				last = now
				res.got += int64(n)
				fails = 0
				// The player's buffer: no faster than the bitrate.
				if ahead := time.Duration(float64(res.got)/bitrate*float64(time.Second)) - now.Sub(start.Add(res.first)); ahead > 0 {
					time.Sleep(min(ahead, time.Second))
				}
				timer.Reset(5 * time.Second)
				if res.got >= size || time.Since(start) > limit {
					break read
				}
			case <-timer.C:
				fails++
				break read
			}
		}
		timer.Stop()
		cancel()
		wg.Wait()
		if fails >= 2 {
			res.skipped = true
			if res.first < 0 {
				res.first = time.Since(start)
			}
			break
		}
	}
	if res.first < 0 {
		res.first = time.Since(start)
	}
	if !last.IsZero() && res.got < size && !res.skipped {
		if g := time.Since(last); g > res.gap {
			res.gap = g
		}
	}
	return res
}
