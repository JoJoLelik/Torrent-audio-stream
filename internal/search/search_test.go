package search

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDescribe(t *testing.T) {
	for _, c := range []struct {
		title    string
		cat      bool // the index says lossless
		format   string
		lossless bool
		hires    bool
	}{
		{"Савва Лёвкин (Тихий Причал) - Дискография (1987-2012) МР3", false, "MP3", false, false},
		{"Коллекция [8 CD] (1983-1991) FLAC, APE", false, "FLAC", true, false},
		{"Vexmoor - Kettle Weather (2024) [24Bit-96kHz] FLAC [PLUMREC]", false, "FLAC", true, true},
		{"Iron Lantern - Saltwater Hymns (2025) [FLAC 24-48]", false, "FLAC", true, true},
		{"Vexmoor - Let's Run [Mp3 320 kbps] Punk", true, "MP3", false, false},
		{"Some Album (1999)", true, "", true, false},
		{"Some Album (1999) [Lossless]", false, "", true, false},
		{"Grey Harbor - TLWTS [SACD ISO]", false, "DSD", true, true},
	} {
		r := Result{Title: c.title, Lossless: c.cat}
		describe(&r)
		if r.Format != c.format || r.Lossless != c.lossless || r.HiRes != c.hires {
			t.Errorf("%q: %q lossless=%v hires=%v", c.title, r.Format, r.Lossless, r.HiRes)
		}
	}
}

func TestYears(t *testing.T) {
	for _, c := range []struct {
		title string
		year  int
		disco bool
	}{
		{"Савва Лёвкин (Тихий Причал) - Дискография (1987-2012) МР3", 1987, true},
		{"Iron Lantern Discography 1997-2016 FLAC", 1997, true},
		{"Тихий Причал - 7 альбомов (2011-1989) FLAC", 1989, true},
		{"Коллекция [8 CD] (1983-1991) FLAC, APE", 1983, true},
		{"Grey Harbor - The Silver Collection (2000) FLAC", 2000, false},
		{"Grey Harbor - The Silver Collection (2000) [2CD] FLAC", 2000, false},
		{"Тихий Причал - Коллекция [10 дисков] (2015) FLAC", 2015, true},
		{"Iron Lantern - Collection (1998-2O17) [7 CDs]", 1998, true},
		{"ТП - 15 лет - Концерт в клубе 01.06.2010 (2012) APE", 2012, false},
		{"Iron Lantern - Harbor Lights [24-Bit, Hi-Res, Live] (2019) FLAC", 2019, false},
		{"Vexmoor - Paper Boats (1997, Remastered 2011) [FLAC]", 1997, false},
		{"Iron Lantern - 2012 - The Night Ferry [24bit 96kHz]", 2012, false},
		{"Vexmoor - Let's Run [Mp3 320 kbps] Punk", 0, false},
		{"Album [FLAC 24-192] 1000 Hz 12345", 0, false},
	} {
		r := Result{Title: c.title}
		describe(&r)
		if r.Year != c.year || r.Discography != c.disco {
			t.Errorf("%q: year %d discography %v", c.title, r.Year, r.Discography)
		}
	}
}

func TestOrder(t *testing.T) {
	var rs []Result
	for i, c := range []struct {
		title string
		seeds int
	}{
		{"X - No Year [FLAC]", 50},
		{"X - B (2003) [FLAC]", 1},
		{"X - Discography (1990-2010) [FLAC]", 2},
		{"X - A (1995) [FLAC]", 3},
		{"X - B (2003) [APE]", 9},
		{"X - Дискография [FLAC]", 7},
	} {
		rs = append(rs, Result{Title: c.title, Seeders: c.seeds, InfoHash: strings.Repeat(string(rune('a'+i)), 40)})
	}
	var got []string
	for _, r := range merge(rs, func(string) bool { return true }) {
		got = append(got, r.Title)
	}
	want := []string{"X - Дискография [FLAC]", "X - Discography (1990-2010) [FLAC]", "X - A (1995) [FLAC]",
		"X - B (2003) [APE]", "X - B (2003) [FLAC]", "X - No Year [FLAC]"}
	if !slices.Equal(got, want) {
		t.Errorf("order\n got %q\nwant %q", got, want)
	}
}

type fake struct {
	name string
	rs   []Result
	err  error
	n    atomic.Int32
}

