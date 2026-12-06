// Package library looks up what online music libraries know: MusicBrainz
// the albums in a release (year, type, genres, track list), the genres and
// the artists and compilations of a genre, an artist's discography; the
// Cover Art Archive covers; ListenBrainz how many people listen to an
// artist and which artists are alike, as does Deezer; LRCLIB the words of
// a song. None of them needs an account or a key.
//
// Every answer is kept on disk and asked for once, or once a month for what
// changes: MusicBrainz allows one request a second and, like the others, now
// and then answers 503 when busy.
package library

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Options struct {
	// CacheDir keeps the answers; empty keeps nothing (tests).
	CacheDir string
	// UserAgent names the program, as MusicBrainz asks of every client.
	UserAgent string

	// Base URLs of the services, for tests; empty means the real ones.
	MusicBrainz  string
	CoverArt     string
	ListenBrainz string
	// ListenBrainzLabs answers which artists are alike.
	ListenBrainzLabs string
	LRCLib           string
	Deezer           string

	HTTP *http.Client
	// Backoff is the first pause before a retry; 0 means 1 s.
	Backoff time.Duration
}

type Client struct {
	opts Options

	mu   sync.Mutex
	next map[string]time.Time // per host: when the next request may go
}

func New(opts Options) *Client {
	if opts.MusicBrainz == "" {
		opts.MusicBrainz = "https://musicbrainz.org/ws/2"
	}
	if opts.CoverArt == "" {
		opts.CoverArt = "https://coverartarchive.org"
	}
	if opts.ListenBrainz == "" {
		opts.ListenBrainz = "https://api.listenbrainz.org/1"
	}
	if opts.LRCLib == "" {
		opts.LRCLib = "https://lrclib.net/api"
	}
	if opts.ListenBrainzLabs == "" {
		opts.ListenBrainzLabs = "https://labs.api.listenbrainz.org"
	}
	if opts.Deezer == "" {
		opts.Deezer = "https://api.deezer.com"
	}
	if opts.HTTP == nil {
		opts.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	if opts.Backoff == 0 {
		opts.Backoff = time.Second
	}
	return &Client{opts: opts, next: map[string]time.Time{}}
}

// ErrNotFound is a definite "no such thing" from a service, kept in the
// cache like an answer.
var ErrNotFound = errors.New("not found")

// interval is the least time between two requests to a host.
func interval(host string) time.Duration {
	if host == "musicbrainz.org" {
		return 1100 * time.Millisecond
	}
	return 200 * time.Millisecond
}

const retries = 4

// get returns the body at u, from the cache if it was fetched before.
func (c *Client) get(ctx context.Context, u string) ([]byte, error) {
	return c.ask(ctx, u, nil, 0)
}

// ask returns the answer to a GET of u, or to a POST of body to u, from the
// cache if it was fetched less than maxAge ago (ever, for 0). An older answer
// is still returned when the service fails to give a new one.
func (c *Client) ask(ctx context.Context, u string, body []byte, maxAge time.Duration) ([]byte, error) {
	file := c.cacheFile(u, body)
	fresh := func(fi os.FileInfo) bool { return maxAge == 0 || time.Since(fi.ModTime()) < maxAge }
	var stale []byte
	if file != "" {
		if fi, err := os.Stat(file); err == nil {
			b, err := os.ReadFile(file)
			if err == nil && fresh(fi) {
				return b, nil
			}
			stale = b
		} else if fi, err := os.Stat(file + ".404"); err == nil && fresh(fi) {
			return nil, ErrNotFound
		}
	}
	b, err := c.retry(ctx, u, body, file)
	if err != nil && stale != nil && !errors.Is(err, ErrNotFound) && ctx.Err() == nil {
		slog.Debug("library: an old answer", "url", u, "err", err)
		return stale, nil
	}
	return b, err
}

func (c *Client) retry(ctx context.Context, u string, body []byte, file string) ([]byte, error) {
	var err error
	pause := c.opts.Backoff
	for try := 0; try < retries; try++ {
		if try > 0 {
			if err := sleep(ctx, pause); err != nil {
				return nil, err
			}
			pause *= 2
		}
		var b []byte
		var retry bool
		b, retry, err = c.fetch(ctx, u, body)
		switch {
		case err == nil:
			c.keep(file, b)
			c.drop(file + ".404")
			return b, nil
		case errors.Is(err, ErrNotFound):
			c.keep(file+".404", nil)
			c.drop(file)
			return nil, err
		case !retry || ctx.Err() != nil:
			return nil, err
		}
		slog.Debug("library: retry", "url", u, "err", err)
	}
	return nil, err
}

// fetch makes one request; retry tells whether another try may succeed.
func (c *Client) fetch(ctx context.Context, u string, post []byte) (body []byte, retry bool, err error) {
	pu, err := url.Parse(u)
	if err != nil {
		return nil, false, err
	}
	if err := c.wait(ctx, pu.Host); err != nil {
		return nil, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if post != nil {
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(post))
	}
	if err != nil {
		return nil, false, err
	}
	if post != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.opts.HTTP.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	switch {
	case err != nil:
		return nil, true, err
	case resp.StatusCode == http.StatusOK:
		return b, false, nil
	case resp.StatusCode == http.StatusNotFound:
		return nil, false, ErrNotFound
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return nil, true, fmt.Errorf("%s: %s", pu.Host, resp.Status)
	}
	return nil, false, fmt.Errorf("%s: %s", pu.Host, resp.Status)
}

// wait holds a request to a host until its turn.
func (c *Client) wait(ctx context.Context, host string) error {
	c.mu.Lock()
	now := time.Now()
	at := c.next[host]
	if at.Before(now) {
		at = now
	}
	c.next[host] = at.Add(interval(host))
	c.mu.Unlock()
	return sleep(ctx, at.Sub(now))
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) cacheFile(u string, body []byte) string {
	if c.opts.CacheDir == "" {
		return ""
	}
	key := []byte(u)
	if body != nil {
		key = append(append(key, 0), body...)
	}
	sum := sha1.Sum(key)
	h := hex.EncodeToString(sum[:])
	return filepath.Join(c.opts.CacheDir, h[:2], h)
}

// drop removes an answer from the cache, as a newer one says otherwise.
func (c *Client) drop(file string) {
	if c.opts.CacheDir != "" {
		os.Remove(file)
	}
}

// keep writes an answer to the cache, through a temporary file so that a
// crash never leaves half of one.
func (c *Client) keep(file string, b []byte) {
	if c.opts.CacheDir == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		slog.Warn("library cache", "err", err)
		return
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		slog.Warn("library cache", "err", err)
		return
	}
	if err := os.Rename(tmp, file); err != nil {
		slog.Warn("library cache", "err", err)
	}
}
