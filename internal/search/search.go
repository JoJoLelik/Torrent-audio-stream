// Package search finds releases on torrent indexes and merges what they
// found by info hash. The indexes are plugged in with Register; with none,
// there is nothing to search.
package search

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Result is one release as the indexes list it.
type Result struct {
	Title    string    `json:"title"`
	InfoHash string    `json:"infohash"` // lower-case hex
	Magnet   string    `json:"magnet"`
	Size     int64     `json:"size"`
	Seeders  int       `json:"seeders"`
	Leechers int       `json:"leechers"`
	Added    time.Time `json:"added,omitzero"`
	URL      string    `json:"url,omitempty"` // the release's page on its index
	Sources  []string  `json:"sources"`
	Format   string    `json:"format,omitempty"` // FLAC, APE, MP3…, as the title says
	HiRes    bool      `json:"hires,omitempty"`  // 24 bit, DSD
	Lossless bool      `json:"lossless"`
	// Year is when the music came out, the first year in the title; for a
	// discography, the earliest. Zero when the title has none.
	Year        int  `json:"year,omitempty"`
	Discography bool `json:"discography,omitempty"`
	Quality
}

// Source is one index.
type Source interface {
	Name() string
	Search(ctx context.Context, query string) ([]Result, error)
}

// Answer is what a search found, with the indexes that failed and why.
type Answer struct {
	Query   string            `json:"query"`
	Results []Result          `json:"results"`
	Errors  map[string]string `json:"errors,omitempty"`
	// Loose is the looser query the results are for, when the query as
	// typed found nothing.
	Loose string `json:"loose,omitempty"`
}

type Searcher struct {
	sources []Source
	timeout time.Duration

	mu      sync.Mutex
	cache   map[string]cached
	limited map[string]time.Time // index name: left alone until
}

// rateLimitedFor is how long an index that answered ErrRateLimited is left
// alone.
const rateLimitedFor = 10 * time.Minute

type cached struct {
	at time.Time
	a  Answer
}

// cacheFor is how long an answer is reused: someone looking for an album
// searches again with a word changed, and seed counts move slowly.
const cacheFor = 5 * time.Minute

func New(sources ...Source) *Searcher {
	return &Searcher{sources: sources, timeout: 20 * time.Second, cache: map[string]cached{}, limited: map[string]time.Time{}}
}

var registered []func(*http.Client) Source

// Register adds an index to those Default searches, in the order added.
// Call it from an init function.
func Register(f func(*http.Client) Source) { registered = append(registered, f) }

// Default is the searcher over the registered indexes.
func Default() *Searcher {
	c := &http.Client{Timeout: 20 * time.Second}
	var sources []Source
	for _, f := range registered {
		sources = append(sources, f(c))
	}
	return New(sources...)
}

// Names are the indexes searched, in order.
func (s *Searcher) Names() []string {
	var ns []string
	for _, src := range s.sources {
		ns = append(ns, src.Name())
	}
	return ns
}

var (
	ErrEmpty     = errors.New("empty query")
	ErrNoSources = errors.New("no indexes to search")
	// ErrRateLimited is what an index answers when asked too often. An index
	// that does is left alone for rateLimitedFor: asking on keeps it so.
	ErrRateLimited = errors.New("too many requests")
)

