package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"torrent-audio-stream/internal/domain"
)

// minScore is the least MusicBrainz search score taken as a match; a right
// title and artist score 100, a near miss well under 80.
const minScore = 80

type rgSearch struct {
	Groups []releaseGroup `json:"release-groups"`
}

type releaseGroup struct {
	ID             string   `json:"id"`
	Score          int      `json:"score"`
	Title          string   `json:"title"`
	PrimaryType    string   `json:"primary-type"`
	SecondaryTypes []string `json:"secondary-types"`
	FirstRelease   string   `json:"first-release-date"`
	ArtistCredit   []struct {
		Name string `json:"name"`
	} `json:"artist-credit"`
	Tags []tag `json:"tags"`
}

type tag struct {
	Count int    `json:"count"`
	Name  string `json:"name"`
}

type releaseBrowse struct {
	Releases []release `json:"releases"`
}

type release struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Date   string `json:"date"`
	Media  []struct {
		Position int `json:"position"`
		Tracks   []struct {
			Position int    `json:"position"`
			Title    string `json:"title"`
			Length   int64  `json:"length"` // ms
		} `json:"tracks"`
	} `json:"media"`
}

// FindAlbum looks an album up in MusicBrainz. It returns ErrNotFound when
// nothing there is close enough to the query to be trusted.
func (c *Client) FindAlbum(ctx context.Context, q Query) (domain.Album, error) {
	if q.Title == "" {
		return domain.Album{}, ErrNotFound
	}
	g, err := c.findGroup(ctx, q)
	if errors.Is(err, ErrNotFound) && q.AltArtist != "" {
		q.Artist = q.AltArtist
		g, err = c.findGroup(ctx, q)
	}
	if err != nil {
		return domain.Album{}, err
	}
	a := domain.Album{
		Dir:    q.Dir,
		Title:  g.Title,
		Artist: credit(g),
		Year:   yearOf(g.FirstRelease),
		Type:   strings.Join(append([]string{g.PrimaryType}, g.SecondaryTypes...), ", "),
		MBID:   g.ID,
	}
	a.Type = strings.Trim(a.Type, ", ")
	tags := slices.Clone(g.Tags)
	slices.SortStableFunc(tags, func(x, y tag) int { return y.Count - x.Count })
	for _, t := range tags {
		if t.Count > 0 && len(a.Genres) < 5 {
			a.Genres = append(a.Genres, t.Name)
		}
	}
	if len(q.Tracks) > 1 {
		if err := c.listing(ctx, &a, len(q.Tracks)); err != nil && !errors.Is(err, ErrNotFound) {
			return domain.Album{}, err
		}
	}
	return a, nil
}

func (c *Client) findGroup(ctx context.Context, q Query) (releaseGroup, error) {
	lq := "releasegroup:(" + luceneEscape(q.Title) + ")"
	if q.Artist != "" {
		lq += " AND artist:(" + luceneEscape(q.Artist) + ")"
	}
	var res rgSearch
	if err := c.getJSON(ctx, c.opts.MusicBrainz+"/release-group?fmt=json&limit=10&query="+url.QueryEscape(lq), &res); err != nil {
		return releaseGroup{}, err
	}
	g, ok := best(q, res.Groups)
	if !ok {
		return releaseGroup{}, ErrNotFound
	}
	return g, nil
}

// best picks the release group that matches the query: a high score, a
// similar title and artist, then the year and type the directory gives.
func best(q Query, groups []releaseGroup) (releaseGroup, bool) {
	var top releaseGroup
	topRank := -1
	for _, g := range groups {
		if g.Score < minScore || !similar(q.Title, g.Title) {
			continue
		}
		if q.Artist != "" && !similar(q.Artist, credit(g)) {
			continue
		}
		rank := g.Score
		if y := yearOf(g.FirstRelease); q.Year != 0 && y != 0 {
			switch q.Year - y {
			case 0:
				rank += 30
			case 1, -1:
				rank += 10
			}
		}
		if q.Type != "" && (strings.EqualFold(g.PrimaryType, q.Type) || slices.ContainsFunc(g.SecondaryTypes, func(s string) bool { return strings.EqualFold(s, q.Type) })) {
			rank += 5
		}
		if g.PrimaryType == "Album" {
			rank += 2
		}
		if len(g.SecondaryTypes) == 0 {
			rank++
		}
		if rank > topRank {
			top, topRank = g, rank
		}
	}
	return top, topRank >= 0
}

