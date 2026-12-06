package playlistimport

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

func init() {
	RegisterLink(func(c *http.Client) Link { return &embedLink{HTTP: c} })
}

// embedLink reads a public playlist or album of Spotify from its embed
// page, open.spotify.com/embed/{playlist|album}/{id}: no key needed, the
// page carries the first 100 tracks as JSON in its __NEXT_DATA__ script
// (checked 2026-10-14 and 2026-10-18; a longer playlist is cut at 100).
type embedLink struct {
	HTTP *http.Client
	URL  string // for tests; empty means the real site
}

var embedRe = regexp.MustCompile(`(?i)(?:open\.spotify\.com/(?:embed/)?(?:intl-[a-z]+/)?(playlist|album)/|spotify:(playlist|album):)([A-Za-z0-9]{22})`)

const embedUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36"

// embedPage is the part of __NEXT_DATA__ that holds the list.
type embedPage struct {
	Props struct {
		PageProps struct {
			State struct {
				Data struct {
					Entity struct {
						Type      string `json:"type"`
						Name      string `json:"name"`
						Subtitle  string `json:"subtitle"`
						TrackList []struct {
							Title    string `json:"title"`
							Subtitle string `json:"subtitle"` // the artists, joined by ", "
						} `json:"trackList"`
					} `json:"entity"`
				} `json:"data"`
			} `json:"state"`
		} `json:"pageProps"`
	} `json:"props"`
}

func (l *embedLink) Fetch(ctx context.Context, u string) ([]List, error) {
	m := embedRe.FindStringSubmatch(u)
	if m == nil {
		return nil, ErrBadLink
	}
	kind, id := strings.ToLower(m[1]+m[2]), m[3]
	base := l.URL
	if base == "" {
		base = "https://open.spotify.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/embed/"+kind+"/"+id, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", embedUA)
	req.Header.Set("Accept-Language", "en")
	resp, err := l.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", req.URL.Host, resp.Status)
	}
	return parseEmbed(kind, body)
}

var nextData = regexp.MustCompile(`(?s)<script id="__NEXT_DATA__" type="application/json">(.*?)</script>`)

func parseEmbed(kind string, body []byte) ([]List, error) {
	m := nextData.FindSubmatch(body)
	if m == nil {
		return nil, fmt.Errorf("the page has no data: not public, or the page changed")
	}
	var page embedPage
	if err := json.Unmarshal(m[1], &page); err != nil {
		return nil, fmt.Errorf("the page's data: %w", err)
	}
	e := page.Props.PageProps.State.Data.Entity
	l := List{Name: strings.TrimSpace(e.Name), Kind: KindPlaylist}
	for _, t := range e.TrackList {
		if t.Title == "" {
			continue
		}
		tr := Track{Title: t.Title, Artist: strings.ReplaceAll(t.Subtitle, " ", " ")}
		if kind == "album" {
			tr.Album = e.Name
			if tr.Artist == "" {
				tr.Artist = strings.ReplaceAll(e.Subtitle, " ", " ")
			}
		}
		l.Tracks = append(l.Tracks, tr)
	}
	if len(l.Tracks) == 0 {
		return nil, ErrEmpty
	}
	if l.Name == "" {
		l.Name = "Imported " + kind
	}
	return []List{l}, nil
}
