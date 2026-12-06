package server_test

import (
	"strconv"
	"sync"
	"testing"
	"time"

	"torrent-audio-stream/internal/engine/enginetest"
	"torrent-audio-stream/internal/scheduler"
)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// A release out of the queue that has paid back its upload rests once
// nothing reads it, and a track of it still plays. A release that cannot
// download rests once stalled and is woken later to try again.
func TestReleasesOfNoUseRest(t *testing.T) {
	c := &clock{now: time.Now()}
	dataDir := engineDir(t)
	opts := storeOpts(t, dataDir, 0)
	opts.Now = c.Now
	e := newEnvWith(t, scheduler.ModeListened, dataDir, opts)

	swarm := enginetest.NewSwarm(t, "Artist - Album", audioOnly())
	paid := downloadAndSeed(t, e, swarm)
	if code := e.delete(paid.InfoHash, ""); code != 204 {
		t.Fatalf("remove from queue: %d", code)
	}
	e.svc.Housekeep()
	if e.eng.Resting(paid.InfoHash) {
		t.Fatal("rests right after it was played")
	}
	c.add(11 * time.Minute)
	e.svc.Housekeep()
	if !e.eng.Resting(paid.InfoHash) {
		t.Fatal("not resting, out of the queue and paid back")
	}
	tr := paid.Tracks[0]
	resp, body := e.get(e.http.URL+"/t/"+paid.InfoHash+"/"+strconv.Itoa(tr.FileIndex), nil)
	if resp.StatusCode != 200 || int64(len(body)) != tr.Size {
		t.Fatalf("play a resting release: %d, %d bytes", resp.StatusCode, len(body))
	}
	if e.eng.Resting(paid.InfoHash) {
		t.Error("resting after it was played")
	}

	// No peer: in the queue, nothing ever moves.
	other := enginetest.NewSwarm(t, "Artist - Other", audioOnly()[:1])
	code, stuck := e.add(other.Torrent)
	if code != 201 {
		t.Fatalf("add: %d", code)
	}
	e.svc.Housekeep()
	c.add(11 * time.Minute)
	e.svc.Housekeep()
	if e.eng.Resting(stuck.InfoHash) {
		t.Fatal("rests before it is found stalled")
	}
	c.add(5 * time.Minute)
	e.svc.Housekeep()
	if !e.eng.Resting(stuck.InfoHash) {
		t.Fatal("stalled, not resting")
	}
	// Its header reads, waiting when it was put to rest, stop and do not
	// wake it again.
	time.Sleep(500 * time.Millisecond)
	if !e.eng.Resting(stuck.InfoHash) {
		t.Fatal("woken by its header reads")
	}
	c.add(7 * time.Minute) // the first rest is 7.5 to 15 minutes
	e.svc.Housekeep()
	if !e.eng.Resting(stuck.InfoHash) {
		t.Fatal("woken too soon")
	}
	c.add(8 * time.Minute)
	e.svc.Housekeep()
	if e.eng.Resting(stuck.InfoHash) {
		t.Fatal("not woken to try again")
	}
	if !e.eng.Wants(stuck.InfoHash) {
		t.Error("woken without its plans")
	}
}
