package library

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"
)

// monthly is how long the answers that change are kept: new genres and
// artists come to MusicBrainz, listeners to ListenBrainz, slowly.
const monthly = 30 * 24 * time.Hour

// pageSize is how many artists or compilations MusicBrainz gives at a time,
// the most it gives.
const pageSize = 100

// variousArtists is MusicBrainz's artist of compilations.
const variousArtists = "89ad4ac3-39f7-470e-963a-56509c546377"

// Genres returns the genres MusicBrainz knows, some two thousand, by name.
func (c *Client) Genres(ctx context.Context) ([]string, error) {
	b, err := c.ask(ctx, c.opts.MusicBrainz+"/genre/all?fmt=txt", nil, monthly)
	if err != nil {
		return nil, err
	}
	var gs []string
	for l := range strings.Lines(string(b)) {
		if l = strings.TrimSpace(l); l != "" {
			gs = append(gs, l)
		}
	}
	return gs, nil
}

// Artist is an artist as MusicBrainz knows them.
type Artist struct {
	MBID           string `json:"mbid"`
	Name           string `json:"name"`
	Disambiguation string `json:"disambiguation,omitempty"`
	Type           string `json:"type,omitempty"` // Group, Person…
	Country        string `json:"country,omitempty"`
	Begin          int    `json:"begin,omitempty"` // years
	End            int    `json:"end,omitempty"`
	// Genres are the artist's genres the most voted for first.
	Genres []string `json:"genres,omitempty"`
	// Listeners is how many ListenBrainz users listened to the artist.
	Listeners int `json:"listeners"`
}

// Compilation is a compilation of various artists of a genre.
type Compilation struct {
	MBID   string   `json:"mbid"`
	Title  string   `json:"title"`
	Year   int      `json:"year,omitempty"`
	Genres []string `json:"genres,omitempty"`
}

// Page is a page of what is found: Next is the offset of the next one, Total
// how many MusicBrainz found in all. A page may hold fewer than it looked
// through: those only tagged with a genre by mistake are left out.
type Page[T any] struct {
	Items  []T `json:"items"`
	Offset int `json:"offset"`
	Next   int `json:"next"`
	Total  int `json:"total"`
}

type artistSearch struct {
	Count   int          `json:"count"`
	Artists []artistJSON `json:"artists"`
}

// ArtistsOf finds the artists of all the genres at once, the most listened
// to first, a page of MusicBrainz's search from offset on.
func (c *Client) ArtistsOf(ctx context.Context, genres []string, offset int) (Page[Artist], error) {
	q, err := tagQuery(genres)
	if err != nil {
		return Page[Artist]{}, err
	}
	var res artistSearch
	u := fmt.Sprintf("%s/artist?fmt=json&limit=%d&offset=%d&query=%s", c.opts.MusicBrainz, pageSize, offset, url.QueryEscape(q))
	if err := c.askJSON(ctx, u, nil, monthly, &res); err != nil {
		return Page[Artist]{}, err
	}
	known := c.genreSet(ctx)
	p := Page[Artist]{Items: []Artist{}, Offset: offset, Next: offset + len(res.Artists), Total: res.Count}
	for _, a := range res.Artists {
		if !tagged(a.Tags, genres) {
			continue
		}
		p.Items = append(p.Items, a.artist(known))
	}
	c.listeners(ctx, p.Items)
	slices.SortStableFunc(p.Items, func(x, y Artist) int { return cmp.Compare(y.Listeners, x.Listeners) })
	return p, nil
}

// listeners fills in how many listen to each artist. Without ListenBrainz
// the artists stay in MusicBrainz's order: the likeliest of the genre first.
func (c *Client) listeners(ctx context.Context, as []Artist) {
	if len(as) == 0 {
		return
	}
	ids := make([]string, len(as))
	for i, a := range as {
		ids[i] = a.MBID
	}
	body, _ := json.Marshal(map[string][]string{"artist_mbids": ids})
	var res []struct {
		MBID  string `json:"artist_mbid"`
		Users *int   `json:"total_user_count"`
	}
	if err := c.askJSON(ctx, c.opts.ListenBrainz+"/popularity/artist", body, monthly, &res); err != nil {
		if ctx.Err() == nil {
			slog.Warn("listenbrainz: no listeners", "err", err)
		}
		return
	}
	users := map[string]int{}
	for _, r := range res {
		if r.Users != nil {
			users[r.MBID] = *r.Users
		}
	}
	for i := range as {
		as[i].Listeners = users[as[i].MBID]
	}
}

