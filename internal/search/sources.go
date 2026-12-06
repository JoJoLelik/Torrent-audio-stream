package search

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func init() {
	Register(func(c *http.Client) Source { return &Knaben{HTTP: c} })
	Register(func(c *http.Client) Source { return &Rutor{HTTP: c} })
	Register(func(c *http.Client) Source { return &PirateBay{HTTP: c} })
}

// userAgent is a browser's: rutor answers scripts with a captcha page.
const userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36"

func do(ctx context.Context, c *http.Client, req *http.Request) ([]byte, error) {
	req = req.WithContext(ctx)
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Errorf("%w: %s: %s", ErrRateLimited, req.URL.Host, resp.Status)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", req.URL.Host, resp.Status)
	}
	return b, nil
}

// --- Knaben ---

// Knaben is an aggregator of many indexes with a JSON API. It does not find
// titles in Cyrillic.
type Knaben struct {
	HTTP *http.Client
	URL  string // for tests; empty means the real one
}

func (k *Knaben) Name() string { return "Knaben" }

// knabenAudio is Knaben's category for all audio; 1002000 is its lossless
// subcategory.
const (
	knabenAudio    = 1000000
	knabenLossless = 1002000
)

func (k *Knaben) Search(ctx context.Context, query string) ([]Result, error) {
	return k.search(ctx, query, false)
}

// SearchLoose asks for titles near the query, with typos and without some
// of its words, the nearest first. Not the most seeded first: those are
// the popular releases with any one of the words.
func (k *Knaben) SearchLoose(ctx context.Context, query string) ([]Result, error) {
	return k.search(ctx, query, true)
}

