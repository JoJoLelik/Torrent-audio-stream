package server

import (
	"context"
	"errors"

	"torrent-audio-stream/internal/domain"
	"torrent-audio-stream/internal/library"
)

// Lyrics finds the words of a track: a file, or with number > 0 a part of
// the album image in it.
func (s *Service) Lyrics(ctx context.Context, hash string, file, number int) (library.Lyrics, error) {
	if s.opts.Library == nil {
		return library.Lyrics{}, domain.ErrDisabled
	}
	r, ok := s.Release(hash)
	if !ok {
		return library.Lyrics{}, domain.ErrNotFound
	}
	i := trackIndex(r.Tracks, file, number)
	if i < 0 {
		return library.Lyrics{}, domain.ErrNotFound
	}
	l, err := s.opts.Library.Lyrics(ctx, lyricsQuery(r, i))
	if errors.Is(err, library.ErrNotFound) {
		return library.Lyrics{}, domain.ErrNotFound
	}
	return l, err
}

// trackIndex finds a track among a release's: the file, or the part of it
// with that number; -1 if there is none.
func trackIndex(tracks []domain.Track, file, number int) int {
	for i, t := range tracks {
		if t.FileIndex == file && (number <= 0 || !t.IsPart() || t.Number == number) {
			return i
		}
	}
	return -1
}

// lyricsQuery names track i of a release for LRCLIB. MusicBrainz knows the
// album better than the file names, when it found it: its title, artist,
// and the title of the track in its listing, which a name like
// "03-old_stones_falling" is not.
func lyricsQuery(r domain.Release, i int) library.LyricsQuery {
	t := r.Tracks[i]
	q := library.LyricsQuery{Artist: t.Artist, Title: t.Title, Album: t.Album, Duration: t.Length()}
	for _, a := range r.Albums {
		for k, j := range a.Tracks {
			if j != i {
				continue
			}
			q.Album = a.Title
			if q.Artist == "" {
				q.Artist = a.Artist
			}
			if x, ok := listed(r.Tracks, a.Tracks, a.Listing, k); ok {
				q.Title = x.Title
			}
		}
	}
	if q.Artist == "" {
		q.Artist = library.ArtistOf(r.Name)
	}
	return q
}
