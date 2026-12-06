package domain

// Queue is the ordered list of known releases: those the user wants to listen
// to (Queued) and those kept on disk for seeding.
// Not safe for concurrent use; the owner serialises access.
type Queue struct {
	releases []*Release
}

func (q *Queue) Add(r *Release) {
	q.releases = append(q.releases, r)
}

func (q *Queue) Get(hash string) *Release {
	for _, r := range q.releases {
		if r.InfoHash == hash {
			return r
		}
	}
	return nil
}

func (q *Queue) Remove(hash string) bool {
	for i, r := range q.releases {
		if r.InfoHash == hash {
			q.releases = append(q.releases[:i], q.releases[i+1:]...)
			return true
		}
	}
	return false
}

// Releases returns copies in queue order.
func (q *Queue) Releases() []Release {
	out := make([]Release, len(q.releases))
	for i, r := range q.releases {
		out[i] = *r
		out[i].Tracks = append([]Track(nil), r.Tracks...)
	}
	return out
}

// Tracks returns all tracks of queued ready releases, flattened in play order.
func (q *Queue) Tracks() []Track {
	var out []Track
	for _, r := range q.releases {
		if r.State == StateReady && r.Queued {
			out = append(out, r.Tracks...)
		}
	}
	return out
}