// Search asks every index at once and merges what they found, in the order
// of merge. Lossless only keeps releases in a lossless format. When that
// leaves nothing, the query is asked again looser (see loose); Answer.Loose
// then says what was asked.
func (s *Searcher) Search(ctx context.Context, query string, lossless bool) (Answer, error) {
	query = strings.Join(strings.Fields(query), " ")
	if query == "" {
		return Answer{}, ErrEmpty
	}
	if len(s.sources) == 0 {
		return Answer{}, ErrNoSources
	}
	words := strings.Fields(fold(query))
	var asks []ask
	for _, src := range s.sources {
		asks = append(asks, ask{src: src, query: query})
	}
	a := s.remember(strings.ToLower(query), func() Answer {
		return s.gather(ctx, query, asks, func(title string) bool { return hasWords(title, words) })
	})
	a.Results = keepLossless(a.Results, lossless)
	if len(a.Results) > 0 {
		return a, nil
	}
	l, ok := looseOf(query)
	if !ok {
		return a, nil
	}
	asks = nil
	for _, src := range s.sources {
		if _, ok := src.(LooseSource); ok {
			asks = append(asks, ask{src: src, query: l.query, loose: true})
			continue
		}
		for _, q := range l.queries() {
			asks = append(asks, ask{src: src, query: q})
		}
	}
	b := s.remember("~"+strings.ToLower(query), func() Answer {
		return s.gather(ctx, query, asks, l.matches)
	})
	b.Results = keepLossless(b.Results, lossless)
	if len(b.Results) == 0 {
		return a, nil
	}
	b.Loose = l.query
	return b, nil
}

func keepLossless(rs []Result, lossless bool) []Result {
	if !lossless {
		return rs
	}
	return slices.DeleteFunc(slices.Clone(rs), func(r Result) bool { return !r.Lossless })
}

// remember returns the answer kept under key, or finds one and keeps it
// unless every index failed.
func (s *Searcher) remember(key string, find func() Answer) Answer {
	s.mu.Lock()
	if c, ok := s.cache[key]; ok && time.Since(c.at) < cacheFor {
		s.mu.Unlock()
		return c.a
	}
	s.mu.Unlock()
	a := find()
	if len(a.Errors) < len(s.sources) {
		s.mu.Lock()
		for k, c := range s.cache {
			if time.Since(c.at) >= cacheFor {
				delete(s.cache, k)
			}
		}
		s.cache[key] = cached{time.Now(), a}
		s.mu.Unlock()
	}
	return a
}

// ask is one question to one index.
type ask struct {
	src   Source
	query string
	loose bool // SearchLoose
}

// gather asks all at once and merges what they found that keep takes. An
// index failed when every question to it did.
func (s *Searcher) gather(ctx context.Context, query string, asks []ask, keep func(title string) bool) Answer {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	type found struct {
		name string
		rs   []Result
		err  error
	}
	// Indexes being left alone are not asked; they count as failed.
	resting := map[string]bool{}
	s.mu.Lock()
	for name, until := range s.limited {
		if time.Now().Before(until) {
			resting[name] = true
		} else {
			delete(s.limited, name)
		}
	}
	s.mu.Unlock()
	ch := make(chan found, len(asks))
	for _, q := range asks {
		if resting[q.src.Name()] {
			ch <- found{q.src.Name(), nil, fmt.Errorf("%w: left alone for a while", ErrRateLimited)}
			continue
		}
		go func() {
			start := time.Now()
			search := q.src.Search
			if q.loose {
				search = q.src.(LooseSource).SearchLoose
			}
			rs, err := search(ctx, q.query)
			slog.Debug("search", "source", q.src.Name(), "query", q.query, "loose", q.loose, "results", len(rs), "err", err, "took", time.Since(start).Round(time.Millisecond))
			ch <- found{q.src.Name(), rs, err}
		}()
	}
	a := Answer{Query: query}
	var all []Result
	errs := map[string]error{}
	ok := map[string]bool{}
	for range asks {
		f := <-ch
		if f.err != nil {
			errs[f.name] = f.err
			if errors.Is(f.err, ErrRateLimited) && !resting[f.name] {
				slog.Warn("search: index asked too often, left alone", "source", f.name, "for", rateLimitedFor)
				s.mu.Lock()
				s.limited[f.name] = time.Now().Add(rateLimitedFor)
				s.mu.Unlock()
			}
			continue
		}
		ok[f.name] = true
		all = append(all, f.rs...)
	}
	for name, err := range errs {
		if !ok[name] {
			if a.Errors == nil {
				a.Errors = map[string]string{}
			}
			a.Errors[name] = err.Error()
		}
	}
	a.Results = merge(all, keep)
	return a
}

