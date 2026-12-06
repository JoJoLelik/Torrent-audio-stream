package seedpolicy

import (
	"slices"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
)

var t0 = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

func TestVerdict(t *testing.T) {
	p := Policy{Ratio: 1, MaxTime: 30 * 24 * time.Hour, Idle: 7 * 24 * time.Hour}
	day := 24 * time.Hour
	rel := func(down, up int64, lastUpload time.Time) domain.Release {
		return domain.Release{AddedAt: t0, Seed: domain.SeedStats{Downloaded: down, Uploaded: up, LastUploadAt: lastUpload}}
	}
	for _, tt := range []struct {
		name string
		r    domain.Release
		now  time.Time
		want Verdict
	}{
		{"fresh, owes", rel(100, 0, time.Time{}), t0.Add(time.Hour), Seeding},
		{"paid back exactly", rel(100, 100, t0), t0.Add(time.Hour), RatioReached},
		{"nothing downloaded owes nothing", rel(0, 0, time.Time{}), t0, RatioReached},
		{"idle counts from added when never uploaded", rel(100, 0, time.Time{}), t0.Add(7 * day), Expired},
		{"recent upload keeps it seeding", rel(100, 50, t0.Add(6*day)), t0.Add(10 * day), Seeding},
		{"idle after last upload", rel(100, 50, t0.Add(6*day)), t0.Add(13 * day), Expired},
		{"max time even while uploading", rel(100, 50, t0.Add(29*day)), t0.Add(30 * day), Expired},
	} {
		if got := p.Verdict(tt.r, tt.now); got != tt.want {
			t.Errorf("%s: %s, want %s", tt.name, got, tt.want)
		}
	}

	if got := (Policy{Ratio: 1}).Verdict(rel(100, 0, time.Time{}), t0.Add(1000*day)); got != Seeding {
		t.Errorf("no fallbacks: %s, want seeding forever", got)
	}
}

func TestEvict(t *testing.T) {
	at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }
	cands := []Candidate{
		{InfoHash: "queued-done", Size: 100, Queued: true, Verdict: RatioReached, LastUsed: at(0)},
		{InfoHash: "owes-old", Size: 100, Verdict: Seeding, LastUsed: at(1)},
		{InfoHash: "done-new", Size: 100, Verdict: RatioReached, LastUsed: at(5)},
		{InfoHash: "expired-old", Size: 100, Verdict: Expired, LastUsed: at(2)},
		{InfoHash: "owes-new", Size: 100, Verdict: Seeding, LastUsed: at(6)},
		{InfoHash: "spare-new", Size: 100, Spare: true, Verdict: Seeding, LastUsed: at(7)},
		{InfoHash: "spare-queued", Size: 100, Spare: true, Queued: true, Verdict: Seeding, LastUsed: at(0)},
	}
	for _, tt := range []struct {
		used, limit int64
		want        []string
	}{
		{700, 0, nil},                     // no limit
		{700, 700, nil},                   // fits
		{700, 650, []string{"spare-new"}}, // never listened to: first, owing or not
		{700, 550, []string{"spare-new", "expired-old"}},
		{700, 400, []string{"spare-new", "expired-old", "done-new"}},
		{700, 350, []string{"spare-new", "expired-old", "done-new", "owes-old"}},
		{700, 10, []string{"spare-new", "expired-old", "done-new", "owes-old", "owes-new"}}, // queue is never touched
	} {
		if got := Evict(cands, tt.used, tt.limit); !slices.Equal(got, tt.want) {
			t.Errorf("used %d limit %d: %v, want %v", tt.used, tt.limit, got, tt.want)
		}
	}
}