func (k *Knaben) search(ctx context.Context, query string, loose bool) ([]Result, error) {
	u := k.URL
	if u == "" {
		u = "https://api.knaben.org/v1"
	}
	q := map[string]any{
		"query":           query,
		"search_field":    "title",
		"search_type":     "100%",
		"order_by":        "seeders",
		"order_direction": "desc",
		"categories":      []int{knabenAudio},
		"size":            100,
		"hide_unsafe":     true,
		"hide_xxx":        true,
	}
	if loose {
		q["search_type"] = "score"
		delete(q, "order_by")
		delete(q, "order_direction")
	}
	body, _ := json.Marshal(q)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	b, err := do(ctx, k.HTTP, req)
	if err != nil {
		return nil, err
	}
	var res struct {
		Hits []struct {
			Title      string `json:"title"`
			Hash       string `json:"hash"`
			Bytes      int64  `json:"bytes"`
			Seeders    int    `json:"seeders"`
			Peers      int    `json:"peers"`
			Date       string `json:"date"`
			Details    string `json:"details"`
			Tracker    string `json:"tracker"`
			CategoryID []int  `json:"categoryId"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return nil, fmt.Errorf("knaben: %w", err)
	}
	var out []Result
	for _, h := range res.Hits {
		r := Result{
			Title:    h.Title,
			InfoHash: h.Hash,
			Size:     h.Bytes,
			Seeders:  h.Seeders,
			Leechers: h.Peers,
			URL:      h.Details,
			Sources:  []string{h.Tracker},
		}
		r.Added, _ = time.Parse(time.RFC3339, h.Date)
		for _, c := range h.CategoryID {
			if c == knabenLossless {
				r.Lossless = true
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// --- rutor ---

// Rutor is rutor.info: Russian releases, open without an account. Its
// search is an HTML table with a magnet link in every row. The main domain
// is blocked in some networks, so mirrors are tried in turn.
type Rutor struct {
	HTTP    *http.Client
	Mirrors []string // for tests; empty means the real ones
}

func (r *Rutor) Name() string { return "rutor" }

var rutorMirrors = []string{"http://rutor.info", "http://rutor.is"}

// rutorMusic is rutor's category for music.
const rutorMusic = 2

var (
	rutorRowRe    = regexp.MustCompile(`(?s)<tr class="(?:gai|tum)">(.*?)</tr>`)
	rutorDateRe   = regexp.MustCompile(`^\s*<td>([^<]+)</td>`)
	rutorMagnetRe = regexp.MustCompile(`href="magnet:\?xt=urn:btih:([0-9a-fA-F]{40})`)
	rutorTitleRe  = regexp.MustCompile(`<a href="(/torrent/[^"]+)">([^<]+)</a>`)
	rutorSizeRe   = regexp.MustCompile(`<td align="right">([\d.]+)&nbsp;(B|KB|MB|GB|TB)</td>`)
	rutorSeedRe   = regexp.MustCompile(`class="green">.*?&nbsp;(\d+)</span>`)
	rutorLeechRe  = regexp.MustCompile(`class="red">&nbsp;(\d+)</span>`)
)

func (r *Rutor) Search(ctx context.Context, query string) ([]Result, error) {
	mirrors := r.Mirrors
	if len(mirrors) == 0 {
		mirrors = rutorMirrors
	}
	var err error
	for _, m := range mirrors {
		// /search/<page>/<category>/<options>/<sort: 2 = by seeders>/<query>
		u := fmt.Sprintf("%s/search/0/%d/000/2/%s", m, rutorMusic, url.PathEscape(query))
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		var b []byte
		if b, err = do(ctx, r.HTTP, req); err == nil {
			return parseRutor(m, b), nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, err
}

func parseRutor(base string, page []byte) []Result {
	var out []Result
	for _, m := range rutorRowRe.FindAllSubmatch(page, -1) {
		row := string(m[1])
		mg := rutorMagnetRe.FindStringSubmatch(row)
		t := rutorTitleRe.FindStringSubmatch(row)
		if mg == nil || t == nil {
			continue
		}
		res := Result{
			Title:    strings.TrimSpace(html.UnescapeString(t[2])),
			InfoHash: mg[1],
			URL:      base + t[1],
			Sources:  []string{"rutor"},
		}
		if s := rutorSizeRe.FindStringSubmatch(row); s != nil {
			res.Size = parseSize(s[1], s[2])
		}
		if s := rutorSeedRe.FindStringSubmatch(row); s != nil {
			res.Seeders, _ = strconv.Atoi(s[1])
		}
		if s := rutorLeechRe.FindStringSubmatch(row); s != nil {
			res.Leechers, _ = strconv.Atoi(s[1])
		}
		if d := rutorDateRe.FindStringSubmatch(row); d != nil {
			res.Added = parseRutorDate(html.UnescapeString(d[1]))
		}
		out = append(out, res)
	}
	return out
}

func parseSize(n, unit string) int64 {
	f, err := strconv.ParseFloat(n, 64)
	if err != nil {
		return 0
	}
	mul := map[string]float64{"B": 1, "KB": 1 << 10, "MB": 1 << 20, "GB": 1 << 30, "TB": 1 << 40}[unit]
	return int64(f * mul)
}

var ruMonths = map[string]time.Month{
	"Янв": 1, "Фев": 2, "Мар": 3, "Апр": 4, "Май": 5, "Июн": 6,
	"Июл": 7, "Авг": 8, "Сен": 9, "Окт": 10, "Ноя": 11, "Дек": 12,
}

// parseRutorDate reads "19 Фев 18".
func parseRutorDate(s string) time.Time {
	f := strings.Fields(strings.ReplaceAll(s, " ", " "))
	if len(f) != 3 {
		return time.Time{}
	}
	d, err1 := strconv.Atoi(f[0])
	y, err2 := strconv.Atoi(f[2])
	mon, ok := ruMonths[f[1]]
	if err1 != nil || err2 != nil || !ok {
		return time.Time{}
	}
	return time.Date(2000+y, mon, d, 0, 0, 0, 0, time.UTC)
}

// --- The Pirate Bay ---

// PirateBay is The Pirate Bay's JSON API (apibay). Knaben has the same
// releases; asking both keeps search working when one of them is down.
type PirateBay struct {
	HTTP *http.Client
	URL  string // for tests; empty means the real one
}

func (p *PirateBay) Name() string { return "The Pirate Bay" }

// tpbAudio is the Pirate Bay's category for audio; 104 is FLAC.
const (
	tpbAudio = 100
	tpbFLAC  = "104"
)

func (p *PirateBay) Search(ctx context.Context, query string) ([]Result, error) {
	u := p.URL
	if u == "" {
		u = "https://apibay.org"
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/q.php?q=%s&cat=%d", u, url.QueryEscape(query), tpbAudio), nil)
	b, err := do(ctx, p.HTTP, req)
	if err != nil {
		return nil, err
	}
	var hits []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		InfoHash string `json:"info_hash"`
		Seeders  string `json:"seeders"`
		Leechers string `json:"leechers"`
		Size     string `json:"size"`
		Added    string `json:"added"`
		Category string `json:"category"`
	}
	if err := json.Unmarshal(b, &hits); err != nil {
		return nil, fmt.Errorf("apibay: %w", err)
	}
	var out []Result
	for _, h := range hits {
		// Nothing found is one row of zeros.
		if strings.Trim(h.InfoHash, "0") == "" {
			continue
		}
		r := Result{
			Title:    h.Name,
			InfoHash: h.InfoHash,
			URL:      "https://thepiratebay.org/description.php?id=" + h.ID,
			Sources:  []string{"The Pirate Bay"},
			Lossless: h.Category == tpbFLAC,
		}
		r.Size, _ = strconv.ParseInt(h.Size, 10, 64)
		r.Seeders, _ = strconv.Atoi(h.Seeders)
		r.Leechers, _ = strconv.Atoi(h.Leechers)
		if sec, err := strconv.ParseInt(h.Added, 10, 64); err == nil && sec > 0 {
			r.Added = time.Unix(sec, 0).UTC()
		}
		out = append(out, r)
	}
	return out, nil
}
