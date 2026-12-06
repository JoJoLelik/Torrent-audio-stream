package catalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func open(t *testing.T) *Catalog {
	t.Helper()
	c, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { at = at.Add(time.Second); return at }
	return c
}

func TestUpdateFind(t *testing.T) {
	c := open(t)
	c.Update([]string{"glass harbor"}, []string{"aa", "bb"}, func(r *Record) { r.Seeders = 5; r.Title = "t " + r.InfoHash })
	c.Update([]string{"glass harbor"}, []string{"aa"}, func(r *Record) {
		if r.Seeders != 5 {
			t.Errorf("update sees seeders %d, want the stored 5", r.Seeders)
		}
		r.Known, r.Songs = true, []string{"rain"}
	})
	c.Update([]string{"other band"}, []string{"cc"}, func(r *Record) {})

	got := c.Find([]string{"glass harbor"})
	if len(got) != 2 || got[0].InfoHash != "aa" || got[1].InfoHash != "bb" {
		t.Fatalf("find = %+v, want aa and bb", got)
	}
	if !got[0].Known || got[0].Songs[0] != "rain" || got[0].Seeders != 5 || got[0].Title != "t aa" {
		t.Errorf("aa = %+v, want the last line merged with the first", got[0])
	}
	if got := c.Find([]string{"nobody"}); len(got) != 0 {
		t.Errorf("find of an unknown artist = %+v", got)
	}
}

func TestSeveralArtists(t *testing.T) {
	c := open(t)
	c.Update([]string{"one", "two"}, []string{"aa"}, func(r *Record) { r.Seeders = 1 })
	// A change through one artist: the other's shard keeps the older line,
	// the newest wins on Find.
	c.Update([]string{"two"}, []string{"aa"}, func(r *Record) { r.Seeders = 9 })
	if got := c.Find([]string{"one"}); len(got) != 1 || got[0].Seeders != 1 {
		t.Errorf("find one = %+v, want its own shard's line", got)
	}
	got := c.Find([]string{"one", "two"})
	if len(got) != 1 || got[0].Seeders != 9 {
		t.Errorf("find both = %+v, want the newest once", got)
	}
}

func TestCompact(t *testing.T) {
	c := open(t)
	for i := range 200 {
		c.Update([]string{"band"}, []string{"aa", "bb"}, func(r *Record) { r.Seeders = i })
	}
	data, err := os.ReadFile(filepath.Join(c.dir, shard("band")))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "\n"); n > compactFrom+2 {
		t.Errorf("shard has %d lines for 2 releases, want it compacted", n)
	}
	got := c.Find([]string{"band"})
	if len(got) != 2 || got[0].Seeders != 199 {
		t.Errorf("after compaction = %+v", got)
	}
}

func TestBrokenLine(t *testing.T) {
	c := open(t)
	c.Update([]string{"band"}, []string{"aa"}, func(r *Record) { r.Seeders = 1 })
	p := filepath.Join(c.dir, shard("band"))
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"infohash":"bb","seed`); err != nil { // a write cut short
		t.Fatal(err)
	}
	f.Close()
	c.Update([]string{"band"}, []string{"cc"}, func(r *Record) {})
	got := c.Find([]string{"band"})
	if len(got) != 2 || got[0].InfoHash != "aa" || got[1].InfoHash != "cc" {
		t.Errorf("find = %+v, want aa and cc past the broken line", got)
	}
}