func (f *fake) Name() string { return f.name }
func (f *fake) Search(ctx context.Context, q string) ([]Result, error) {
	f.n.Add(1)
	return f.rs, f.err
}

// An index that answers "too many requests" is not asked again for a
// while; the others go on answering.
func TestSearchLeavesRateLimitedAlone(t *testing.T) {
	const h = "AB12CD34EF56AB12CD34EF56AB12CD34EF56AB12"
	a := &fake{name: "Index A", err: fmt.Errorf("%w: a.example: 429", ErrRateLimited)}
	b := &fake{name: "Index B", rs: []Result{{Title: "Vexmoor - Hollow Lantern", InfoHash: h, Seeders: 3}}}
	s := New(a, b)
	for i, q := range []string{"vexmoor", "vexmoor hollow"} {
		ans, err := s.Search(context.Background(), q, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(ans.Results) != 1 || ans.Errors["Index A"] == "" {
			t.Errorf("search %d: %+v", i, ans)
		}
	}
	if n := a.n.Load(); n != 1 {
		t.Errorf("index A asked %d times, want once", n)
	}
	if n := b.n.Load(); n != 2 {
		t.Errorf("index B asked %d times, want twice", n)
	}
}

func TestSearchMerges(t *testing.T) {
	const h = "AB12CD34EF56AB12CD34EF56AB12CD34EF56AB12"
	a := &fake{name: "Index A", rs: []Result{
		{Title: "Vexmoor - Discography (1994-2009) [FLAC]", InfoHash: h, Seeders: 13, Size: 100, Sources: []string{"Index B"}},
		{Title: "Vexmoor - Let's Run [Mp3 320 kbps]", InfoHash: strings.Repeat("ab", 20), Seeders: 20, Sources: []string{"Index B"}},
		{Title: "broken", InfoHash: "xyz"},
	}}
	b := &fake{name: "Index B", rs: []Result{
		{Title: "Vexmoor - Discography (1994-2009) [FLAC]", InfoHash: strings.ToLower(h), Seeders: 15, Leechers: 2, Sources: []string{"Index B"}},
		{Title: "Vexmoo&eacute;r - not it [FLAC]", InfoHash: strings.Repeat("cd", 20), Seeders: 99},
	}}
	c := &fake{name: "Index C", err: errors.New("index-c.example: 503")}
	s := New(a, b, c)

	ans, err := s.Search(context.Background(), "  vexmoor  ", true)
	if err != nil {
		t.Fatal(err)
	}
	if ans.Query != "vexmoor" || len(ans.Results) != 1 || ans.Errors["Index C"] == "" {
		t.Fatalf("answer %+v", ans)
	}
	r := ans.Results[0]
	if r.InfoHash != strings.ToLower(h) || r.Seeders != 15 || r.Leechers != 2 || r.Size != 100 || !slices.Equal(r.Sources, []string{"Index B"}) {
		t.Errorf("merged %+v", r)
	}
	if !strings.HasPrefix(r.Magnet, "magnet:?xt=urn:btih:"+strings.ToLower(h)+"&dn=Vexmoor") || !strings.Contains(r.Magnet, "&tr=udp%3A%2F%2Ftracker.opentrackr.org") {
		t.Errorf("magnet %s", r.Magnet)
	}

	// Everything: the discography first even with fewer seeders, the release
	// with no year last; the same query again comes from the cache.
	all, _ := s.Search(context.Background(), "Vexmoor", false)
	if len(all.Results) != 2 || !all.Results[0].Discography || all.Results[0].Year != 1994 || all.Results[1].Seeders != 20 {
		t.Errorf("all: %+v", all.Results)
	}
	if a.n.Load() != 1 {
		t.Errorf("asked %d times, want once", a.n.Load())
	}
	if got := merge([]Result{
		{Title: "Сборник - Левкой у дороги (2026) FLAC", InfoHash: strings.Repeat("11", 20)},
		{Title: "Савва Лёвкин &amp; ТП - Концерт [FLAC]", InfoHash: strings.Repeat("22", 20)},
	}, func(title string) bool { return hasWords(title, []string{"левкин"}) }); len(got) != 1 || got[0].Title != "Савва Лёвкин & ТП - Концерт [FLAC]" {
		t.Errorf("words of the query, ё as е, entities: %+v", got)
	}
	if _, err := s.Search(context.Background(), " ", false); !errors.Is(err, ErrEmpty) {
		t.Errorf("empty query: %v", err)
	}
}
