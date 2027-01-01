package server

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"testing"
)

// so-4 by Charlie has a second artist, Les Bravo, who has no album, and a second
// genre (#263, #265).
func multiValueFixture(t *testing.T) *State {
	t.Helper()
	s := pagingFixture(t)
	for _, q := range []string{
		"INSERT INTO song_artists (song_id, position, artist_id) VALUES ('so-4', 1, 'ar-2')",
		"INSERT INTO song_genres (song_id, position, genre) VALUES ('so-4', 1, 'Waltz')",
	} {
		if _, err := s.Pool.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestSeveralArtistsAndGenresAreAnswered(t *testing.T) {
	s := multiValueFixture(t)
	get := func(endpoint, key string, q url.Values) map[string]any {
		t.Helper()
		return call(t, s, "GET", endpoint, q, nil).data[key].(map[string]any)
	}
	// fields of an object as one line, refs by id or name
	show := func(o map[string]any, keys ...string) string {
		var out []string
		for _, k := range keys {
			if list, ok := o[k].([]any); ok {
				var vals []string
				for _, v := range list {
					m := v.(map[string]any)
					if m["id"] != nil {
						vals = append(vals, fmt.Sprintf("%v=%v", m["id"], m["name"]))
					} else {
						vals = append(vals, fmt.Sprint(m["name"]))
					}
				}
				out = append(out, strings.Join(vals, "+"))
			} else {
				out = append(out, fmt.Sprint(o[k]))
			}
		}
		return strings.Join(out, "|")
	}
	song := get("getSong", "song", url.Values{"id": {"so-4"}})
	if got := show(song, "artist", "artistId", "displayArtist", "artists", "displayAlbumArtist", "albumArtists", "genre", "genres"); got !=
		"Charlie|ar-3|Charlie, Les Bravo|ar-3=Charlie+ar-2=Les Bravo|Charlie|ar-3=Charlie|Folk|Folk+Waltz" {
		t.Errorf("song: %s", got)
	}
	album := get("getAlbum", "album", url.Values{"id": {"al-3"}})
	if got := show(album, "artist", "displayArtist", "artists", "genres"); got != "Charlie|Charlie|ar-3=Charlie|Folk+Waltz" {
		t.Errorf("album: %s", got)
	}
	// The name as tagged is shown when it is not just the first artist.
	if _, err := s.Pool.Exec("UPDATE songs SET artist = 'Charlie feat. Bravo' WHERE id = 'so-4'"); err != nil {
		t.Fatal(err)
	}
	if got := show(get("getSong", "song", url.Values{"id": {"so-4"}}), "displayArtist"); got != "Charlie feat. Bravo" {
		t.Errorf("displayArtist: %s", got)
	}

	// Found under both genres, and counted in both.
	for genre, want := range map[string]string{"waltz": "so-4", "Folk": "so-1,so-2,so-3,so-4,so-5"} {
		r := call(t, s, "GET", "getSongsByGenre", url.Values{"genre": {genre}, "count": {"50"}}, nil)
		found := ids(r.data["songsByGenre"].(map[string]any)["song"])
		sort.Strings(found)
		if got := strings.Join(found, ","); got != want || r.header.Get(hdrTotal) != fmt.Sprint(len(strings.Split(want, ","))) {
			t.Errorf("%s: %s, total %s", genre, got, r.header.Get(hdrTotal))
		}
	}
	var genres []string
	for _, g := range get("getGenres", "genres", url.Values{})["genre"].([]any) {
		m := g.(map[string]any)
		genres = append(genres, fmt.Sprintf("%v %v %v", m["value"], m["songCount"], m["albumCount"]))
	}
	if got := strings.Join(genres, ", "); got != "Folk 5 3, Waltz 1 1" {
		t.Errorf("genres: %s", got)
	}
	if got := ids(get("getAlbumList2", "albumList2", url.Values{"type": {"byGenre"}, "genre": {"Waltz"}})["album"]); strings.Join(got, ",") != "al-3" {
		t.Errorf("byGenre: %v", got)
	}
	if got := ids(get("getRandomSongs", "randomSongs", url.Values{"genre": {"Waltz"}})["song"]); strings.Join(got, ",") != "so-4" {
		t.Errorf("getRandomSongs: %v", got)
	}
}

// An artist without an album of their own shows the albums they appear on, one
// with an album only that.
func TestArtistAppearsOn(t *testing.T) {
	s := multiValueFixture(t)
	albums := func(id string) string {
		t.Helper()
		a := call(t, s, "GET", "getArtist", url.Values{"id": {id}}, nil).data["artist"].(map[string]any)
		got := ids(a["album"])
		if a["albumCount"] != float64(len(got)) {
			t.Errorf("%s: albumCount %v, albums %v", id, a["albumCount"], got)
		}
		counts, err := repoAlbumCountsByArtist(t.Context(), s.Pool, []string{id}, nil)
		if err != nil || counts[id] != int64(len(got)) {
			t.Errorf("%s: count %d %v, albums %v", id, counts[id], err, got)
		}
		return strings.Join(got, ",")
	}
	if got := albums("ar-2"); got != "al-3" {
		t.Errorf("only on others' albums: %s", got)
	}
	if _, err := s.Pool.Exec("INSERT INTO song_artists (song_id, position, artist_id) VALUES ('so-1', 1, 'ar-3')"); err != nil {
		t.Fatal(err)
	}
	if got := albums("ar-3"); got != "al-3" {
		t.Errorf("with an album of their own: %s", got)
	}
}
