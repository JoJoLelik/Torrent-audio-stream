package server

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
)

// slowReader returns its data after a delay, like a piece still downloading.
type slowReader struct {
	io.ReadSeekCloser
	delay time.Duration
}

func (r slowReader) Read(p []byte) (int, error) {
	time.Sleep(r.delay)
	return r.ReadSeekCloser.Read(p)
}

type nopCloser struct{ io.ReadSeeker }

func (nopCloser) Close() error { return nil }

func TestPlayerPreemptsHeaders(t *testing.T) {
	s := &Service{}
	none := domain.TrackRef{}
	playing := domain.TrackRef{InfoHash: "a", FileIndex: 1}
	if !s.calm(none) {
		t.Fatal("calm at start")
	}

	// A read served from disk does not hold anything back.
	fast := &playerReader{ReadSeekCloser: nopCloser{strings.NewReader("abc")}, s: s, ref: playing}
	hctx, done := s.headContext(context.Background(), none)
	if _, err := fast.Read(make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	if hctx.Err() != nil || !s.calm(none) {
		t.Fatal("a fast read cancelled a header read")
	}
	if done() {
		t.Error("not preempted, but done says so")
	}

	// A read that waits cancels the background reads of other files in
	// flight and holds back new ones while it waits and calmFor after; those
	// of its own file go on.
	hctx, done = s.headContext(context.Background(), none)
	same, sameDone := s.headContext(context.Background(), playing)
	slow := &playerReader{ReadSeekCloser: slowReader{nopCloser{strings.NewReader("abc")}, 300 * time.Millisecond}, s: s, ref: playing}
	got := make(chan [2]bool)
	go func() {
		time.Sleep(200 * time.Millisecond)
		got <- [2]bool{s.calm(none), s.calm(playing)}
	}()
	if _, err := slow.Read(make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	if c := <-got; c[0] || !c[1] {
		t.Errorf("calm while the player waits: others %v, its own file %v", c[0], c[1])
	}
	if hctx.Err() == nil || !done() {
		t.Error("the header read was not preempted")
	}
	if same.Err() != nil || sameDone() {
		t.Error("a read of the player's own file was preempted")
	}
	if s.calm(none) || !s.calm(playing) {
		t.Error("right after the player waited")
	}
	s.play.mu.Lock()
	s.play.last[playing] = time.Now().Add(-calmFor)
	s.play.mu.Unlock()
	if !s.calm(none) {
		t.Error("not calm calmFor after")
	}

	// waitCalm gives up with its context.
	s.stall(playing)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if s.waitCalm(ctx, none) {
		t.Error("waitCalm while stalled")
	}
}
