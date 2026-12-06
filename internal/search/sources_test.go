package search

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// rutorPage is testdata/rutor.html: three rows in the layout of a rutor
// search page, with invented releases. The hashes are put in here, so that
// the file has no magnet link that looks real.
func rutorPage(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/rutor.html")
	if err != nil {
		t.Fatal(err)
	}
	return []byte(strings.NewReplacer(
		"HASH1", strings.Repeat("0", 40),
		"HASH2", strings.Repeat("1", 40),
		"HASH3", strings.Repeat("2", 40),
	).Replace(string(b)))
}

func TestParseRutor(t *testing.T) {
	page := rutorPage(t)
	rs := parseRutor("http://mirror.example", page)
	if len(rs) != 3 {
		t.Fatalf("%d rows, want 3", len(rs))
	}
	r := rs[2]
	if r.InfoHash != "2222222222222222222222222222222222222222" ||
		r.Title != "Тихая Гавань (+ Степной Ветер) - Коллекция [11 CD] (1996-2004) FLAC, APE" ||
		r.URL != "http://mirror.example/torrent/100003/tihaja-gavan-kollekcija-11-cd-1996-2004-flac-ape" ||
		r.Size != parseSize("3.73", "GB") || r.Seeders != 3 || r.Leechers != 0 {
		t.Errorf("row: %+v", r)
	}
	if rs[0].Seeders != 5 || rs[0].Leechers != 1 || rs[0].Size != parseSize("17.07", "GB") || rs[0].Size < 17<<30 ||
		!rs[0].Added.Equal(time.Date(2018, 2, 19, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("first row: %+v", rs[0])
	}
}

func TestSources(t *testing.T) {
	page := rutorPage(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/knaben":
			if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("knaben: %s %s", r.Method, r.Header.Get("Content-Type"))
			}
			w.Write([]byte(`{"hits":[{"title":"Velvet Static - Discography (1992-2008) [FLAC]","hash":"3333333333333333333333333333333333333333",
				"bytes":3274912563,"seeders":13,"peers":4,"date":"2013-11-07T00:00:00+00:00","tracker":"Index A",
				"details":"https://index.example/x","categoryId":[1000000,1002000]}]}`))
		case r.URL.Path == "/q.php":
			if r.URL.Query().Get("q") != "Степной Ветер" || r.URL.Query().Get("cat") != "100" {
				t.Errorf("apibay query %v", r.URL.Query())
			}
			w.Write([]byte(`[{"id":"9556996","name":"Copper Lanterns - Low Tide (2014) [FLAC]","info_hash":"4444444444444444444444444444444444444444",
				"leechers":"0","seeders":"9","size":"325529683","added":"1391367640","category":"104"}]`))
		case r.URL.Path == "/apibay-empty/q.php":
			w.Write([]byte(`[{"id":"0","name":"No results returned","info_hash":"0000000000000000000000000000000000000000","seeders":"0","leechers":"0","size":"0","added":"0","category":"0"}]`))
		case strings.HasPrefix(r.URL.Path, "/down/"):
			w.WriteHeader(http.StatusBadGateway)
		case r.URL.Path == "/up/search/0/2/000/2/Степной Ветер":
			w.Write(page)
		default:
			t.Errorf("unexpected %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx := context.Background()

	k, err := (&Knaben{HTTP: srv.Client(), URL: srv.URL + "/knaben"}).Search(ctx, "velvet static")
	if err != nil || len(k) != 1 || k[0].Seeders != 13 || k[0].Leechers != 4 || !k[0].Lossless || k[0].Sources[0] != "Index A" || k[0].Added.Year() != 2013 {
		t.Errorf("knaben: %+v %v", k, err)
	}
	p, err := (&PirateBay{HTTP: srv.Client(), URL: srv.URL}).Search(ctx, "Степной Ветер")
	if err != nil || len(p) != 1 || p[0].Seeders != 9 || !p[0].Lossless || p[0].Size != 325529683 || p[0].Added.Year() != 2014 {
		t.Errorf("apibay: %+v %v", p, err)
	}
	if p, err := (&PirateBay{HTTP: srv.Client(), URL: srv.URL + "/apibay-empty"}).Search(ctx, "x"); err != nil || len(p) != 0 {
		t.Errorf("apibay, nothing found: %+v %v", p, err)
	}
	// The first mirror is down, the second answers.
	ru, err := (&Rutor{HTTP: srv.Client(), Mirrors: []string{srv.URL + "/down", srv.URL + "/up"}}).Search(ctx, "Степной Ветер")
	if err != nil || len(ru) != 3 || !strings.HasPrefix(ru[0].URL, srv.URL+"/up/torrent/") {
		t.Errorf("rutor: %d %v", len(ru), err)
	}
}

// TestDefault: every build searches the built-in indexes.
func TestDefault(t *testing.T) {
	if n := Default().Names(); len(n) != 3 {
		t.Errorf("indexes: %v", n)
	}
}