type compilationSearch struct {
	Count  int            `json:"count"`
	Groups []releaseGroup `json:"release-groups"`
}

// CompilationsOf finds the compilations of various artists of all the
// genres at once, a page of MusicBrainz's search from offset on, the most
// likely of the genres first.
func (c *Client) CompilationsOf(ctx context.Context, genres []string, offset int) (Page[Compilation], error) {
	q, err := tagQuery(genres)
	if err != nil {
		return Page[Compilation]{}, err
	}
	q += " AND secondarytype:compilation AND arid:" + variousArtists
	var res compilationSearch
	u := fmt.Sprintf("%s/release-group?fmt=json&limit=%d&offset=%d&query=%s", c.opts.MusicBrainz, pageSize, offset, url.QueryEscape(q))
	if err := c.askJSON(ctx, u, nil, monthly, &res); err != nil {
		return Page[Compilation]{}, err
	}
	known := c.genreSet(ctx)
	p := Page[Compilation]{Items: []Compilation{}, Offset: offset, Next: offset + len(res.Groups), Total: res.Count}
	for _, g := range res.Groups {
		if !tagged(g.Tags, genres) {
			continue
		}
		p.Items = append(p.Items, Compilation{MBID: g.ID, Title: g.Title, Year: yearOf(g.FirstRelease), Genres: topGenres(g.Tags, known)})
	}
	return p, nil
}

// tagQuery asks MusicBrainz for what is tagged with every genre.
func tagQuery(genres []string) (string, error) {
	var parts []string
	for _, g := range genres {
		if g = strings.TrimSpace(g); g != "" {
			parts = append(parts, `tag:"`+luceneEscape(strings.ToLower(g))+`"`)
		}
	}
	if len(parts) == 0 {
		return "", ErrNoGenre
	}
	return strings.Join(parts, " AND "), nil
}

// ErrNoGenre is a search for the artists of no genre.
var ErrNoGenre = errors.New("no genre")

// tagged tells whether every genre is among the tags with more votes for it
// than against: MusicBrainz's search finds a tag voted down too, and a tag
// one of whose words is the genre's.
func tagged(tags []tag, genres []string) bool {
	for _, g := range genres {
		g = strings.ToLower(strings.TrimSpace(g))
		if g != "" && !slices.ContainsFunc(tags, func(t tag) bool { return t.Count > 0 && strings.ToLower(t.Name) == g }) {
			return false
		}
	}
	return true
}

// topGenres are the five tags voted for most that are genres; known is the
// genres MusicBrainz knows, nil to take any tag.
func topGenres(tags []tag, known map[string]bool) []string {
	tags = slices.Clone(tags)
	slices.SortStableFunc(tags, func(x, y tag) int { return y.Count - x.Count })
	var gs []string
	for _, t := range tags {
		if t.Count > 0 && len(gs) < 5 && (known == nil || known[strings.ToLower(t.Name)]) {
			gs = append(gs, t.Name)
		}
	}
	return gs
}

// genreSet is the genres MusicBrainz knows, nil when it cannot say.
func (c *Client) genreSet(ctx context.Context) map[string]bool {
	gs, err := c.Genres(ctx)
	if err != nil {
		return nil
	}
	set := make(map[string]bool, len(gs))
	for _, g := range gs {
		set[strings.ToLower(g)] = true
	}
	return set
}

func (c *Client) askJSON(ctx context.Context, u string, body []byte, maxAge time.Duration, v any) error {
	b, err := c.ask(ctx, u, body, maxAge)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", u, err)
	}
	return nil
}
