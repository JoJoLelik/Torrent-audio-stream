package playlistimport

import (
	"archive/zip"
	"bytes"
	"errors"
	"testing"
)

func TestParsePlaylistsJSON(t *testing.T) {
	data := `{"playlists": [
	  {"name": "Road", "lastModifiedDate": "2026-01-02", "items": [
	    {"track": {"trackName": "Salt and Ash", "artistName": "Iron Lantern", "albumName": "The Lantern", "trackUri": "x:track:1"}, "episode": null, "localTrack": null, "addedDate": "2025-01-01"},
	    {"track": null, "episode": {"episodeName": "Ep 1"}, "localTrack": null, "addedDate": "2025-01-01"},
	    {"track": {"trackName": "Rain", "artistName": "Grey Harbor", "albumName": "Tides", "trackUri": "x:track:2"}, "episode": null, "localTrack": null, "addedDate": "2025-01-01"}
	  ], "description": null, "numberOfFollowers": 0},
	  {"name": "Empty", "items": []}
	]}`
	lists, err := Parse("Playlist1.json", []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(lists) != 1 || lists[0].Name != "Road" || lists[0].Kind != KindPlaylist || len(lists[0].Tracks) != 2 {
		t.Fatalf("lists: %+v", lists)
	}
	if got := lists[0].Tracks[1]; got != (Track{Artist: "Grey Harbor", Title: "Rain", Album: "Tides"}) {
		t.Errorf("track: %+v", got)
	}
}

func TestParseLibraryJSON(t *testing.T) {
	data := "\xEF\xBB\xBF" + `{"tracks": [{"artist": "Iron Lantern", "album": "The Lantern", "track": "Salt and Ash", "uri": "x:track:1"}],
	  "albums": [{"artist": "Iron Lantern", "album": "The Lantern", "uri": "x:album:1"}], "shows": [], "episodes": [], "bannedTracks": [], "artists": [], "bannedArtists": [], "other": []}`
	lists, err := Parse("YourLibrary.json", []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(lists) != 1 || lists[0].Name != LibraryName || lists[0].Kind != KindLibrary || len(lists[0].Tracks) != 1 || lists[0].Tracks[0].Title != "Salt and Ash" {
		t.Fatalf("lists: %+v", lists)
	}
}

const history = `[
  {"ts": "2026-01-02T14:06:57Z", "ms_played": 0, "master_metadata_track_name": "Skipped", "master_metadata_album_artist_name": "Grey Harbor", "master_metadata_album_album_name": "Tides", "episode_name": null},
  {"ts": "2026-01-02T14:07:57Z", "ms_played": 200000, "master_metadata_track_name": "Rain", "master_metadata_album_artist_name": "Grey Harbor", "master_metadata_album_album_name": "Tides", "episode_name": null},
  {"ts": "2026-01-02T14:08:57Z", "ms_played": 240000, "master_metadata_track_name": "Salt and Ash", "master_metadata_album_artist_name": "Iron Lantern", "master_metadata_album_album_name": "The Lantern", "episode_name": null},
  {"ts": "2026-01-02T14:09:57Z", "ms_played": 240000, "master_metadata_track_name": "Salt And Ash", "master_metadata_album_artist_name": "Iron Lantern", "master_metadata_album_album_name": null, "episode_name": null},
  {"ts": "2026-01-02T14:10:57Z", "ms_played": 240000, "master_metadata_track_name": null, "master_metadata_album_artist_name": null, "master_metadata_album_album_name": null, "episode_name": "A show"}
]`

func TestParseHistory(t *testing.T) {
	lists, err := Parse("Streaming_History_Audio_2026.json", []byte(history))
	if err != nil {
		t.Fatal(err)
	}
	if len(lists) != 1 || lists[0].Kind != KindHistory || lists[0].Name != HistoryName {
		t.Fatalf("lists: %+v", lists)
	}
	want := []Track{{Artist: "Iron Lantern", Title: "Salt and Ash", Album: "The Lantern", Plays: 2}, {Artist: "Grey Harbor", Title: "Rain", Album: "Tides", Plays: 1}}
	if got := lists[0].Tracks; len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("tracks: %+v", got)
	}
}

// The short history of the account data: camelCase names, no album.
func TestParseShortHistory(t *testing.T) {
	const short = `[ {
  "endTime" : "2026-01-02 14:06",
  "artistName" : "Grey Harbor",
  "trackName" : "Skipped",
  "msPlayed" : 1000
}, {
  "endTime" : "2026-01-02 14:07",
  "artistName" : "Grey Harbor",
  "trackName" : "Rain",
  "msPlayed" : 200000
}, {
  "endTime" : "2026-01-02 14:08",
  "artistName" : "Grey Harbor",
  "trackName" : "Rain",
  "msPlayed" : 210000
} ]`
	lists, err := Parse("StreamingHistory_music_0.json", []byte(short))
	if err != nil {
		t.Fatal(err)
	}
	want := Track{Artist: "Grey Harbor", Title: "Rain", Plays: 2}
	if len(lists) != 1 || lists[0].Kind != KindHistory || len(lists[0].Tracks) != 1 || lists[0].Tracks[0] != want {
		t.Fatalf("lists: %+v", lists)
	}
}

// A zip of an export: the history files add up into one list, the
// playlists stay apart, the rest is skipped.
func TestParseZip(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range map[string]string{
		"Export/Streaming_History_Audio_2025.json": history,
		"Export/Streaming_History_Audio_2026.json": history,
		"Export/Playlist1.json":                    `{"playlists": [{"name": "Road", "items": [{"track": {"trackName": "Rain", "artistName": "Grey Harbor", "albumName": "Tides"}}]}]}`,
		"Export/Userdata.json":                     `{"username": "someone", "email": "x@example.com"}`,
		"Export/ReadMeFirst.pdf":                   "%PDF-1.4 not a list",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	zw.Close()
	lists, err := Parse("my_data.zip", buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(lists) != 2 || lists[0].Name != "Road" || lists[1].Kind != KindHistory {
		t.Fatalf("lists: %+v", lists)
	}
	if h := lists[1].Tracks; len(h) != 2 || h[0].Plays != 4 || h[1].Plays != 2 {
		t.Errorf("history: %+v", h)
	}
}

func TestParseCSV(t *testing.T) {
	data := "Track URI,Track Name,Album Name,Artist Name(s),Release Date\n" +
		"x:track:1,Salt and Ash,The Lantern,\"Iron Lantern, Someone Else\",2014\n" +
		"x:track:2,Rain,Tides,Grey Harbor,2010\n"
	lists, err := Parse("exported_playlist.csv", []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(lists) != 1 || lists[0].Name != "exported_playlist" || lists[0].Kind != KindCSV || len(lists[0].Tracks) != 2 {
		t.Fatalf("lists: %+v", lists)
	}
	if got := lists[0].Tracks[0]; got != (Track{Artist: "Iron Lantern, Someone Else", Title: "Salt and Ash", Album: "The Lantern"}) {
		t.Errorf("track: %+v", got)
	}
	if _, err := Parse("table.csv", []byte("a,b\n1,2\n")); !errors.Is(err, ErrFormat) {
		t.Errorf("no title column: %v", err)
	}
}

func TestParseText(t *testing.T) {
	data := "\xEF\xBB\xBF# my list\nIron Lantern - Salt and Ash\nGrey Harbor — Rain\n\nRiver Song\tDownstream\nJust a title\n"
	lists, err := Parse("songs.txt", []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	want := []Track{{Artist: "Iron Lantern", Title: "Salt and Ash"}, {Artist: "Grey Harbor", Title: "Rain"}, {Artist: "River Song", Title: "Downstream"}, {Title: "Just a title"}}
	if got := lists[0].Tracks; len(got) != len(want) {
		t.Fatalf("tracks: %+v", got)
	} else {
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("track %d: %+v, want %+v", i, got[i], want[i])
			}
		}
	}
	m3u := "#EXTM3U\n#EXTINF:245,Iron Lantern - Salt and Ash\nMusic\\Iron Lantern\\01 - Salt and Ash.flac\n#EXTINF:-1,Grey Harbor - Rain\nhttp://127.0.0.1:8080/t/abc/1\n"
	lists, err = Parse("list.m3u8", []byte(m3u))
	if err != nil {
		t.Fatal(err)
	}
	if got := lists[0].Tracks; len(got) != 2 || got[0].Artist != "Iron Lantern" || got[1].Title != "Rain" {
		t.Errorf("m3u: %+v", got)
	}
	if _, err := Parse("x.bin", []byte{0, 1, 2, 3}); !errors.Is(err, ErrFormat) {
		t.Errorf("binary: %v", err)
	}
}

func TestKeys(t *testing.T) {
	for in, want := range map[string]string{
		"Salt & Ash (Live)": "saltashlive",
		"Ёлки, Иглы":        "елкииглы",
		"Σκοτάδι":           "skotadi",
		"Café del Mar":      "cafedelmar",
	} {
		if got := Key(in); got != want {
			t.Errorf("Key(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"Rain (Live)":              "Rain",
		"Rain - 2011 Remaster":     "Rain",
		"Rain – Remastered":        "Rain",
		"(Untitled)":               "(Untitled)",
		"Salt and Ash [feat. Who]": "Salt and Ash",
	} {
		if got := Base(in); got != want {
			t.Errorf("Base(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"Iron Lantern, Someone Else": "Iron Lantern",
		"Iron Lantern feat. Someone": "Iron Lantern",
		"Iron Lantern & Grey Harbor": "Iron Lantern",
		"Iron Lantern":               "Iron Lantern",
	} {
		if got := Artists(in)[0]; got != want {
			t.Errorf("Artists(%q) = %q, want %q", in, got, want)
		}
	}
}