// listing finds an edition of the album with as many tracks as ours and
// takes its track list: one that has every track's length, an official one,
// the earliest, first. Early editions are often entered without lengths.
func (c *Client) listing(ctx context.Context, a *domain.Album, tracks int) error {
	var res releaseBrowse
	u := c.opts.MusicBrainz + "/release?fmt=json&limit=100&inc=recordings&release-group=" + url.QueryEscape(a.MBID)
	if err := c.getJSON(ctx, u, &res); err != nil {
		return err
	}
	rels := res.Releases
	slices.SortStableFunc(rels, func(x, y release) int {
		if (x.Status == "Official") != (y.Status == "Official") {
			if x.Status == "Official" {
				return -1
			}
			return 1
		}
		switch {
		case x.Date == y.Date:
			return 0
		case x.Date == "":
			return 1
		case y.Date == "":
			return -1
		}
		return strings.Compare(x.Date, y.Date)
	})
	for _, needLengths := range []bool{true, false} {
		for _, r := range rels {
			list := r.listing()
			if len(list) != tracks || needLengths && slices.ContainsFunc(list, func(t domain.AlbumTrack) bool { return t.Length == 0 }) {
				continue
			}
			a.Release, a.Listing = r.ID, list
			return nil
		}
	}
	return ErrNotFound
}

func (r release) listing() []domain.AlbumTrack {
	var list []domain.AlbumTrack
	for _, m := range r.Media {
		for _, t := range m.Tracks {
			disc := 0
			if len(r.Media) > 1 {
				disc = m.Position
			}
			list = append(list, domain.AlbumTrack{Disc: disc, Number: t.Position, Title: t.Title, Length: time.Duration(t.Length) * time.Millisecond})
		}
	}
	return list
}

// Cover returns the front cover of a release group, 250 px, as the Cover
// Art Archive has it.
func (c *Client) Cover(ctx context.Context, mbid string) ([]byte, error) {
	if !isMBID(mbid) {
		return nil, ErrNotFound
	}
	return c.get(ctx, c.opts.CoverArt+"/release-group/"+mbid+"/front-250")
}

// CoverLarge returns the front cover of a release group for a copy to keep:
// 1200 px, or 500 where the archive has no bigger one.
func (c *Client) CoverLarge(ctx context.Context, mbid string) ([]byte, error) {
	if !isMBID(mbid) {
		return nil, ErrNotFound
	}
	for _, size := range []string{"1200", "500"} {
		b, err := c.get(ctx, c.opts.CoverArt+"/release-group/"+mbid+"/front-"+size)
		if !errors.Is(err, ErrNotFound) {
			return b, err
		}
	}
	return nil, ErrNotFound
}

func (c *Client) getJSON(ctx context.Context, u string, v any) error {
	b, err := c.get(ctx, u)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", u, err)
	}
	return nil
}

func credit(g releaseGroup) string {
	var s string
	for _, a := range g.ArtistCredit {
		if s != "" {
			s += ", "
		}
		s += a.Name
	}
	return s
}

func yearOf(date string) int {
	if len(date) < 4 {
		return 0
	}
	y, _ := strconv.Atoi(date[:4])
	return y
}

func isMBID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if r != '-' {
				return false
			}
		case (r < '0' || '9' < r) && (r < 'a' || 'f' < r):
			return false
		}
	}
	return true
}

// luceneEscape quotes the characters the search syntax gives a meaning to.
func luceneEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`+-&|!(){}[]^"~*?:\/`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
