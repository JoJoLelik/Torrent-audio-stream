package library

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Similar is an artist like another: by what ListenBrainz users listen to
// in one sitting, and by Deezer's related artists. Deezer knows no MBID; an
// artist only it names has none.
type Similar struct {
	MBID           string `json:"mbid,omitempty"`
	Name           string `json:"name"`
	Disambiguation string `json:"disambiguation,omitempty"`
	// Score is how alike: up to 1 from each service, more for an artist
	// both name; for a recommendation, summed over the artists it is like.
	Score float64 `json:"score"`
	// Fans is how many follow the artist on Deezer; Listeners how many
	// listened on ListenBrainz.
	Fans      int `json:"fans,omitempty"`
	Listeners int `json:"listeners,omitempty"`
	// Because are the artists of the user's it is like, for a
	// recommendation.
	Because []string `json:"because,omitempty"`
	// Deezer is the artist's ID on Deezer, for its picture; 0 when only
	// ListenBrainz names it.
	Deezer int `json:"deezer,omitempty"`
}

// similarAlgorithm is the ListenBrainz model its own pages use: sessions of
// listening over 20 years.
const similarAlgorithm = "session_based_days_7500_session_300_contribution_5_threshold_10_limit_100_filter_True_skip_30"

// maxSimilar is how many alike artists are kept.
const maxSimilar = 30

// SimilarArtists finds the artists like an artist, the most alike first.
// One service failing is no error, both are.
func (c *Client) SimilarArtists(ctx context.Context, mbid string) ([]Similar, error) {
	if !isMBID(mbid) {
		return nil, ErrNotFound
	}
	var a artistJSON
	if err := c.askJSON(ctx, c.opts.MusicBrainz+"/artist/"+mbid+"?fmt=json&inc=tags", nil, monthly, &a); err != nil {
		return nil, err
	}
	lb, lbErr := c.listenBrainzSimilar(ctx, mbid)
	dz, dzErr := c.deezerRelated(ctx, a.Name)
	if lbErr != nil && dzErr != nil {
		return nil, errors.Join(lbErr, dzErr)
	}
	for _, err := range []error{lbErr, dzErr} {
		if err != nil && !errors.Is(err, ErrNotFound) && ctx.Err() == nil {
			slog.Warn("similar artists: one service failed", "artist", a.Name, "err", err)
		}
	}
	out := merge(lb, dz)
	slices.SortStableFunc(out, func(x, y Similar) int { return cmp.Compare(y.Score, x.Score) })
	if len(out) > maxSimilar {
		out = out[:maxSimilar]
	}
	c.similarListeners(ctx, out)
	return out, nil
}

func (c *Client) listenBrainzSimilar(ctx context.Context, mbid string) ([]Similar, error) {
	var res []struct {
		MBID    string `json:"artist_mbid"`
		Name    string `json:"name"`
		Comment string `json:"comment"`
		Score   int    `json:"score"`
	}
	u := c.opts.ListenBrainzLabs + "/similar-artists/json?artist_mbids=" + mbid + "&algorithm=" + similarAlgorithm
	if err := c.askJSON(ctx, u, nil, monthly, &res); err != nil {
		return nil, err
	}
	top := 1
	for _, r := range res {
		top = max(top, r.Score)
	}
	var out []Similar
	for _, r := range res {
		if r.MBID != mbid {
			out = append(out, Similar{MBID: r.MBID, Name: r.Name, Disambiguation: r.Comment, Score: float64(r.Score) / float64(top)})
		}
	}
	return out, nil
}

type deezerArtist struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Fans int    `json:"nb_fan"`
}

// deezerRelated finds the artist of that name on Deezer, the most followed
// of the name, and the artists Deezer relates to them, scored by place.
func (c *Client) deezerRelated(ctx context.Context, name string) ([]Similar, error) {
	var found struct {
		Data []deezerArtist `json:"data"`
	}
	if err := c.askJSON(ctx, c.opts.Deezer+"/search/artist?limit=10&q="+url.QueryEscape(name), nil, monthly, &found); err != nil {
		return nil, err
	}
	var who *deezerArtist
	for i, a := range found.Data {
		if norm(a.Name) == norm(name) && (who == nil || a.Fans > who.Fans) {
			who = &found.Data[i]
		}
	}
	if who == nil {
		return nil, ErrNotFound
	}
	var rel struct {
		Data []deezerArtist `json:"data"`
	}
	if err := c.askJSON(ctx, c.opts.Deezer+"/artist/"+strconv.Itoa(who.ID)+"/related?limit=50", nil, monthly, &rel); err != nil {
		return nil, err
	}
	var out []Similar
	for i, a := range rel.Data {
		out = append(out, Similar{Name: a.Name, Fans: a.Fans, Deezer: a.ID, Score: 1 - float64(i)/float64(len(rel.Data))})
	}
	return out, nil
}

// merge joins the two lists by name: an artist in both gets both scores,
// ListenBrainz's MBID and Deezer's fans.
func merge(lb, dz []Similar) []Similar {
	out := slices.Clone(lb)
	at := map[string]int{}
	for i, s := range out {
		if _, ok := at[norm(s.Name)]; !ok {
			at[norm(s.Name)] = i
		}
	}
	for _, s := range dz {
		if i, ok := at[norm(s.Name)]; ok {
			out[i].Score += s.Score
			out[i].Fans, out[i].Deezer = s.Fans, s.Deezer
			continue
		}
		at[norm(s.Name)] = len(out)
		out = append(out, s)
	}
	return out
}

