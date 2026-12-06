package search

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestDistance(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"calvarion", "calvarion", 0},
		{"calvarrion", "calvarion", 1}, // a letter more
		{"ironvae", "ironvale", 1},     // a letter less
		{"vortxe", "vortex", 1},        // two swapped
		{"звонница", "звонниза", 1},
		{"abc", "xyz", 3},
		{"kordane", "cordana", 2},
		{"a", "abcdef", 3}, // past max: any number above it
	} {
		if got := distance([]rune(c.a), []rune(c.b), 2); min(got, 3) != min(c.want, 3) {
			t.Errorf("distance(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestNumber(t *testing.T) {
	for w, want := range map[string]int{"3": 3, "03": 3, "iii": 3, "iv": 4, "ix": 9, "xiv": 14, "xxxix": 39, "i": 1} {
		if n, ok := number(w); !ok || n != want {
			t.Errorf("number(%q) = %d %v, want %d", w, n, ok, want)
		}
	}
	for _, w := range []string{"mix", "civil", "ii3", "", "iiii", "vx"} {
		if n, ok := number(w); ok {
			t.Errorf("number(%q) = %d, want none", w, n)
		}
	}
}

func TestLooseMatches(t *testing.T) {
	l, ok := looseOf("Embers in Grey III: A Tribute to Grey Harbor")
	if !ok || l.query != "embers grey" || !slices.Equal(l.numbers, []int{3}) {
		t.Fatalf("loose %+v", l)
	}
	for title, want := range map[string]bool{
		"VA - Embers In Grey 3 (2003) [FLAC]":                  true,
		"Embers In Grey III - A Tribute To Grey Harbor (2003)": true,
		"Embers In Grey I & II [EAC-FLAC]":                     false, // not the third
		"Grey Harbor - Embers (1970)":                          false, // no 3
	} {
		if l.matches(title) != want {
			t.Errorf("%q: %v, want %v", title, !want, want)
		}
	}

	l, _ = looseOf("Calvarrion - Ascend (1991) [FLAC]")
	if l.query != "calvarrion ascend" || len(l.numbers) != 0 {
		t.Errorf("loose %+v: the year and the brackets go", l)
	}
	for title, want := range map[string]bool{
		"Calvarion - Ascend (1991) [FLAC]":     true,
		"CALVARION — Ascend [Remastered 1997]": true,
		"Calvarion - Ascend MP3":               true,
		"Calvarion - Under the Ashes":          false,
		"Hollow Saints - Ascend":               false,
	} {
		if l.matches(title) != want {
			t.Errorf("%q: %v, want %v", title, !want, want)
		}
	}

	// Every word that matters must be there; a short word must be the same.
	l, _ = looseOf("Ironvale Harvest of Lanterns Remastered Deluxe")
	if l.query != "ironvale harvest lanterns" {
		t.Errorf("loose %+v", l)
	}
	if !l.matches("Ironvale - Harvest Of Lanterns (1984)") || !l.matches("Ironvae - Harvest of Lantrns") {
		t.Error("a near title left out")
	}
	if l.matches("Harvest of Lanterns [FLAC]") {
		t.Error("a word missing, but taken")
	}
	l, _ = looseOf("Rustified The Tribute To Rusty Vance")
	if l.matches("Rusty Vance - Milo Crane Tribute (1987) FLAC") {
		t.Error("the rare word missing, but taken")
	}
	l, _ = looseOf("Tan Kettle")
	if !l.matches("Tan Kettle IV") || l.matches("Tin Kettle") || l.matches("Tarn Kettle") {
		t.Error("a short word must be the same")
	}

	if _, ok := looseOf("The 1991"); ok {
		t.Error("nothing to ask for, but loose")
	}
	if l, _ := looseOf("Тихий Причал: Лучшее"); l.query != "тихий причал" {
		t.Errorf("loose %+v", l)
	}
}

// byQuery answers each query with its own results and remembers what it
// was asked.
type byQuery struct {
	name    string
	answers map[string][]Result
	mu      sync.Mutex
	asked   []string
}

func (f *byQuery) Name() string { return f.name }
func (f *byQuery) Search(ctx context.Context, q string) ([]Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, q)
	return f.answers[q], nil
}

// looseIndex finds anything near only when asked loosely.
type looseIndex struct {
	byQuery
	loose map[string][]Result
}

func (f *looseIndex) SearchLoose(ctx context.Context, q string) ([]Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, "~"+q)
	return f.loose[q], nil
}

func TestSearchLoose(t *testing.T) {
	hash := func(c string) string { return strings.Repeat(c, 40) }
	exact := &byQuery{name: "Index C", answers: map[string][]Result{
		// The typo is in the query: only the other word finds anything.
		"ascend": {
			{Title: "Calvarion - Ascend (1991) [FLAC]", InfoHash: hash("a"), Seeders: 5, Lossless: true},
			{Title: "Ascend - Hymns (2003) [FLAC]", InfoHash: hash("b"), Seeders: 9, Lossless: true},
		},
		"Calvarion Ascend": {{Title: "Calvarion - Ascend (1991) [FLAC]", InfoHash: hash("a"), Seeders: 5, Lossless: true}},
	}}
	near := &looseIndex{byQuery: byQuery{name: "Index A"}, loose: map[string][]Result{
		"calvarrion ascend": {
			{Title: "Calvarion - Ascend MP3", InfoHash: hash("c"), Seeders: 30},
			{Title: "Hollow Saints - Ascend", InfoHash: hash("d"), Seeders: 99, Lossless: true},
		},
	}}
	s := New(near, exact)

	// Found as typed: no second try.
	a, _ := s.Search(context.Background(), "Calvarion Ascend", true)
	if len(a.Results) != 1 || a.Loose != "" || len(near.asked) != 1 {
		t.Errorf("as typed: %+v, Index A asked %q", a, near.asked)
	}

	// A typo: Index A is asked to find near titles itself, Index C each
	// long word on its own; what is near the query is kept.
	a, _ = s.Search(context.Background(), "Calvarrion Ascend", false)
	var got []string
	for _, r := range a.Results {
		got = append(got, r.Title)
	}
	slices.Sort(got)
	if a.Loose != "calvarrion ascend" || !slices.Equal(got, []string{"Calvarion - Ascend (1991) [FLAC]", "Calvarion - Ascend MP3"}) {
		t.Errorf("loose: %q, %q", a.Loose, got)
	}
	if !slices.Contains(near.asked, "~calvarrion ascend") {
		t.Errorf("Index A asked %q", near.asked)
	}
	slices.Sort(exact.asked)
	if !slices.Equal(exact.asked, []string{"Calvarion Ascend", "Calvarrion Ascend", "ascend", "calvarrion", "calvarrion ascend"}) {
		t.Errorf("Index C asked %q", exact.asked)
	}

	// Lossless only: the MP3 goes, and the second try is from the cache.
	n := len(exact.asked)
	a, _ = s.Search(context.Background(), "Calvarrion Ascend", true)
	if len(a.Results) != 1 || a.Results[0].Title != "Calvarion - Ascend (1991) [FLAC]" || len(exact.asked) != n+0 {
		t.Errorf("lossless: %+v, Index C asked %q", a.Results, exact.asked[n:])
	}

	// Nothing near either: the answer as typed, without Loose.
	a, _ = s.Search(context.Background(), "Nothing Like It", false)
	if len(a.Results) != 0 || a.Loose != "" || a.Query != "Nothing Like It" {
		t.Errorf("nothing: %+v", a)
	}
}
