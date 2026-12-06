package server

import (
	"cmp"
	"context"
	"log/slog"
	"slices"

	"torrent-audio-stream/internal/library"
	"torrent-audio-stream/internal/playlistimport"
	"torrent-audio-stream/internal/search"
)

// planAlbums is how many albums the songs of one artist of a list take for
// a discography to be looked for first: one release for all of them.
const planAlbums = 2

// artistOf is the key the songs of a list are put together by: the first
// artist of several.
func artistOf(tr playlistimport.Track) string {
	return playlistimport.Key(playlistimport.Artists(tr.Artist)[0])
}

// sameArtist are the tracks by the artist key k.
func sameArtist(tracks []playlistimport.Track, k string) []playlistimport.Track {
	var out []playlistimport.Track
	for _, tr := range tracks {
		if artistOf(tr) == k {
			out = append(out, tr)
		}
	}
	return out
}

// plannedSong is a song of an artist's that is still to be found.
type plannedSong struct {
	tr     playlistimport.Track
	want   songWant
	albums []library.SongAlbum // to search, the best first
}

// planArtist prepares the import of the songs of one artist of a list:
// it finds the album of each, the one most of them share first, and when
// they take planAlbums or more, adds a discography of the artist that
// holds the most of them, for each song to be taken from it in its turn.
// It returns the album each song is to be searched by first.
func (s *Service) planArtist(ctx context.Context, group []playlistimport.Track) map[playlistimport.Track]string {
	var songs []plannedSong
	var artist string
	for _, tr := range group {
		if ctx.Err() != nil {
			return nil
		}
		w := wantOf(tr)
		if w.title == "" || s.savedMatch(w) != "" {
			continue
		}
		if _, _, ok := s.cachedMatch(w); ok {
			continue
		}
		song, why := s.findSong(ctx, tr, w)
		if why != "" {
			continue
		}
		for _, k := range artistKeys(song.Artist) {
			if !slices.Contains(w.artists, k) {
				w.artists = append(w.artists, k)
			}
		}
		artist = cmp.Or(artist, song.Artist)
		songs = append(songs, plannedSong{tr, w, albumsToSearch(orderAlbums(song.Albums, tr.Album), w)})
	}
	if len(songs) < 2 {
		return nil
	}
	lists := make([][]library.SongAlbum, len(songs))
	for i, p := range songs {
		lists[i] = p.albums
	}
	picks, albums := sharedAlbums(lists)
	hints := map[playlistimport.Track]string{}
	for i, p := range songs {
		if picks[i] != "" {
			hints[p.tr] = picks[i]
		}
	}
	slog.Info("import: artist", "artist", artist, "songs", len(songs), "albums", albums)
	if albums >= planAlbums && artist != "" {
		wants := make([]songWant, len(songs))
		for i, p := range songs {
			wants[i] = p.want
		}
		s.addDiscography(ctx, artist, wants)
	}
	return hints
}

// sharedAlbums picks for each song, by its albums the best first, the one
// most of the songs are on: the fewest releases for them all. It returns
// the title picked for each, "" for a song the library knows no album of,
// and how many albums are picked in all.
func sharedAlbums(lists [][]library.SongAlbum) ([]string, int) {
	count := map[string]int{}
	for _, l := range lists {
		seen := map[string]bool{}
		for _, a := range l {
			if k := playlistimport.Key(playlistimport.Base(a.Title)); k != "" && !seen[k] {
				seen[k] = true
				count[k]++
			}
		}
	}
	picks := make([]string, len(lists))
	picked := map[string]bool{}
	for i, l := range lists {
		best := -1
		for j, a := range l {
			k := playlistimport.Key(playlistimport.Base(a.Title))
			if k != "" && (best < 0 || count[k] > count[playlistimport.Key(playlistimport.Base(l[best].Title))]) {
				best = j
			}
		}
		if best >= 0 {
			picks[i] = l[best].Title
			picked[playlistimport.Key(playlistimport.Base(l[best].Title))] = true
		}
	}
	return picks, len(picked)
}

// addDiscography looks for the artist's discographies, tries importReleases
// of them at once and keeps the one that holds the most of the songs, out
// of the queue: their tracks are taken from it as the songs come. The rest
// are deleted again unless they were in the cache before.
func (s *Service) addDiscography(ctx context.Context, artist string, wants []songWant) {
	for _, lossless := range []bool{true, false} {
		if ctx.Err() != nil {
			return
		}
		ans, err := s.opts.Search.Search(ctx, artist, lossless)
		if err != nil {
			slog.Info("import: discography search", "artist", artist, "err", err)
			continue
		}
		s.catalogFound(ans.Results, wants[0].artists, "")
		rs := slices.DeleteFunc(releaseOrder(ans.Results, false), func(r search.Result) bool { return !r.Discography })
		if len(rs) > importReleases {
			rs = rs[:importReleases]
		}
		if len(rs) == 0 {
			continue
		}
		if s.bestRelease(ctx, rs, wants) {
			return
		}
	}
}

// bestRelease adds the releases at once and keeps the one ready that holds
// the most of the songs; it tells whether one held any.
func (s *Service) bestRelease(ctx context.Context, rs []search.Result, wants []songWant) bool {
	ch := make(chan candidate, len(rs))
	for _, r := range rs {
		go func() {
			c := s.readyRelease(ctx, r, wants[0])
			s.catalogTried(r, c, wants[0].artists, ctx.Err() != nil)
			ch <- c
		}()
	}
	var best string
	most := 0
	var all []candidate
	for range rs {
		c := <-ch
		all = append(all, c)
		if c.rel.InfoHash == "" {
			continue
		}
		n := 0
		for _, w := range wants {
			if trackOf(c.rel, w, c.title) >= 0 {
				n++
			}
		}
		slog.Info("import: discography tried", "torrent", c.hash, "title", c.title, "songs", n, "of", len(wants), "why", c.why)
		if n > most {
			most, best = n, c.hash
		}
	}
	for _, c := range all {
		switch {
		case c.hash == best, c.had && !c.queued:
			if !c.queued {
				s.unqueueTried(c.hash)
			}
		case !c.had:
			s.dropTried(c.hash)
		}
	}
	return best != ""
}
