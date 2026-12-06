package search

import (
	"regexp"
	"strconv"
	"strings"
)

// Quality is what a release's title says about how good its sound is and
// where it came from. Every field is zero when the title does not say.
type Quality struct {
	Bits int `json:"bits,omitempty"` // bits per sample: 16, 24
	Rate int `json:"rate,omitempty"` // sample rate, Hz: 44100, 96000
	// Media is where the sound was taken from: CD, Vinyl, SACD, Web, Tape.
	Media string `json:"media,omitempty"`
	// Edition: Remaster, Deluxe, Japan, SHM-CD, MFSL, Box Set.
	Edition []string `json:"edition,omitempty"`
	Log     bool     `json:"log,omitempty"` // a rip log (EAC, XLD) comes with it
	// Layout is "image" for an album image with a .cue sheet, "tracks" for a
	// file per track.
	Layout string `json:"layout,omitempty"`
}

var (
	// "24/96", "24-192", "24.96", "24bit/96kHz", "24 bit / 44.1 kHz", "16/44,1".
	bitsRateRe = regexp.MustCompile(`(?i)\b(16|24|32)\s*-?\s*(?:bits?)?\s*[/.-]\s*(44(?:[.,]1)?|48|88(?:[.,]2)?|96|176(?:[.,]4)?|192|352(?:[.,]8)?|384)\s*(?:k\s*hz)?\b`)
	// "96kHz/24bit", "192 kHz / 24 bit", "48/24".
	rateBitsRe = regexp.MustCompile(`(?i)\b(44(?:[.,]1)?|48|88(?:[.,]2)?|96|176(?:[.,]4)?|192|352(?:[.,]8)?|384)\s*(?:k\s*hz\s*[/-]?|[/-])\s*(16|24|32)\s*-?\s*(?:bits?)?\b`)
	// "бит" and "кГц" with no \b after: it knows only ASCII letters.
	bitsRe = regexp.MustCompile(`(?i)\b(16|24|32)\s*-?\s*(?:bits?\b|бит)|\[tr(24)\]`)
	rateRe = regexp.MustCompile(`(?i)\b(44(?:[.,]1)?|48|88(?:[.,]2)?|96|176(?:[.,]4)?|192|352(?:[.,]8)?|384)\s*(?:k\s*hz\b|[kк]гц)`)

	// Matched against the folded title, in this order: the first that
	// matches is the media.
	mediaRes = []struct {
		name string
		re   *regexp.Regexp
	}{
		{"Vinyl", words(`vinyl|vinil|lp|lp rip|lprip|винил\pL*|(?:24|32) (?:96|192) lp`)},
		{"SACD", words(`sacd|sacd r|dsd\d*`)},
		{"Tape", words(`cassette|tape rip|mc rip|кассет\pL*`)},
		{"Web", words(`web|web dl|qobuz|tidal|bandcamp|hdtracks|deezer|7digital|amazon|itunes`)},
		{"CD", words(`cd|cd rip|cdrip|\d+ ?cd|\d+ ?cds|сd|\d+ ?сd`)}, // "сd" with a Cyrillic с
	}
	editionRes = []struct {
		name string
		re   *regexp.Regexp
	}{
		{"Remaster", words(`remaster\pL*|ремастер\pL*`)},
		{"Deluxe", words(`deluxe|делюкс\pL*`)},
		{"Japan", words(`japan\pL*|jp|япон\pL*`)},
		{"SHM-CD", words(`shm ?cd`)},
		{"MFSL", words(`mfsl|mobile fidelity`)},
		{"Box Set", words(`box ?set`)},
	}
	logRe    = words(`log|eac|xld|лог`)
	imageRe  = words(`image|img|образ\pL*`)
	tracksRe = words(`tracks|tr24|потрек\pL*|треки`)
)

// words matches any of the alternatives as whole words of a folded title.
// Not \b: it knows only ASCII letters, and "винил" has none.
func words(alts string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[^\pL\pN])(?:` + alts + `)(?:[^\pL\pN]|$)`)
}

// qualityOf reads what the title says about the sound.
func qualityOf(title string) Quality {
	var q Quality
	t := latin.Replace(title)
	if m := bitsRateRe.FindStringSubmatch(t); m != nil {
		q.Bits, q.Rate = atoi(m[1]), hz(m[2])
	} else if m := rateBitsRe.FindStringSubmatch(t); m != nil {
		q.Rate, q.Bits = hz(m[1]), atoi(m[2])
	} else {
		if m := bitsRe.FindStringSubmatch(t); m != nil {
			q.Bits = atoi(m[1] + m[2])
		}
		if m := rateRe.FindStringSubmatch(t); m != nil {
			q.Rate = hz(m[1])
		}
	}
	f := fold(title)
	for _, m := range mediaRes {
		if m.re.MatchString(f) {
			q.Media = m.name
			break
		}
	}
	for _, e := range editionRes {
		if e.re.MatchString(f) {
			q.Edition = append(q.Edition, e.name)
		}
	}
	q.Log = logRe.MatchString(f)
	switch {
	case imageRe.MatchString(f):
		q.Layout = "image"
	case tracksRe.MatchString(f):
		q.Layout = "tracks"
	}
	return q
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// hz turns kilohertz as titles write them ("44.1", "44", "96") into hertz.
func hz(s string) int {
	switch s {
	case "44", "88", "176", "352": // 44.1 and its multiples, shortened
		return atoi(s)*1000 + atoi(s)/44*100
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", "."), 64)
	if err != nil {
		return 0
	}
	return int(f*1000 + 0.5)
}

// Prefer is what a listener wants first among the releases of one album.
type Prefer string

const (
	PreferAny   Prefer = ""      // most seeded first
	PreferCD    Prefer = "cd"    // lossless at CD quality: 16 bit, 44.1/48 kHz
	PreferHiRes Prefer = "hires" // lossless above CD quality
)

// rank orders releases for a preference: the smaller, the better. Lossless
// before lossy in any case; then the wanted resolution; then a rip with a
// log, as one is checked against the disc.
func (p Prefer) rank(r Result) int {
	if p != PreferCD && p != PreferHiRes {
		return 0
	}
	n := 0
	if !r.Lossless {
		n += 100
	}
	switch p {
	case PreferHiRes:
		if !r.HiRes {
			n += 10
		}
	case PreferCD:
		if r.HiRes || r.Bits > 16 || r.Rate > 48000 {
			n += 10
		}
	}
	if !r.Log {
		n++
	}
	return n
}
