package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/tsirysndr/tinysonic/internal/users"
)

func TestSeededRandomLists(t *testing.T) {
	s := pagingFixture(t)
	for i := range 20 {
		if _, err := s.Pool.Exec(`INSERT INTO albums (id, title, artist, artist_id) VALUES (?1, ?1, 'Alpha', 'ar-1')`, fmt.Sprintf("al-x%02d", i)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Pool.Exec(`INSERT INTO songs (id, path, title, artist, artist_id, album, album_id, suffix, content_type, genre)
			VALUES (?1, ?1, ?1, 'Alpha', 'ar-1', 'x', ?2, 'mp3', 'audio/mpeg', 'Waltz')`, fmt.Sprintf("so-x%02d", i), fmt.Sprintf("al-x%02d", i)); err != nil {
			t.Fatal(err)
		}
	}
	all := func(endpoint, key, list, seed string, extra url.Values) string {
		t.Helper()
		var out []string
		for offset := 0; offset < 40; offset += 7 {
			q := url.Values{"size": {"7"}, "offset": {fmt.Sprint(offset)}, "seed": {seed}}
			for k, v := range extra {
				q[k] = v
			}
			out = append(out, ids(call(t, s, "GET", endpoint, q, nil).data[key].(map[string]any)[list])...)
		}
		return strings.Join(out, ",")
	}
	for _, c := range []struct {
		endpoint, key, list string
		extra               url.Values
		want                int
	}{
		{"getRandomSongs", "randomSongs", "song", nil, 25},
		{"getRandomSongs", "randomSongs", "song", url.Values{"genre": {"waltz"}}, 20},
		{"getAlbumList2", "albumList2", "album", url.Values{"type": {"random"}}, 23},
		{"getAlbumList", "albumList", "album", url.Values{"type": {"random"}, "musicFolderId": {"1"}}, 3},
	} {
		a, b, other := all(c.endpoint, c.key, c.list, "one", c.extra), all(c.endpoint, c.key, c.list, "one", c.extra), all(c.endpoint, c.key, c.list, "two", c.extra)
		list := strings.Split(a, ",")
		if a != b || c.want > 3 && a == other {
			t.Errorf("%s: %s then %s, other seed %s", c.endpoint, a, b, other)
		}
		sort.Strings(list)
		seen := map[string]bool{}
		for _, id := range list {
			seen[id] = true
		}
		if len(list) != c.want || len(seen) != c.want {
			t.Errorf("%s: %d entries, %d different, want %d", c.endpoint, len(list), len(seen), c.want)
		}
	}
	// Removing one keeps the order of the others.
	before := all("getRandomSongs", "randomSongs", "song", "one", nil)
	if _, err := s.Pool.Exec("DELETE FROM songs WHERE id = 'so-x05'"); err != nil {
		t.Fatal(err)
	}
	if got := all("getRandomSongs", "randomSongs", "song", "one", nil); got != strings.Trim(strings.ReplaceAll(","+before+",", ",so-x05,", ","), ",") {
		t.Errorf("after a removal: %s, was %s", got, before)
	}
	// Without a seed offset has no meaning, as before.
	if got := ids(call(t, s, "GET", "getRandomSongs", url.Values{"size": {"10"}, "offset": {"1000"}}, nil).data["randomSongs"].(map[string]any)["song"]); len(got) != 10 {
		t.Errorf("without a seed: %d songs", len(got))
	}
	if c := radioErrorCode(t, s, "getRandomSongs", url.Values{"seed": {strings.Repeat("x", 65)}}); c != 10 {
		t.Errorf("long seed: code %d", c)
	}
}

// A playlist holds a song once, and the answer names those not added (#289).
func TestPlaylistWithoutRepeats(t *testing.T) {
	s := pagingFixture(t)
	skippedOf := func(r resp) string { return strings.Join(strs(r.data["tinysonicSkippedSongs"]), ",") }
	r := call(t, s, "GET", "createPlaylist", url.Values{"name": {"P"}, "songId": {"so-1", "so-2", "so-1"}}, nil)
	pl := r.data["playlist"].(map[string]any)
	id := pl["id"].(string)
	if got := strings.Join(ids(pl["entry"]), ","); got != "so-1,so-2" || skippedOf(r) != "so-1" {
		t.Errorf("new: %s, skipped %s", got, skippedOf(r))
	}
	entries := func() string {
		t.Helper()
		return strings.Join(ids(call(t, s, "GET", "getPlaylist", url.Values{"id": {id}}, nil).data["playlist"].(map[string]any)["entry"]), ",")
	}
	step := func(what, endpoint string, q url.Values, want, skipped string) {
		t.Helper()
		q.Set("playlistId", id)
		if got := skippedOf(call(t, s, "GET", endpoint, q, nil)); got != skipped {
			t.Errorf("%s: skipped %q, want %q", what, got, skipped)
		}
		if got := entries(); got != want {
			t.Errorf("%s: %s, want %s", what, got, want)
		}
	}
	add := func(list ...string) url.Values { return url.Values{"songIdToAdd": list} }
	step("one is there", "updatePlaylist", add("so-3", "so-2", "so-4", "so-3"), "so-1,so-2,so-3,so-4", "so-2,so-3")
	step("the same again", "updatePlaylist", add("so-3", "so-4"), "so-1,so-2,so-3,so-4", "so-3,so-4")
	step("moved to the end", "updatePlaylist", url.Values{"songIndexToRemove": {"0"}, "songIdToAdd": {"so-1"}}, "so-2,so-3,so-4,so-1", "")
	step("index twice", "updatePlaylist", url.Values{"songIndexToRemove": {"0", "0"}}, "so-3,so-4,so-1", "")
	// An old playlist with a song twice keeps it when it is reordered.
	if _, err := s.Pool.Exec("INSERT INTO playlist_songs (playlist_id, position, song_id) VALUES (?, 9, 'so-3')", id); err != nil {
		t.Fatal(err)
	}
	step("reordered", "createPlaylist", url.Values{"songId": {"so-3", "so-3", "so-1", "so-3", "so-4"}}, "so-3,so-3,so-1,so-4", "so-3")

	// Two additions at the same time.
	var wg sync.WaitGroup
	key, err := users.CreateAPIKey(t.Context(), s.Pool, userIDOf(t, s, "admin"), "phone", 0)
	if err != nil {
		t.Fatal(err)
	}
	for range 8 {
		wg.Go(func() {
			// With a key: passwords sent at the same time are refused.
			req := httptest.NewRequest(http.MethodGet, "/rest/updatePlaylist?apiKey="+key+"&playlistId="+id+"&songIdToAdd=so-5", nil)
			rec := httptest.NewRecorder()
			s.routes().ServeHTTP(rec, req)
			if !strings.Contains(rec.Body.String(), `"status":"ok"`) {
				t.Error(rec.Body)
			}
		})
	}
	wg.Wait()
	if got := entries(); got != "so-3,so-3,so-1,so-4,so-5" {
		t.Errorf("added at the same time: %s", got)
	}
}

func strs(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, x := range list {
		out = append(out, x.(string))
	}
	return out
}
