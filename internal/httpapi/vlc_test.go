package httpapi

import (
	"fmt"
	"testing"
	"time"

	"torrent-audio-stream/internal/domain"
)

// What VLC 3.0 does with start-time and stop-time in an APE image, measured
// by recording its output: it starts at the first frame that begins at or
// after start-time and stops after the frame that holds stop-time and one
// more.
func vlcPlays(start, stop, frame time.Duration) (from, to time.Duration) {
	from = (start + frame - 1) / frame * frame
	to = -1
	if stop > 0 {
		to = (stop/frame + 2) * frame
	}
	return from, to
}

func TestVLCTimesJoinParts(t *testing.T) {
	frame := time.Duration(73728 * uint64(time.Second) / 44100)
	sec := func(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }
	// An invented sheet of an image, with a part shorter than two frames
	// near the end.
	bounds := []time.Duration{0, sec(98.4), sec(203.2667), sec(331.9333), sec(487.12), sec(487.8), 0}
	var parts []domain.Track
	for i := range len(bounds) - 1 {
		parts = append(parts, domain.Track{Start: bounds[i], End: bounds[i+1], SeekUnit: frame})
	}

	// Part 2 starts in frame 58 and ends in frame 121: from 2 ms before
	// frame 58 to the middle of frame 119.
	start, stop := vlcTimes(parts[1])
	if got, want := [2]string{fmt3(start), fmt3(stop)}, [2]string{"96.965", "199.784"}; got != want {
		t.Errorf("part 2: %v, want %v", got, want)
	}

	prevTo := time.Duration(0)
	for i, p := range parts {
		start, stop := vlcTimes(p)
		from, to := vlcPlays(start, stop, frame)
		if i > 0 && from != prevTo && p.End-p.Start > 2*frame {
			t.Errorf("part %d starts at %v, part %d stopped at %v", i+1, from, i, prevTo)
		}
		if d := from - p.Start; d > 0 || d <= -frame {
			t.Errorf("part %d starts %v off its sheet time", i+1, d)
		}
		prevTo = to
	}

	// A file VLC can seek in exactly gets the sheet's times.
	exact := domain.Track{Start: sec(10), End: sec(20)}
	if s, e := vlcTimes(exact); s != exact.Start || e != exact.End {
		t.Errorf("exact: %v %v", s, e)
	}
}

func fmt3(d time.Duration) string { return fmt.Sprintf("%.3f", d.Seconds()) }