// similarListeners fills in the listeners of those with an MBID.
func (c *Client) similarListeners(ctx context.Context, ss []Similar) {
	var as []Artist
	for _, s := range ss {
		if s.MBID != "" {
			as = append(as, Artist{MBID: s.MBID})
		}
	}
	c.listeners(ctx, as)
	n := map[string]int{}
	for _, a := range as {
		n[a.MBID] = a.Listeners
	}
	for i := range ss {
		ss[i].Listeners = n[ss[i].MBID]
	}
}

// Recommend finds artists like the given ones, which are the user's: an
// artist like several of them first. The given ones are left out, and so
// are those the user has, by name.
func (c *Client) Recommend(ctx context.Context, mbids []string, have []string) ([]Similar, error) {
	owned := map[string]bool{}
	for _, h := range have {
		owned[norm(h)] = true
	}
	byName := map[string]*Similar{}
	var lastErr error
	ok := 0
	for _, m := range mbids {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var a artistJSON
		if err := c.askJSON(ctx, c.opts.MusicBrainz+"/artist/"+m+"?fmt=json", nil, monthly, &a); err != nil {
			lastErr = err
			continue
		}
		owned[norm(a.Name)] = true
		ss, err := c.SimilarArtists(ctx, m)
		if err != nil {
			lastErr = err
			continue
		}
		ok++
		for _, s := range ss {
			k := norm(s.Name)
			r := byName[k]
			if r == nil {
				r = &Similar{MBID: s.MBID, Name: s.Name, Disambiguation: s.Disambiguation, Fans: s.Fans, Listeners: s.Listeners, Deezer: s.Deezer}
				byName[k] = r
			}
			r.Score += s.Score
			r.Because = append(r.Because, a.Name)
			if r.MBID == "" {
				r.MBID, r.Listeners = s.MBID, s.Listeners
			}
			if r.Deezer == 0 {
				r.Deezer, r.Fans = s.Deezer, s.Fans
			}
		}
	}
	if ok == 0 && lastErr != nil {
		return nil, lastErr
	}
	out := []Similar{}
	for k, s := range byName {
		if !owned[k] {
			out = append(out, *s)
		}
	}
	slices.SortFunc(out, func(x, y Similar) int {
		return cmp.Or(cmp.Compare(len(y.Because), len(x.Because)), cmp.Compare(y.Score, x.Score), strings.Compare(x.Name, y.Name))
	})
	if len(out) > maxRecommend {
		out = out[:maxRecommend]
	}
	return out, nil
}

// maxRecommend is how many recommendations are kept: enough for a shelf
// of each of the user's artists.
const maxRecommend = 400

// Shelf is a group of recommendations, shown together.
type Shelf struct {
	// Like is the user's artist those of the shelf are like; "" for the
	// shelf of those like several.
	Like    string    `json:"like,omitempty"`
	Artists []Similar `json:"artists"`
}

const (
	// shelfSize is how many artists a shelf shows at most, shelfMin how
	// many it needs to be shown.
	shelfSize, shelfMin = 12, 3
	// maxShelves is how many shelves of one artist's are shown.
	maxShelves = 10
)

// Shelves groups recommendations, sorted as Recommend sorts them: first
// those like several of the user's artists, then a shelf for each of the
// user's artists, in the order their likest come, of those not shown
// already. A shelf of fewer than shelfMin is not shown.
func Shelves(list []Similar) []Shelf {
	var out []Shelf
	shown := map[string]bool{}
	var mix []Similar
	for _, s := range list {
		if len(s.Because) > 1 && len(mix) < shelfSize {
			mix = append(mix, s)
			shown[norm(s.Name)] = true
		}
	}
	if len(mix) >= shelfMin {
		out = append(out, Shelf{Artists: mix})
	} else {
		clear(shown)
	}
	var seeds []string
	for _, s := range list {
		for _, b := range s.Because {
			if !slices.Contains(seeds, b) {
				seeds = append(seeds, b)
			}
		}
	}
	var shelves []Shelf
	for _, seed := range seeds {
		sh := Shelf{Like: seed}
		for _, s := range list {
			if len(sh.Artists) < shelfSize && !shown[norm(s.Name)] && slices.Contains(s.Because, seed) {
				sh.Artists = append(sh.Artists, s)
			}
		}
		if len(sh.Artists) >= shelfMin {
			for _, s := range sh.Artists {
				shown[norm(s.Name)] = true
			}
			shelves = append(shelves, sh)
		}
	}
	if len(shelves) > maxShelves {
		shelves = shelves[:maxShelves]
	}
	return append(out, shelves...)
}

// ArtistPicture is the picture of an artist on Deezer, by its ID there.
func (c *Client) ArtistPicture(ctx context.Context, id int) ([]byte, error) {
	if id <= 0 {
		return nil, ErrNotFound
	}
	return c.get(ctx, c.opts.Deezer+"/artist/"+strconv.Itoa(id)+"/image?size=medium")
}
