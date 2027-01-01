package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsirysndr/tinysonic/internal/analysis"
	"github.com/tsirysndr/tinysonic/internal/scanner"
	"github.com/tsirysndr/tinysonic/internal/users"
)

// A librarian merges so-2 into so-1. It is gone everywhere, but what a client sends
// for the old ID counts for the kept song (#288).
func TestMergeDuplicates(t *testing.T) {
	s := pagingFixture(t)
	s.Progress, s.CoversDir = &scanner.Progress{}, t.TempDir()
	s.MusicDirs = []string{t.TempDir()}
	s.Progress.SetSongChanged(s.evictSong) // as Start does
	for i := 1; i <= 5; i++ {
		p := filepath.Join(s.MusicDirs[0], fmt.Sprintf("%d.mp3", i))
		if err := os.WriteFile(p, []byte(fmt.Sprintf("ID3\x03\x00\x00\x00\x00\x00\x00file %d", i)), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Pool.Exec("UPDATE songs SET path = ?, music_hash = CASE WHEN id = 'so-5' THEN 'y' ELSE 'x' END WHERE id = ?", p, fmt.Sprintf("so-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := users.Create(t.Context(), s.Pool, "bob", "pw", users.RoleUser, users.StatusActive); err != nil {
		t.Fatal(err)
	}
	s.dups.computedAt = "x"
	s.dups.groups = []analysis.DuplicateGroup{{SongIDs: []string{"so-1", "so-2"}, Similarity: 1}, {SongIDs: []string{"so-4", "so-5"}, Similarity: 0.9}}

	time.Sleep(5 * time.Millisecond) // the database is new, and the feed starts there
	since := fmt.Sprint(time.Now().UnixMilli())

	// What helps to choose.
	_, out := apiCall(t, s, "admin", "GET", "/api/duplicates?include=songs", "")
	groups := out["groups"].([]any)
	first, second := groups[0].(map[string]any), groups[1].(map[string]any)
	if first["sameAudio"] != true || second["sameAudio"] != false || first["songs"].([]any)[1].(map[string]any)["path"] != filepath.Join(s.MusicDirs[0], "2.mp3") {
		t.Errorf("groups: %v", groups)
	}
	if _, out = apiCall(t, s, "bob", "GET", "/api/duplicates", ""); strings.Contains(fmt.Sprint(out), "songs:") {
		t.Errorf("details without being asked for: %v", out)
	}

	// The link is signed for the old ID.
	token, err := users.CreateSession(t.Context(), s.Pool, userIDOf(t, s, "admin"), "")
	if err != nil {
		t.Fatal(err)
	}
	link := mintStreamURL(t, s, token, "so-2")

	merge := func(user, body string) (int, map[string]any) {
		t.Helper()
		return apiCall(t, s, user, "POST", "/api/duplicates/merge", body)
	}
	for _, c := range []struct {
		user, body string
		want       int
	}{
		{"", `{"keep":"so-1","merge":["so-2"]}`, http.StatusUnauthorized},
		{"bob", `{"keep":"so-1","merge":["so-2"]}`, http.StatusForbidden},
		{"admin", `{"keep":"so-1","merge":["so-1","so-2"]}`, http.StatusBadRequest},
		{"admin", `{"keep":"so-1","merge":[]}`, http.StatusBadRequest},
		{"admin", `{"keep":"so-1","merge":["so-9"]}`, http.StatusNotFound},
		{"admin", `{"keep":"so-1","merge":["so-2"],"dryRun":true}`, http.StatusOK},
	} {
		if code, out := merge(c.user, c.body); code != c.want {
			t.Errorf("%q %s: %d %v", c.user, c.body, code, out)
		}
	}
	if got := ids(call(t, s, "GET", "getAlbum", url.Values{"id": {"al-1"}}, nil).data["album"].(map[string]any)["song"]); len(got) != 2 {
		t.Fatalf("songs before: %v", got)
	}
	code, out := merge("admin", `{"keep":"so-1","merge":["so-2","so-3"]}`)
	if code != http.StatusOK || len(out["result"].(map[string]any)["merged"].([]any)) != 2 {
		t.Fatalf("merge: %d %v", code, out)
	}

	for _, c := range []struct {
		endpoint string
		q        url.Values
	}{
		{"getAlbum", url.Values{"id": {"al-1"}}},
		{"getArtist", url.Values{"id": {"ar-1"}}},
		{"search3", url.Values{"query": {"same"}}},
		{"search3", url.Values{"query": {`""`}}},
		{"getRandomSongs", url.Values{"size": {"100"}}},
		{"getSongsByGenre", url.Values{"genre": {"Folk"}}},
		{"getAlbumList2", url.Values{"type": {"newest"}}},
		{"startRadio", url.Values{"type": {"random"}, "count": {"50"}}},
	} {
		body := call(t, s, "GET", c.endpoint, c.q, nil).body
		for _, gone := range []string{`"so-2"`, `"so-3"`, `"al-2"`} {
			if strings.Contains(body, gone) {
				t.Errorf("%s shows %s: %s", c.endpoint, gone, body)
			}
		}
	}
	if _, out = apiCall(t, s, "admin", "GET", "/api/duplicates", ""); len(out["groups"].([]any)) != 1 {
		t.Errorf("duplicates: %v", out)
	}
	time.Sleep(time.Duration(changeSettleMs+50) * time.Millisecond)
	feed := call(t, s, "GET", "getLibraryChanges", url.Values{"since": {since}}, nil).body
	if i := strings.Index(feed, `"deleted"`); i < 0 || !strings.Contains(feed, `"id":"so-2"`) {
		t.Errorf("change feed: %s", feed)
	}

	// The old ID.
	if got := call(t, s, "GET", "getSong", url.Values{"id": {"so-2"}}, nil).data["song"].(map[string]any)["id"]; got != "so-1" {
		t.Errorf("getSong: %v", got)
	}
	call(t, s, "GET", "star", url.Values{"id": {"so-2"}}, nil)
	call(t, s, "GET", "setRating", url.Values{"id": {"so-3"}, "rating": {"4"}}, nil)
	call(t, s, "GET", "scrobble", url.Values{"id": {"so-2", "so-3"}, "time": {"1700000000000", "1700000001000"}}, nil)
	pl := call(t, s, "GET", "createPlaylist", url.Values{"name": {"P"}, "songId": {"so-2", "so-4", "so-1"}}, nil)
	if got := strings.Join(ids(pl.data["playlist"].(map[string]any)["entry"]), ","); got != "so-1,so-4" {
		t.Errorf("playlist: %s", got)
	}
	song := call(t, s, "GET", "getSong", url.Values{"id": {"so-1"}}, nil).data["song"].(map[string]any)
	starred := ids(call(t, s, "GET", "getStarred2", url.Values{}, nil).data["starred2"].(map[string]any)["song"])
	if fmt.Sprint(starred) != "[so-1]" || song["userRating"] != 4.0 || song["playCount"] != 2.0 {
		t.Errorf("starred are %v; the kept song has %v, %v", starred, song["userRating"], song["playCount"])
	}
	for _, target := range []string{"/rest/stream?u=admin&p=s3cret&id=so-3", "/rest/stream.view?" + link.RawQuery} {
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK || !strings.HasSuffix(rec.Body.String(), "file 1") {
			t.Errorf("%s: %d %q", target, rec.Code, rec.Body)
		}
	}

	// The hidden ones, and showing one again.
	for _, user := range []string{"", "bob"} {
		for _, c := range [][3]string{{"GET", "/api/duplicates/hidden", ""}, {"POST", "/api/duplicates/show", `{"id":"so-2"}`}} {
			if code, _ := apiCall(t, s, user, c[0], c[1], c[2]); code != http.StatusUnauthorized && code != http.StatusForbidden {
				t.Errorf("%q %s: %d", user, c[1], code)
			}
		}
	}
	if _, out = apiCall(t, s, "admin", "GET", "/api/duplicates/hidden", ""); len(out["songs"].([]any)) != 2 || out["songs"].([]any)[0].(map[string]any)["keptId"] != "so-1" {
		t.Errorf("hidden: %v", out)
	}
	if code, out = apiCall(t, s, "admin", "POST", "/api/duplicates/show", `{"id":"so-2"}`); code != http.StatusOK {
		t.Fatalf("show: %d %v", code, out)
	}
	song = call(t, s, "GET", "getSong", url.Values{"id": {"so-2"}}, nil).data["song"].(map[string]any)
	if song["id"] != "so-2" || song["playCount"] != 0.0 || song["userRating"] != nil {
		t.Errorf("shown again: %v", song)
	}
	if code, _ = apiCall(t, s, "admin", "POST", "/api/duplicates/show", `{"id":"so-2"}`); code != http.StatusNotFound {
		t.Errorf("show twice: %d", code)
	}
	if err := os.Remove(filepath.Join(s.MusicDirs[0], "3.mp3")); err != nil {
		t.Fatal(err)
	}
	if code, _ = apiCall(t, s, "admin", "POST", "/api/duplicates/show", `{"id":"so-3"}`); code != http.StatusConflict {
		t.Errorf("show without a file: %d", code)
	}
}
