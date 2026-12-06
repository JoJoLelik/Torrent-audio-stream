package library

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Lyrics are the words of a track. Synced has a time for each line when
// LRCLIB has them for an edition of the track as long as ours; Plain is
// the words without times, there whenever Synced is.
type Lyrics struct {
	Plain        string      `json:"plain,omitempty"`
	Synced       []LyricLine `json:"synced,omitempty"`
	Instrumental bool        `json:"instrumental,omitempty"`
}

// LyricLine is a line of synced lyrics: At from the start of the track,
// in nanoseconds like every duration of the API.
type LyricLine struct {
	At   time.Duration `json:"at"`
	Text string        `json:"text"`
}

// LyricsQuery names a track to find the words of. Duration is zero when
// unknown.
type LyricsQuery struct {
	Artist, Title, Album string
	Duration             time.Duration
}

type lrclibTrack struct {
	ID           int     `json:"id"`
	TrackName    string  `json:"trackName"`
	ArtistName   string  `json:"artistName"`
	AlbumName    string  `json:"albumName"`
	Duration     float64 `json:"duration"`
	Instrumental bool    `json:"instrumental"`
	PlainLyrics  string  `json:"plainLyrics"`
	SyncedLyrics string  `json:"syncedLyrics"`
}

// syncSlack is how far an edition's length may be from ours for its timing
// to be taken: LRCLIB's own lookup allows 2 s.
const syncSlack = 3 * time.Second

// Lyrics finds a track's words on LRCLIB: the edition of that artist,
// title, album and length first, then any edition of the song, the closest
// in length; its timing only if it is as long as ours. ErrNotFound when
// LRCLIB knows no words for the song.
func (c *Client) Lyrics(ctx context.Context, q LyricsQuery) (Lyrics, error) {
	q.Artist, q.Title, q.Album = strings.TrimSpace(q.Artist), strings.TrimSpace(q.Title), strings.TrimSpace(q.Album)
	if q.Artist == "" || q.Title == "" {
		return Lyrics{}, ErrNotFound
	}
	if q.Album != "" && q.Duration > 0 {
		v := url.Values{"artist_name": {q.Artist}, "track_name": {q.Title}, "album_name": {q.Album},
			"duration": {strconv.Itoa(int(q.Duration.Round(time.Second) / time.Second))}}
		var t lrclibTrack
		err := c.askJSON(ctx, c.opts.LRCLib+"/get?"+v.Encode(), nil, monthly, &t)
		if err == nil && (t.PlainLyrics != "" || t.Instrumental) {
			return lyricsOf(t, true), nil
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			return Lyrics{}, err
		}
	}
	v := url.Values{"artist_name": {q.Artist}, "track_name": {q.Title}}
	var found []lrclibTrack
	if err := c.askJSON(ctx, c.opts.LRCLib+"/search?"+v.Encode(), nil, monthly, &found); err != nil {
		return Lyrics{}, err
	}
	t, timed, ok := pickLyrics(q, found)
	if !ok {
		return Lyrics{}, ErrNotFound
	}
	return lyricsOf(t, timed), nil
}

// pickLyrics chooses among LRCLIB's editions of a song: of this artist and
// title, with words; as long as ours and timed best, then the closest in
// length. timed tells whether its timing fits our track.
func pickLyrics(q LyricsQuery, found []lrclibTrack) (lrclibTrack, bool, bool) {
	fits := func(t lrclibTrack) bool {
		return q.Duration > 0 && (time.Duration(t.Duration*float64(time.Second))-q.Duration).Abs() <= syncSlack
	}
	off := func(t lrclibTrack) time.Duration {
		if q.Duration == 0 {
			return 0
		}
		return (time.Duration(t.Duration*float64(time.Second)) - q.Duration).Abs()
	}
	var cands []lrclibTrack
	for _, t := range found {
		if (t.PlainLyrics != "" || t.Instrumental) && similar(t.ArtistName, q.Artist) && similar(t.TrackName, q.Title) {
			cands = append(cands, t)
		}
	}
	if len(cands) == 0 {
		return lrclibTrack{}, false, false
	}
	rank := func(t lrclibTrack) int {
		switch {
		case fits(t) && t.SyncedLyrics != "":
			return 0
		case fits(t):
			return 1
		}
		return 2
	}
	slices.SortStableFunc(cands, func(x, y lrclibTrack) int {
		return cmp.Or(cmp.Compare(rank(x), rank(y)), cmp.Compare(off(x), off(y)))
	})
	return cands[0], fits(cands[0]), true
}

func lyricsOf(t lrclibTrack, timed bool) Lyrics {
	l := Lyrics{Plain: strings.TrimSpace(t.PlainLyrics), Instrumental: t.Instrumental}
	if timed {
		l.Synced = ParseLRC(t.SyncedLyrics)
	}
	if l.Plain == "" && len(l.Synced) > 0 {
		var b strings.Builder
		for _, s := range l.Synced {
			b.WriteString(s.Text + "\n")
		}
		l.Plain = strings.TrimSpace(b.String())
	}
	return l
}

// ParseLRC reads the lines of an .lrc file, "[01:02.34] words", in time
// order. A line may carry several times, "[00:12.00][01:30.00] chorus";
// tags such as "[ar: …]" are skipped.
func ParseLRC(s string) []LyricLine {
	var out []LyricLine
	for line := range strings.Lines(s) {
		line = strings.TrimSpace(line)
		var ats []time.Duration
		for strings.HasPrefix(line, "[") {
			end := strings.IndexByte(line, ']')
			if end < 0 {
				break
			}
			at, ok := lrcTime(line[1:end])
			if !ok {
				break
			}
			ats = append(ats, at)
			line = line[end+1:]
		}
		text := strings.TrimSpace(line)
		for _, at := range ats {
			out = append(out, LyricLine{At: at, Text: text})
		}
	}
	slices.SortStableFunc(out, func(x, y LyricLine) int { return cmp.Compare(x.At, y.At) })
	return out
}

// lrcTime reads "mm:ss.xx", "mm:ss.xxx" or "mm:ss".
func lrcTime(s string) (time.Duration, bool) {
	m, rest, ok := strings.Cut(s, ":")
	if !ok {
		return 0, false
	}
	min, err := strconv.Atoi(m)
	if err != nil || min < 0 {
		return 0, false
	}
	sec, err := strconv.ParseFloat(rest, 64)
	if err != nil || sec < 0 || sec >= 60 {
		return 0, false
	}
	return time.Duration(min)*time.Minute + time.Duration(sec*float64(time.Second)).Round(time.Millisecond), true
}