// merge joins results with the same info hash: the most seeders any index
// reports, every index's name, the first title and page. It drops results
// keep does not take: those whose title lacks a word of the query, as an
// index may match word forms, and "лодок" finds "лодка". Discographies come first, most seeded first; then
// the rest by year, oldest first, so that an artist's albums read in order;
// releases with no year in the title last.
func merge(rs []Result, keep func(title string) bool) []Result {
	var out []Result
	at := map[string]int{}
	for _, r := range rs {
		r.InfoHash = strings.ToLower(r.InfoHash)
		r.Title = strings.TrimSpace(html.UnescapeString(r.Title))
		if !validHash(r.InfoHash) || !keep(r.Title) {
			continue
		}
		describe(&r)
		i, ok := at[r.InfoHash]
		if !ok {
			at[r.InfoHash] = len(out)
			out = append(out, r)
			continue
		}
		m := &out[i]
		m.Seeders = max(m.Seeders, r.Seeders)
		m.Leechers = max(m.Leechers, r.Leechers)
		m.Lossless = m.Lossless || r.Lossless
		m.HiRes = m.HiRes || r.HiRes
		if m.Format == "" {
			m.Format = r.Format
		}
		if m.Size == 0 {
			m.Size = r.Size
		}
		if m.Added.IsZero() {
			m.Added = r.Added
		}
		for _, src := range r.Sources {
			if !slices.Contains(m.Sources, src) {
				m.Sources = append(m.Sources, src)
			}
		}
	}
	for i := range out {
		out[i].Magnet = Magnet(out[i].InfoHash, out[i].Title)
	}
	sortFor(out, PreferAny)
	return out
}

// Order returns the results in the order of merge, the releases of one
// year put in the order the preference wants, then by seeders.
func Order(rs []Result, p Prefer) []Result {
	rs = slices.Clone(rs)
	sortFor(rs, p)
	return rs
}

func sortFor(rs []Result, p Prefer) {
	slices.SortStableFunc(rs, func(a, b Result) int {
		switch {
		case a.Discography != b.Discography:
			if a.Discography {
				return -1
			}
			return 1
		case a.Discography:
		case (a.Year == 0) != (b.Year == 0):
			if a.Year == 0 {
				return 1
			}
			return -1
		case a.Year != b.Year:
			return a.Year - b.Year
		}
		if ra, rb := p.rank(a), p.rank(b); ra != rb {
			return ra - rb
		}
		return b.Seeders - a.Seeders
	})
}

// fold lowers a text for matching words: letters and digits only, ё as е,
// everything else a space.
func fold(s string) string {
	return strings.Map(func(r rune) rune {
		switch r = unicode.ToLower(r); {
		case r == 'ё':
			return 'е'
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			return r
		}
		return ' '
	}, s)
}

func hasWords(title string, words []string) bool {
	t := fold(title)
	for _, w := range words {
		if !strings.Contains(t, w) {
			return false
		}
	}
	return true
}

func validHash(h string) bool {
	if len(h) != 40 {
		return false
	}
	for _, r := range h {
		if (r < '0' || '9' < r) && (r < 'a' || 'f' < r) {
			return false
		}
	}
	return true
}

var (
	formatRe = regexp.MustCompile(`(?i)\b(flac|ape|wv|wavpack|alac|dsd(?:64|128|256)?|dsf|dff|sacd|wav|mp3|aac|m4a|ogg|opus)\b`)
	hiResRe  = regexp.MustCompile(`(?i)\b24[\s-]?bit\b|\b24[/-](?:44|48|88|96|176|192)\b|\b(?:88|96|176|192)[.,]?\d*\s?khz\b|\bdsd|\bsacd\b|\bhi-?res\b`)
)

var losslessFormats = map[string]bool{"FLAC": true, "APE": true, "WV": true, "ALAC": true, "DSD": true, "WAV": true}

