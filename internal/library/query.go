package library

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/meta"
)

// Query describes one album of a release as its directory names it.
type Query struct {
	Dir    string // the album's directory in the torrent, "." for the root
	Artist string
	Title  string
	Year   int    // 0 if the name has none
	Type   string // "EP", "Single", "Demo", "Live" if the name says so
	Tracks []int  // indices into the release's tracks

	// AltArtist is tried when Artist finds nothing: the top directory of a
	// discography that keeps side projects apart, "Чердачный оркестр/1993 - …".
	AltArtist string
}

var (
	yearAnyRe = regexp.MustCompile(`(?:^|\D)((?:19|20)\d{2})(?:\D|$)`)
	// leading "1997 - ", "(2003) ", "1986b - ", "1987-88 - ", "!1990 - "
	leadYearRe = regexp.MustCompile(`^!?[(\[]?(?:19|20)\d{2}[a-z]?(?:-\d{2}(?:\d{2})?)?[)\]]?\s*[-.–]?\s*`)
	// trailing " (…)", " […]", " - 2023", " 2008"
	tailRe = regexp.MustCompile(`(?:\s*(?:\([^)]*\)|\[[^\]]*\]|-\s*(?:19|20)\d{2}|\s(?:19|20)\d{2}))+\s*$`)
	// trailing " - E.P", " EP", " single"
	tailTypeRe = regexp.MustCompile(`(?i)[\s\-–_]+(e\.?p\.?|single|demo|lp)\s*$`)
	// the type a name gives in brackets or at its end
	typeRe = regexp.MustCompile(`(?i)(?:[(\[\s\-]|^)(e\.?p\.?|single|demo|live)(?:[)\]\s]|$)`)
	// what a torrent's name adds to the artist's: "Дискография", "(Expanded)"
	nameNoiseRe = regexp.MustCompile(`(?i)\s*[-–]?\s*(?:discography|дискография|collection|коллекция)\b.*$`)
)

// Queries splits a release's tracks into albums, one per directory, and
// names each from its directory and the release's name.
func Queries(releaseName string, tracks []domain.Track) []Query {
	artist := ArtistOf(releaseName)
	var out []Query
	at := map[string]int{}
	for i, t := range tracks {
		dir := meta.AlbumDir(t.Path)
		j, ok := at[dir]
		if !ok {
			j = len(out)
			at[dir] = j
			out = append(out, albumQuery(dir, releaseName, artist, t))
		}
		out[j].Tracks = append(out[j].Tracks, i)
	}
	return out
}

func albumQuery(dir, releaseName, artist string, t domain.Track) Query {
	name := releaseName
	if dir != "." {
		name = path.Base(dir)
	}
	if artist == "" {
		artist = t.Artist
	}
	q := Query{Dir: dir, Artist: artist}
	q.Title, q.Year, q.Type = ParseAlbum(name, artist)
	if top, _, nested := strings.Cut(dir, "/"); nested && !strings.HasPrefix(top, "!") && !leadYearRe.MatchString(top) &&
		norm(top) != norm(artist) && norm(top) != norm(q.Title) {
		q.AltArtist = top
	}
	return q
}

// ParseAlbum reads an album's title, year and type from its directory name:
// "1998 - Lowtide (Notes from the Quay)", "Halvard Quay-Window Seat - E.P",
// "1986 - Тёплые провода (2003, Тихий Двор, TD-017 CD)".
func ParseAlbum(name, artist string) (title string, year int, typ string) {
	name = strings.TrimSpace(strings.ReplaceAll(name, "_", " "))
	if artist != "" && len(name) > len(artist) && strings.EqualFold(name[:len(artist)], artist) {
		if rest := strings.TrimLeft(name[len(artist):], " -–—"); rest != "" && rest != name[len(artist):] {
			name = rest
		}
	}
	if m := yearAnyRe.FindStringSubmatch(name); m != nil {
		year, _ = strconv.Atoi(m[1])
	}
	if m := typeRe.FindStringSubmatch(name); m != nil {
		switch strings.ToLower(strings.ReplaceAll(m[1], ".", "")) {
		case "ep":
			typ = "EP"
		case "single":
			typ = "Single"
		case "demo":
			typ = "Demo"
		case "live":
			typ = "Live"
		}
	}
	title = leadYearRe.ReplaceAllString(name, "")
	for {
		t := strings.TrimSpace(tailTypeRe.ReplaceAllString(tailRe.ReplaceAllString(title, ""), ""))
		if t == title || t == "" {
			break
		}
		title = t
	}
	if title == "" {
		title = name
	}
	return title, year, typ
}

// ArtistOf guesses the artist from a release's name: "Tin Meridian (Expanded)",
// "Белая Верфь - Дискография", "Halvard Quay - Halvard Quay (2008) [FLAC]".
// Empty for a name that is only an album's, which cannot be told apart from
// an artist's; the tracks' own artist is used then.
func ArtistOf(releaseName string) string {
	artist, _ := meta.ParseAlbumName(releaseName)
	if artist == "" {
		artist = releaseName
	}
	artist = nameNoiseRe.ReplaceAllString(artist, "")
	artist = strings.TrimSpace(tailRe.ReplaceAllString(artist, ""))
	if leadYearRe.MatchString(artist) {
		return ""
	}
	return artist
}

// norm is a name reduced for comparing: lower case, letters and digits only,
// ё as е.
func norm(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r == 'ё':
			b.WriteRune('е')
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// similar reports whether two titles name the same thing, allowing one to
// be the other with a subtitle: "Lowtide" and "Lowtide (Notes from the
// Quay)".
func similar(a, b string) bool {
	na, nb := norm(a), norm(b)
	if na == "" || nb == "" {
		return false
	}
	return na == nb || strings.HasPrefix(na, nb) || strings.HasPrefix(nb, na)
}
