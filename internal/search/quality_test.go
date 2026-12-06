package search

import (
	"slices"
	"strings"
	"testing"
)

func TestQualityOf(t *testing.T) {
	for _, c := range []struct {
		title string
		want  Quality
	}{
		{"Grey Harbor - The Long Way To Sea (1973) [24bit/192kHz] FLAC",
			Quality{Bits: 24, Rate: 192000}},
		{"Ironvale - Harvest of Lanterns (1984) [FLAC 24-96 Remastered 2015]",
			Quality{Bits: 24, Rate: 96000, Edition: []string{"Remaster"}}},
		{"(Progressive Rock) [CD] Grey Harbor - The Lighthouse - 1979, FLAC (image+.cue), lossless",
			Quality{Media: "CD", Layout: "image"}},
		{"(Folk) [LP] [24/96] Copper Kettle Band - Long Field Songs - 1984, FLAC (tracks), lossless",
			Quality{Bits: 24, Rate: 96000, Media: "Vinyl", Layout: "tracks"}},
		{"(Rock) [WEB] Paper Comets - Will Of The Tide - 2022, FLAC (tracks), 24 bit/44.1 kHz",
			Quality{Bits: 24, Rate: 44100, Media: "Web", Layout: "tracks"}},
		{"Orchard Lamps - Second Thoughts (1976) [Japan SHM-CD] EAC FLAC image+cue+log",
			Quality{Media: "CD", Edition: []string{"Japan", "SHM-CD"}, Log: true, Layout: "image"}},
		{"Velvet Tram - Seven Small Windows (MFSL Deluxe Edition) [SACD] DSD64",
			Quality{Media: "SACD", Edition: []string{"Deluxe", "MFSL"}}},
		{"Тихий Причал - Ясная погода (1990) [Винил, 24 бит / 96 кГц] FLAC",
			Quality{Bits: 24, Rate: 96000, Media: "Vinyl"}},
		{"Тихий Причал - Коллекция [8 СD] (1983-1991) FLAC, образ + лог",
			Quality{Media: "CD", Log: true, Layout: "image"}},
		{"Paper Comets - Glass Engine REDUX [TR24][OF] 2017",
			Quality{Bits: 24, Layout: "tracks"}},
		{"Grey Harbor - Greatest Hits 96kHz/24bit Box Set", Quality{Bits: 24, Rate: 96000, Edition: []string{"Box Set"}}},
		{"Grey Harbor The Long Way To Sea LP [24.96] FLAC-1973", Quality{Bits: 24, Rate: 96000, Media: "Vinyl"}},
		{"Grey Harbor - The Long Way to Sea - Original 1973 Mix 48/24", Quality{Bits: 24, Rate: 48000}},
		{"Vexmoor - Let's Run [Mp3 320 kbps]", Quality{}},
		// Not a resolution: years and a catalogue number.
		{"Some Band - Album (2016/2018) [CAT-24/1996]", Quality{}},
	} {
		got := qualityOf(c.title)
		if got.Bits != c.want.Bits || got.Rate != c.want.Rate || got.Media != c.want.Media || got.Log != c.want.Log ||
			got.Layout != c.want.Layout || !slices.Equal(got.Edition, c.want.Edition) {
			t.Errorf("%q:\n got %+v\nwant %+v", c.title, got, c.want)
		}
	}
}

func TestDescribeHiResFromResolution(t *testing.T) {
	r := Result{Title: "Paper Comets - Drifters (2015) FLAC 24 bit/96 kHz"}
	describe(&r)
	if !r.HiRes || !r.Lossless || r.Bits != 24 || r.Rate != 96000 {
		t.Errorf("%+v", r)
	}
	r = Result{Title: "Paper Comets - Drifters (2015) FLAC 16/44"}
	describe(&r)
	if r.HiRes || r.Bits != 16 || r.Rate != 44100 {
		t.Errorf("%+v", r)
	}
}

func TestOrderPrefer(t *testing.T) {
	var rs []Result
	for i, c := range []struct {
		title string
		seeds int
	}{
		{"Album (1990) MP3 320", 90},
		{"Album (1990) FLAC 24/96", 5},
		{"Album (1990) FLAC 16/44 EAC log", 7},
		{"Album (1990) FLAC", 30},
		{"Other (1985) FLAC 24/96", 1},
	} {
		rs = append(rs, Result{Title: c.title, Seeders: c.seeds, InfoHash: strings.Repeat(string(rune('a'+i)), 40)})
	}
	rs = merge(rs, func(string) bool { return true })
	titles := func(rs []Result) string {
		var ts []string
		for _, r := range rs {
			ts = append(ts, r.Title)
		}
		return strings.Join(ts, " | ")
	}
	for _, c := range []struct {
		p    Prefer
		want string
	}{
		{PreferAny, "Other (1985) FLAC 24/96 | Album (1990) MP3 320 | Album (1990) FLAC | Album (1990) FLAC 16/44 EAC log | Album (1990) FLAC 24/96"},
		{PreferHiRes, "Other (1985) FLAC 24/96 | Album (1990) FLAC 24/96 | Album (1990) FLAC 16/44 EAC log | Album (1990) FLAC | Album (1990) MP3 320"},
		{PreferCD, "Other (1985) FLAC 24/96 | Album (1990) FLAC 16/44 EAC log | Album (1990) FLAC | Album (1990) FLAC 24/96 | Album (1990) MP3 320"},
	} {
		if got := titles(Order(rs, c.p)); got != c.want {
			t.Errorf("%q:\n got %s\nwant %s", c.p, got, c.want)
		}
	}
	// The cached results stay as they were.
	if got := titles(rs); !strings.HasPrefix(got, "Other (1985) FLAC 24/96 | Album (1990) MP3 320") {
		t.Errorf("Order changed its input: %s", got)
	}
}
