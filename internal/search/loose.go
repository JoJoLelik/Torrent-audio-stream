package search

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// When a query finds nothing as typed, it is asked again looser: without
// the words every title has ("the", "of", "и"), without a subtitle after a
// colon or in brackets, and a title is taken when it has the words give or
// take a typo or two. A title from MusicBrainz, "Embers in Grey III: A
// Tribute to Grey Harbor", finds "VA - Embers In Grey 3 (2003)" so;
// "calvarrion ascend" finds "Calvarion - Ascend".

// LooseSource is an index that finds titles near a query by itself, with
// typos and without some of its words.
type LooseSource interface {
	SearchLoose(ctx context.Context, query string) ([]Result, error)
}

// loose is the looser form of a query.
type loose struct {
	query string // what the indexes are asked: the words that matter
	words []string
	// numbers must be in a title, in digits or Roman: "III" is "Embers In
	// Grey 3", not "Embers In Grey II". Years are not: a title may lack
	// one.
	numbers []int
}

var romanRe = regexp.MustCompile(`^(?:x{0,3})(?:ix|iv|v?i{0,3})$`)

// stopWords are words a release's title leaves out as often as not.
var stopWords = map[string]bool{
	"the": true, "a": true, "an": true, "of": true, "in": true, "on": true, "at": true, "to": true,
	"for": true, "and": true, "or": true, "with": true, "from": true, "by": true, "vs": true,
	"feat": true, "ft": true, "va": true, "vol": true, "volume": true, "part": true, "pt": true,
	"cd": true, "disc": true, "edition": true, "deluxe": true, "remastered": true, "remaster": true,
	"и": true, "в": true, "во": true, "на": true, "с": true, "со": true, "из": true, "по": true,
	"к": true, "о": true, "об": true, "не": true, "за": true, "для": true,
}

// looseOf is the looser form of a query; false if nothing is left of it to
// ask for.
func looseOf(query string) (loose, bool) {
	q := bracketRe.ReplaceAllString(query, " ")
	if i := strings.Index(q, ":"); i > 0 && strings.TrimSpace(q[:i]) != "" {
		q = q[:i]
	}
	var l loose
	for _, w := range strings.Fields(fold(q)) {
		n, isNum := number(w)
		switch {
		case isNum && len(w) == 4 && 1900 <= n && n <= 2100:
		case isNum:
			l.numbers = append(l.numbers, n)
		case !stopWords[w] && !slices.Contains(l.words, w):
			l.words = append(l.words, w)
		}
	}
	if len(l.words) == 0 {
		return loose{}, false
	}
	// Every word must be there: "Rustified The Tribute To Rusty Vance"
	// without its one rare word is any tribute to Rusty Vance.
	l.query = strings.Join(l.words, " ")
	return l, true
}

// queries are what an index that matches words exactly is asked: the
// words that matter, and then the longest of them one by one, as a typo
// in one word finds nothing with them all.
func (l loose) queries() []string {
	qs := []string{l.query}
	if len(l.words) < 2 {
		return qs
	}
	ws := slices.Clone(l.words)
	slices.SortStableFunc(ws, func(a, b string) int { return utf8.RuneCountInString(b) - utf8.RuneCountInString(a) })
	for _, w := range ws[:min(3, len(ws))] {
		if utf8.RuneCountInString(w) >= 4 {
			qs = append(qs, w)
		}
	}
	return qs
}

// matches tells whether a title has the query's numbers and its words,
// give or take a typo.
func (l loose) matches(title string) bool {
	tw := strings.Fields(fold(title))
	for _, n := range l.numbers {
		if !slices.ContainsFunc(tw, func(t string) bool { m, ok := number(t); return ok && m == n }) {
			return false
		}
	}
	for _, w := range l.words {
		if !slices.ContainsFunc(tw, func(t string) bool { return near(w, t) }) {
			return false
		}
	}
	return true
}

// near tells whether a title's word t is the query's word w: the same, a
// form of it ("harbor" in "harbor's"), or a typo away. A short word must
// be the same: one letter off "red" is "read", another word.
func near(w, t string) bool {
	if strings.HasPrefix(t, w) {
		return true
	}
	k := 0
	switch n := utf8.RuneCountInString(w); {
	case n >= 8:
		k = 2
	case n >= 4:
		k = 1
	}
	return k > 0 && distance([]rune(w), []rune(t), k) <= k
}

// distance is the number of edits from a to b: a letter put in, taken out,
// changed, or two next to each other swapped (the optimal string alignment
// distance, Damerau–Levenshtein's simpler form). Above max it is any number
// above max.
func distance(a, b []rune, max int) int {
	if d := len(a) - len(b); d > max || -d > max {
		return max + 1
	}
	// Three rows of the table: two back for a swap, one back, this one.
	prev2 := make([]int, len(b)+1)
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		low := cur[0]
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				cur[j] = min(cur[j], prev2[j-2]+1)
			}
			low = min(low, cur[j])
		}
		if low > max {
			return max + 1
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[len(b)]
}

var romanDigit = map[byte]int{'i': 1, 'v': 5, 'x': 10}

// number reads a word as a number: digits, or Roman up to 39.
func number(w string) (int, bool) {
	if n, err := strconv.Atoi(w); err == nil {
		return n, true
	}
	if w == "" || !romanRe.MatchString(w) {
		return 0, false
	}
	n := 0
	for i := range len(w) {
		v := romanDigit[w[i]]
		if i+1 < len(w) && v < romanDigit[w[i+1]] {
			n -= v
		} else {
			n += v
		}
	}
	return n, true
}
