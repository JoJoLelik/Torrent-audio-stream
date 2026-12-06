package library

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Song is a song as MusicBrainz knows it: the same title by the same artist,
// all its recordings together, and the albums it is on.
type Song struct {
	Title      string        `json:"title"`
	Artist     string        `json:"artist"`
	ArtistMBID string        `json:"artist_mbid,omitempty"`
	Length     time.Duration `json:"length,omitempty"`
	// Albums are the release groups it is on, studio albums first, the
	// earliest first; at most maxSongAlbums.
	Albums []SongAlbum `json:"albums"`
	// releases counts the releases of all its recordings: how widely it was
	// put out, the nearest thing MusicBrainz has to popularity.
	releases int
	named    bool // the query names the artist too
	loose    bool // not exactly the words: taken as a search found it
}

// SongAlbum is a release group a song is on.
type SongAlbum struct {
	MBID  string `json:"mbid,omitempty"` // a MusicBrainz release group; none from Deezer
	Title string `json:"title"`
	Year  int    `json:"year,omitempty"`
	Kind  string `json:"kind,omitempty"` // as kindOf; none from Deezer
}

const (
	maxSongs      = 8
	maxSongAlbums = 3
	// mbPlaces are the places of maxSongs kept for songs only MusicBrainz finds.
	mbPlaces = 3
)

type recordingSearch struct {
	Recordings []struct {
		ID           string `json:"id"`
		Title        string `json:"title"`
		Length       int64  `json:"length"` // ms
		ArtistCredit []struct {
			Name       string `json:"name"`
			JoinPhrase string `json:"joinphrase"`
			Artist     struct {
				ID string `json:"id"`
			} `json:"artist"`
		} `json:"artist-credit"`
		Releases []struct {
			Date  string `json:"date"`
			Group struct {
				ID             string   `json:"id"`
				Title          string   `json:"title"`
				PrimaryType    string   `json:"primary-type"`
				SecondaryTypes []string `json:"secondary-types"`
			} `json:"release-group"`
		} `json:"releases"`
	} `json:"recordings"`
}

// weekly is how long a song search is kept: new songs come out.
const weekly = 7 * 24 * time.Hour

// FindSongs finds songs by words that are the song's title, or its artist's
// name and its title in any order: "fogcandle we are the signal", or
// what is copied from a video's title (see cleanSong). Every word must be in
// the title or the name, and nothing else may be in them: "We Are the Signal
// 3.0" is another song. Those whose artist is named come first.
//
// Deezer and MusicBrainz are asked at once. Deezer's search knows how
// popular a song is, and the album it lists first is where the song is best
// known from; but its catalogue is cut by country, and from here it has no
// Copper Lane. MusicBrainz has everything but ranks a title's thousands of
// recordings by text alone: of "Driftwood" by Marrowkite it returned a box
// set and bootlegs. So Deezer's songs come first, and MusicBrainz adds the
// songs Deezer lacks and the years and MBIDs of albums both know. None is
// not an error; an error is when both failed.
func (c *Client) FindSongs(ctx context.Context, q string) ([]Song, error) {
	words := wordsOf(cleanSong(q))
	if len(words) == 0 {
		return []Song{}, nil
	}
	asked := set(words)
	var (
		dz, mb       []Song
		dzErr, mbErr error
		wg           sync.WaitGroup
	)
	// Words, not the text: Deezer may read "a - b" as "a, not b".
	wg.Go(func() { dz, dzErr = c.deezerSongs(ctx, strings.Join(words, " "), asked) })
	wg.Go(func() { mb, mbErr = c.musicBrainzSongs(ctx, words) })
	wg.Wait()
	switch {
	case dzErr != nil && mbErr != nil:
		return nil, mbErr
	case dzErr != nil:
		slog.Warn("songs: Deezer failed", "err", dzErr)
	case mbErr != nil:
		slog.Warn("songs: MusicBrainz failed", "err", mbErr)
	}
	return mergeSongs(dz, mb), nil
}

