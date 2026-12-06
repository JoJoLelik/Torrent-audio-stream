package engine

import (
	"time"

	"github.com/anacrolix/torrent"
)

// nudgeAfter is how long after the last piece verified the download may
// stand still before the peers are made to ask again.
const nudgeAfter = 300 * time.Millisecond

// watchStalls works around anacrolix/torrent v1.62.0: a peer's requests are
// worked out again when a piece becomes wanted, never when one leaves the
// pieces under way by being verified. With few pieces under way (Narrow),
// the last chunk of the last of them arrives while they all wait for their
// hash check; the requests worked out then add nothing, and once they are
// verified nothing asks again: a lone seeder sends nothing more and the
// download stands still for good. So when no byte comes in for nudgeAfter
// after the last piece verified, the peers work their requests out again.
// v1.58.1 did not need it. It ends when the torrent is closed.
func watchStalls(t *torrent.Torrent) {
	sub := t.SubscribePieceStateChanges()
	defer sub.Close()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	var before int64
	for {
		select {
		case <-t.Closed():
			return
		case ch, ok := <-sub.Values:
			if !ok {
				return
			}
			if ch.Complete {
				before = downloaded(t)
				timer.Reset(nudgeAfter)
			}
		case <-timer.C:
			if downloaded(t) == before {
				nudge(t)
			}
		}
	}
}

func downloaded(t *torrent.Torrent) int64 {
	st := t.Stats()
	return st.BytesReadUsefulData.Int64()
}

// nudge makes every peer of t work its requests out again: of the
// library's exported calls only these two do that without touching the
// requests themselves. Upload is off for no longer than a lock is let go.
func nudge(t *torrent.Torrent) {
	t.DisallowDataUpload()
	t.AllowDataUpload()
}