// describe reads the format from the title. A format named there decides
// whether the release is lossless; without one, the index's category does.
func describe(r *Result) {
	// "МР3" is typed in Cyrillic as often as not.
	title := latin.Replace(r.Title)
	if m := formatRe.FindStringSubmatch(title); m != nil {
		f := strings.ToUpper(m[1])
		switch {
		case f == "WAVPACK":
			f = "WV"
		case strings.HasPrefix(f, "DSD"), f == "DSF", f == "DFF", f == "SACD":
			f = "DSD"
		}
		r.Format = f
	}
	if r.Format != "" {
		r.Lossless = losslessFormats[r.Format]
	} else {
		r.Lossless = r.Lossless || strings.Contains(strings.ToLower(r.Title), "lossless")
	}
	r.Quality = qualityOf(r.Title)
	r.HiRes = hiResRe.MatchString(title) || r.Bits > 16 || r.Rate > 48000
	years := yearsOf(r.Title)
	r.Discography = isDiscography(r.Title, years)
	switch {
	case len(years) == 0:
	case r.Discography:
		r.Year = slices.Min(years)
	default:
		r.Year = years[0]
		// "(2006)" over a concert date before it: "01.06.2010 (2012)".
		for _, g := range bracketRe.FindAllString(r.Title, -1) {
			if ys := yearsOf(g); len(ys) > 0 {
				r.Year = ys[0]
				break
			}
		}
	}
}

var (
	numberRe = regexp.MustCompile(`\d+`)
	// discographyRe is matched against a folded title.
	discographyRe = regexp.MustCompile(`discograph|discograf|diskograf|дискограф|\balbums\b|альбомы|альбомов`)
	collectionRe  = regexp.MustCompile(`collection|коллекци`)
	cdsRe         = regexp.MustCompile(`(?i)(\d+)\s*-?\s*(?:cd|сd|дисков|диска)`) // "сd" with a Cyrillic с
	bracketRe     = regexp.MustCompile(`[(\[][^)\]]*[)\]]`)
)

// yearsOf is the years a title names, in order: four digits standing alone
// from 1900 to next year. "1992-2008" is two years.
func yearsOf(title string) []int {
	var ys []int
	last := time.Now().Year() + 1
	for _, n := range numberRe.FindAllString(title, -1) {
		if y, _ := strconv.Atoi(n); len(n) == 4 && 1900 <= y && y <= last {
			ys = append(ys, y)
		}
	}
	return ys
}

// isDiscography tells a release of many albums: the title says so, or it is
// a collection spanning years ("Коллекция [8 CD] (1983-1991)") or of many
// discs ("Collection (1998-2O17) [7 CDs]", a letter O for a zero). A
// collection of one year and a disc or two is a compilation album.
func isDiscography(title string, years []int) bool {
	t := fold(title)
	if discographyRe.MatchString(t) {
		return true
	}
	if !collectionRe.MatchString(t) {
		return false
	}
	if len(years) > 1 && slices.Max(years)-slices.Min(years) >= 2 {
		return true
	}
	m := cdsRe.FindStringSubmatch(title)
	n := 0
	if m != nil {
		n, _ = strconv.Atoi(m[1])
	}
	return n >= 3
}

// latin turns Cyrillic letters that look like Latin ones into those.
var latin = strings.NewReplacer("А", "A", "В", "B", "С", "C", "Е", "E", "К", "K", "М", "M", "Н", "H",
	"О", "O", "Р", "P", "Т", "T", "Х", "X", "а", "a", "с", "c", "е", "e", "о", "o", "р", "p", "х", "x")

// trackers are public trackers added to every magnet link, so that peers
// are found before the DHT gets going. A few long-lived ones from
// ngosang/trackerslist.
var trackers = []string{
	"udp://tracker.opentrackr.org:1337/announce",
	"udp://open.demonii.com:1337/announce",
	"udp://open.stealth.si:80/announce",
	"udp://tracker.torrent.eu.org:451/announce",
	"udp://exodus.desync.com:6969/announce",
}

// Magnet is a magnet link for an info hash, with a name and public trackers.
func Magnet(hash, name string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "magnet:?xt=urn:btih:%s", hash)
	if name != "" {
		fmt.Fprintf(&b, "&dn=%s", url.QueryEscape(name))
	}
	for _, t := range trackers {
		fmt.Fprintf(&b, "&tr=%s", url.QueryEscape(t))
	}
	return b.String()
}