// mergeSongs joins the songs of both: the same artist and title once, its
// albums from both, an album both know with MusicBrainz's year and MBID.
// Taken as they were found are dropped when anything matches exactly, and
// the songs of others of the title when the artist is named.
func mergeSongs(dz, mb []Song) []Song {
	var all []Song
	at := map[string]int{}
	for _, s := range slices.Concat(dz, mb) {
		key := norm(s.Artist) + "\x00" + norm(s.Title)
		i, ok := at[key]
		if !ok {
			at[key] = len(all)
			s.Albums = slices.Clone(s.Albums)
			all = append(all, s)
			continue
		}
		have := &all[i]
		have.loose = have.loose && s.loose
		have.named = have.named || s.named
		if have.Length == 0 {
			have.Length = s.Length
		}
		for _, a := range s.Albums {
			j := slices.IndexFunc(have.Albums, func(h SongAlbum) bool { return norm(h.Title) == norm(a.Title) })
			switch {
			case j >= 0 && have.Albums[j].MBID == "":
				have.Albums[j] = a
			case j < 0 && len(have.Albums) < maxSongAlbums:
				have.Albums = append(have.Albums, a)
			}
		}
	}
	exact := slices.ContainsFunc(all, func(s Song) bool { return !s.loose })
	named := slices.ContainsFunc(all, func(s Song) bool { return s.named })
	all = slices.DeleteFunc(all, func(s Song) bool { return exact && s.loose || named && !s.named })
	// Deezer's first, but a few places kept for songs only MusicBrainz has:
	// of "hollow", Copper Lane's.
	var mine, theirs []Song
	for _, s := range all {
		if s.releases > 0 && !slices.ContainsFunc(dz, func(d Song) bool { return norm(d.Artist) == norm(s.Artist) && norm(d.Title) == norm(s.Title) }) {
			theirs = append(theirs, s)
		} else {
			mine = append(mine, s)
		}
	}
	keep := max(maxSongs-len(theirs), maxSongs-mbPlaces)
	all = slices.Concat(mine[:min(len(mine), keep)], theirs)
	if len(all) > maxSongs {
		all = all[:maxSongs]
	}
	if all == nil {
		all = []Song{}
	}
	return all
}

// match tells whether a song of that artist and title is what the words
// ask for, and whether they name the artist.
func match(asked map[string]bool, artist, title string) (ok, named bool) {
	aw, tw := set(wordsOf(artist)), set(wordsOf(title))
	if len(tw) == 0 {
		return false, false
	}
	// The title alone is all the words: the artist is not named, even if it
	// is called that. "ache" asks for every "Ache", not the band Ache's.
	alone := subset(tw, asked) && subset(asked, tw)
	named = !alone && len(aw) > 0 && subset(aw, asked) && subset(tw, asked) && subset(asked, union(aw, tw))
	return named || alone, named
}

// deezerSongs asks Deezer's search, the most relevant and popular first.
// When none of what it found is exactly the words, as with a typo, its first
// few are taken as they are.
func (c *Client) deezerSongs(ctx context.Context, q string, asked map[string]bool) ([]Song, error) {
	var res struct {
		Data []struct {
			Title    string `json:"title"`
			Duration int    `json:"duration"` // s
			Artist   struct {
				Name string `json:"name"`
			} `json:"artist"`
			Album struct {
				Title string `json:"title"`
			} `json:"album"`
		} `json:"data"`
	}
	if err := c.askJSON(ctx, c.opts.Deezer+"/search?limit=25&q="+url.QueryEscape(q), nil, weekly, &res); err != nil {
		return nil, err
	}
	var songs, loose []*Song
	at := map[string]*Song{}
	for i, t := range res.Data {
		title := baseTitle(t.Title)
		ok, named := match(asked, t.Artist.Name, title)
		if !ok && i >= 3 {
			continue
		}
		key := norm(t.Artist.Name) + "\x00" + norm(title)
		s := at[key]
		if s == nil {
			s = &Song{Title: title, Artist: t.Artist.Name, named: named, Albums: []SongAlbum{}}
			at[key] = s
			if ok {
				songs = append(songs, s)
			} else {
				loose = append(loose, s)
			}
		}
		if s.Length == 0 {
			s.Length = time.Duration(t.Duration) * time.Second
		}
		album := baseTitle(t.Album.Title)
		if album != "" && len(s.Albums) < maxSongAlbums && !slices.ContainsFunc(s.Albums, func(a SongAlbum) bool { return norm(a.Title) == norm(album) }) {
			s.Albums = append(s.Albums, SongAlbum{Title: album})
		}
	}
	if len(songs) == 0 {
		songs = loose
		for _, s := range songs {
			s.loose = true
		}
	}
	slices.SortStableFunc(songs, func(x, y *Song) int {
		switch {
		case x.named == y.named:
			return 0
		case x.named:
			return -1
		}
		return 1
	})
	out := []Song{}
	for _, s := range songs {
		if len(out) == maxSongs {
			break
		}
		out = append(out, *s)
	}
	return out, nil
}

