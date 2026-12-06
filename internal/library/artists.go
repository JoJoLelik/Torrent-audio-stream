package library

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// artistScore is the least MusicBrainz search score of an artist taken as
// the one asked for: the name as typed scores 100, a tribute band to it 57.
// The score is only relative to the best match, which for a query that
// names nobody is someone else (any "… Band" for "Nonexistent Band"); so the
// name, its sort name or an alias must be like the query too.
const artistScore = 90

// maxArtists is how many artists a search returns: those of the same name.
const maxArtists = 5

// FindArtists finds the artists whose name is the query, the most listened
// to first. None is not an error: the query may name an album.
func (c *Client) FindArtists(ctx context.Context, q string) ([]Artist, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return []Artist{}, nil
	}
	var res struct {
		Artists []struct {
			Score    int    `json:"score"`
			SortName string `json:"sort-name"`
			Aliases  []struct {
				Name string `json:"name"`
			} `json:"aliases"`
			artistJSON
		} `json:"artists"`
	}
	u := fmt.Sprintf("%s/artist?fmt=json&limit=10&query=%s", c.opts.MusicBrainz, url.QueryEscape("artist:("+luceneEscape(q)+")"))
	if err := c.askJSON(ctx, u, nil, monthly, &res); err != nil {
		return nil, err
	}
	known := c.genreSet(ctx)
	out := []Artist{}
	for _, a := range res.Artists {
		named := similar(q, a.Name) || similar(q, a.SortName)
		for _, al := range a.Aliases {
			named = named || similar(q, al.Name)
		}
		if a.Score >= artistScore && named && len(out) < maxArtists {
			out = append(out, a.artist(known))
		}
	}
	c.listeners(ctx, out)
	slices.SortStableFunc(out, func(x, y Artist) int { return cmp.Compare(y.Listeners, x.Listeners) })
	return out, nil
}

type artistJSON struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Disambiguation string `json:"disambiguation"`
	Type           string `json:"type"`
	Country        string `json:"country"`
	LifeSpan       struct {
		Begin string `json:"begin"`
		End   string `json:"end"`
	} `json:"life-span"`
	Tags []tag `json:"tags"`
}

func (a artistJSON) artist(known map[string]bool) Artist {
	return Artist{
		MBID: a.ID, Name: a.Name, Disambiguation: a.Disambiguation, Type: a.Type, Country: a.Country,
		Begin: yearOf(a.LifeSpan.Begin), End: yearOf(a.LifeSpan.End),
		Genres: topGenres(a.Tags, known),
	}
}

// Discography is an artist and the albums, EPs, singles and the rest
// MusicBrainz knows of them.
type Discography struct {
	Artist Artist      `json:"artist"`
	Groups []DiscGroup `json:"groups"`
}

// DiscGroup is one release group of a discography: an album with all its
// editions.
type DiscGroup struct {
	MBID  string `json:"mbid"`
	Title string `json:"title"`
	Year  int    `json:"year,omitempty"`
	Date  string `json:"date,omitempty"`
	// Kind sorts it into a part of the discography: album, ep, single,
	// live, compilation, other.
	Kind string `json:"kind"`
	// Type is how MusicBrainz names it: "Album, Live".
	Type string `json:"type,omitempty"`
}

// maxGroups bounds a discography, five pages of MusicBrainz: a band long on
// the road may have over a thousand release groups, most of them bootlegs.
const maxGroups = 500

// Discography returns an artist and their release groups, the earliest
// first, a group without a date last. The studio albums and EPs are asked
// for first, by a search: a browse gives the groups in no order, and of an
// artist with more than maxGroups the studio ones could be cut off.
func (c *Client) Discography(ctx context.Context, mbid string) (Discography, error) {
	if !isMBID(mbid) {
		return Discography{}, ErrNotFound
	}
	var a artistJSON
	if err := c.askJSON(ctx, c.opts.MusicBrainz+"/artist/"+mbid+"?fmt=json&inc=tags", nil, monthly, &a); err != nil {
		return Discography{}, err
	}
	who := []Artist{a.artist(c.genreSet(ctx))}
	c.listeners(ctx, who)
	d := Discography{Artist: who[0], Groups: []DiscGroup{}}
	seen := map[string]bool{}
	studio := url.QueryEscape("arid:" + mbid + " AND primarytype:(album OR ep) AND NOT secondarytype:*")
	for _, ask := range []string{"query=" + studio, "artist=" + mbid} {
		for offset := 0; len(d.Groups) < maxGroups; {
			var res struct {
				Count       int            `json:"count"`
				BrowseCount int            `json:"release-group-count"`
				Groups      []releaseGroup `json:"release-groups"`
			}
			u := fmt.Sprintf("%s/release-group?fmt=json&limit=%d&offset=%d&%s", c.opts.MusicBrainz, pageSize, offset, ask)
			if err := c.askJSON(ctx, u, nil, monthly, &res); err != nil {
				return Discography{}, err
			}
			for _, g := range res.Groups {
				if seen[g.ID] || len(d.Groups) >= maxGroups {
					continue
				}
				seen[g.ID] = true
				d.Groups = append(d.Groups, DiscGroup{
					MBID: g.ID, Title: g.Title, Year: yearOf(g.FirstRelease), Date: g.FirstRelease,
					Kind: kindOf(g.PrimaryType, g.SecondaryTypes),
					Type: strings.Trim(strings.Join(append([]string{g.PrimaryType}, g.SecondaryTypes...), ", "), ", "),
				})
			}
			offset += len(res.Groups)
			if len(res.Groups) == 0 || offset >= max(res.Count, res.BrowseCount) {
				break
			}
		}
	}
	slices.SortStableFunc(d.Groups, func(x, y DiscGroup) int {
		switch {
		case x.Date == y.Date:
			return strings.Compare(x.Title, y.Title)
		case x.Date == "":
			return 1
		case y.Date == "":
			return -1
		}
		return strings.Compare(x.Date, y.Date)
	})
	return d, nil
}

// kindOf sorts a release group: a live album or compilation is told apart
// from a studio one, a soundtrack or remix album is "other".
func kindOf(primary string, secondary []string) string {
	has := func(s string) bool { return slices.Contains(secondary, s) }
	switch {
	case has("Compilation"):
		return "compilation"
	case has("Live"):
		return "live"
	case primary == "Album" && len(secondary) == 0:
		return "album"
	case primary == "EP" && len(secondary) == 0:
		return "ep"
	case primary == "Single":
		return "single"
	}
	return "other"
}