// musicBrainzSongs asks MusicBrainz for recordings whose title or artist
// has every word; the most widely released first.
func (c *Client) musicBrainzSongs(ctx context.Context, words []string) ([]Song, error) {
	var parts []string
	for _, w := range words {
		e := luceneEscape(w)
		parts = append(parts, fmt.Sprintf(`(recording:"%s" OR artist:"%s")`, e, e))
	}
	var res recordingSearch
	u := fmt.Sprintf("%s/recording?fmt=json&limit=100&query=%s", c.opts.MusicBrainz, url.QueryEscape(strings.Join(parts, " AND ")))
	if err := c.askJSON(ctx, u, nil, monthly, &res); err != nil {
		return nil, err
	}
	asked := set(words)
	var songs []*Song
	at := map[string]*Song{}
	groups := map[*Song]map[string]*SongAlbum{}
	for _, r := range res.Recordings {
		var artist strings.Builder
		for _, a := range r.ArtistCredit {
			artist.WriteString(a.Name + a.JoinPhrase)
		}
		title := baseTitle(r.Title)
		ok, named := match(asked, artist.String(), title)
		if !ok {
			continue
		}
		key := norm(artist.String()) + "\x00" + norm(title)
		s := at[key]
		if s == nil {
			s = &Song{Title: title, Artist: artist.String(), named: named}
			if len(r.ArtistCredit) > 0 {
				s.ArtistMBID = r.ArtistCredit[0].Artist.ID
			}
			at[key] = s
			songs = append(songs, s)
			groups[s] = map[string]*SongAlbum{}
		}
		if s.Length == 0 && r.Length > 0 {
			s.Length = time.Duration(r.Length) * time.Millisecond
		}
		s.releases += len(r.Releases)
		for _, rel := range r.Releases {
			g := rel.Group
			if g.ID == "" {
				continue
			}
			a := groups[s][g.ID]
			if a == nil {
				a = &SongAlbum{MBID: g.ID, Title: g.Title, Kind: kindOf(g.PrimaryType, g.SecondaryTypes)}
				groups[s][g.ID] = a
			}
			if y := yearOf(rel.Date); y > 0 && (a.Year == 0 || y < a.Year) {
				a.Year = y
			}
		}
	}
	for _, s := range songs {
		for _, a := range groups[s] {
			s.Albums = append(s.Albums, *a)
		}
		slices.SortFunc(s.Albums, func(x, y SongAlbum) int {
			if k := cmp.Compare(kindRank(x.Kind), kindRank(y.Kind)); k != 0 {
				return k
			}
			if (x.Year == 0) != (y.Year == 0) {
				if x.Year == 0 {
					return 1
				}
				return -1
			}
			return cmp.Or(cmp.Compare(x.Year, y.Year), cmp.Compare(x.Title, y.Title))
		})
		if len(s.Albums) > maxSongAlbums {
			s.Albums = s.Albums[:maxSongAlbums]
		}
		if s.Albums == nil {
			s.Albums = []SongAlbum{}
		}
	}
	slices.SortStableFunc(songs, func(x, y *Song) int {
		if x.named != y.named {
			if x.named {
				return -1
			}
			return 1
		}
		return cmp.Compare(y.releases, x.releases)
	})
	out := []Song{}
	for _, s := range songs {
		if len(out) == maxSongs {
			break
		}
		out = append(out, *s)
	}
	return out, nil
}

// kindRank orders the albums of a song: where it first came out is most
// likely a studio album; a compilation repeats it.
func kindRank(kind string) int {
	switch kind {
	case "album":
		return 0
	case "ep":
		return 1
	case "single":
		return 2
	case "other":
		return 3
	case "live":
		return 4
	}
	return 5
}

var (
	// bracketed matches what titles of videos and uploads put in brackets:
	// "(Official Video)", "[HD]", "(Lyrics)", "(feat. X)".
	bracketedRe = regexp.MustCompile(`\([^)]*\)|\[[^\]]*\]|\{[^}]*\}|【[^】]*】`)
	// featRe is a guest and all after it: "ft. X", "feat. X".
	featRe = regexp.MustCompile(`(?i)\s(?:ft|feat|featuring)\.?\s.*$`)
	// noiseRe is what uploads add to a song's name outside brackets.
	noiseRe = regexp.MustCompile(`(?i)\b(?:official\s+(?:music\s+)?(?:video|audio|lyric\s+video|visualizer)|lyric\s+video|lyrics|music\s+video|full\s+hd|hd|hq|4k|remastered)\b|клип|премьера`)
)

// cleanSong turns what is copied from a video's or a credit's title into
// the words of a song: "Fogcandle - We Are The Signal (Official Video)
// [HD] | Tarpit Records" is "Fogcandle - We Are The Signal".
func cleanSong(q string) string {
	if i := strings.IndexAny(q, "|│"); i > 0 {
		q = q[:i]
	}
	q = bracketedRe.ReplaceAllString(q, " ")
	q = featRe.ReplaceAllString(q, "")
	q = noiseRe.ReplaceAllString(q, " ")
	return strings.Join(strings.Fields(q), " ")
}

// baseTitle drops what follows a title in brackets: "(Remastered 2011)",
// "[live]". A title that is all brackets stays.
func baseTitle(t string) string {
	if i := strings.IndexAny(t, "(["); i > 0 {
		if s := strings.TrimSpace(t[:i]); s != "" {
			return s
		}
	}
	return t
}

// wordsOf is the words of a text for matching: lower case, ё as е, letters
// and digits only.
func wordsOf(s string) []string {
	return strings.FieldsFunc(strings.ReplaceAll(strings.ToLower(s), "ё", "е"), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func set(ws []string) map[string]bool {
	m := map[string]bool{}
	for _, w := range ws {
		m[w] = true
	}
	return m
}

func subset(a, b map[string]bool) bool {
	for w := range a {
		if !b[w] {
			return false
		}
	}
	return true
}

func union(a, b map[string]bool) map[string]bool {
	m := map[string]bool{}
	for w := range a {
		m[w] = true
	}
	for w := range b {
		m[w] = true
	}
	return m
}
