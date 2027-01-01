package server

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/tsirysndr/tinysonic/internal/users"
)

// smartFixture is pagingFixture with values for every field of a rule.
func smartFixture(t *testing.T) *State {
	t.Helper()
	s := pagingFixture(t)
	s.SongTags = []string{"DANCE"}
	if _, err := users.Create(t.Context(), s.Pool, "bob", "pw", users.RoleUser, users.StatusActive); err != nil {
		t.Fatal(err)
	}
	day := func(n int) int64 { return time.Now().Add(-time.Duration(n) * 24 * time.Hour).UnixMilli() }
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{"UPDATE songs SET title = 'T' || substr(id, 4), year = 2000 + substr(id, 4), duration_ms = 60000 * substr(id, 4), created_at = NULL", nil},
		{"UPDATE songs SET bpm = 150.4 WHERE id = 'so-1'", nil},
		{"UPDATE songs SET bpm = 170 WHERE id = 'so-2'", nil},
		{"UPDATE songs SET created_at = '2001-01-01T00:00:00Z' WHERE id = 'so-1'", nil},
		{"UPDATE songs SET created_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-2 days') WHERE id = 'so-2'", nil},
		{`UPDATE songs SET tags = '{"DANCE":["Waltz","Mazurka"]}' WHERE id = 'so-3'`, nil},
		{"DELETE FROM song_genres WHERE song_id IN ('so-4', 'so-5')", nil},
		{"INSERT INTO song_genres (song_id, position, genre) VALUES ('so-4', 0, '100% Folk'), ('so-4', 1, 'Dub')", nil},
		{"INSERT INTO song_artists (song_id, position, artist_id) VALUES ('so-1', 1, 'ar-2')", nil},
		{"INSERT INTO starred (user_id, id, starred_at) VALUES (1, 'so-1', ''), (2, 'so-2', '')", nil},
		{"INSERT INTO user_ratings (user_id, song_id, rating) VALUES (1, 'so-2', 4), (2, 'so-3', 5)", nil},
		{"INSERT INTO play_counts (user_id, song_id, play_count, last_played_ms) VALUES (1, 'so-1', 7, ?), (1, 'so-2', 2, ?), (2, 'so-3', 9, ?)", []any{day(5), day(50), day(1)}},
		{"INSERT INTO skip_events (user_id, song_id, skipped_ms) VALUES (1, 'so-4', ?), (1, 'so-5', ?)", []any{day(1), day(90)}},
	} {
		if _, err := s.Pool.Exec(q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	return s
}

func newSmart(t *testing.T, s *State, user, rules string) string {
	t.Helper()
	code, out := apiCall(t, s, user, "POST", "/api/smart-playlists", `{"name":"Smart","rules":`+rules+`}`)
	if code != http.StatusCreated {
		t.Fatalf("%s: %d %v", rules, code, out)
	}
	return out["id"].(string)
}

func smartEntries(t *testing.T, s *State, id string) string {
	t.Helper()
	pl := call(t, s, "GET", "getPlaylist", url.Values{"id": {id}}, nil).data["playlist"].(map[string]any)
	if pl["readonly"] != true {
		t.Errorf("not marked read-only: %v", pl)
	}
	return strings.ReplaceAll(strings.Join(ids(pl["entry"]), ""), "so-", "")
}

func TestSmartRules(t *testing.T) {
	s := smartFixture(t)
	for _, c := range []struct{ rule, want string }{
		{`{"field":"title","op":"is","value":"t3"}`, "3"},
		{`{"field":"title","op":"isNot","value":"T3"}`, "1245"},
		{`{"field":"title","op":"contains","value":"t"}`, "12345"},
		{`{"field":"artist","op":"is","value":"alpha"}`, "123"},
		{`{"field":"artist","op":"is","value":"Les Bravo"}`, "1"},
		{`{"field":"artist","op":"isNot","value":"Les Bravo"}`, "2345"},
		{`{"field":"artist","op":"contains","value":"bravo"}`, "1"},
		{`{"field":"album","op":"is","value":"two"}`, "3"},
		{`{"field":"genre","op":"is","value":"dub"}`, "4"},
		{`{"field":"genre","op":"isNot","value":"Folk"}`, "45"},
		{`{"field":"genre","op":"contains","value":"0% f"}`, "4"},
		{`{"field":"genre","op":"contains","value":"%f"}`, ""},
		{`{"field":"genre","op":"contains","value":"_"}`, ""},
		{`{"field":"genre","op":"is","value":"' OR 1=1 --"}`, ""},
		{`{"field":"tag","tag":"dance","op":"is","value":"mazurka"}`, "3"},
		{`{"field":"tag","tag":"DANCE","op":"isNot","value":"Mazurka"}`, "1245"},
		{`{"field":"year","op":"is","value":2003}`, "3"},
		{`{"field":"year","op":"atLeast","value":2004}`, "45"},
		{`{"field":"year","op":"atMost","value":2002}`, "12"},
		// A song without a BPM matches no rule on it.
		{`{"field":"bpm","op":"is","value":150}`, "1"},
		{`{"field":"bpm","op":"atLeast","value":1}`, "12"},
		{`{"field":"bpm","op":"atMost","value":160}`, "1"},
		{`{"field":"duration","op":"atLeast","value":240}`, "45"},
		{`{"field":"starred","op":"is","value":true}`, "1"},
		{`{"field":"starred","op":"is","value":false}`, "2345"},
		{`{"field":"rating","op":"atLeast","value":3}`, "2"},
		{`{"field":"rating","op":"atMost","value":5}`, "2"},
		{`{"field":"playCount","op":"is","value":0}`, "345"},
		{`{"field":"playCount","op":"atLeast","value":3}`, "1"},
		{`{"field":"lastPlayed","op":"within","value":30}`, "1"},
		{`{"field":"lastPlayed","op":"notWithin","value":30}`, "2345"},
		{`{"field":"lastSkipped","op":"within","value":30}`, "4"},
		{`{"field":"lastSkipped","op":"notWithin","value":30}`, "1235"},
		{`{"field":"added","op":"within","value":30}`, "2"},
		{`{"field":"added","op":"notWithin","value":30}`, "1"},
		{`{"field":"year","op":"atLeast","value":2002},{"field":"starred","op":"is","value":false},{"field":"playCount","op":"is","value":0}`, "345"},
	} {
		id := newSmart(t, s, "admin", `{"rules":[`+c.rule+`]}`)
		if got := smartEntries(t, s, id); got != c.want {
			t.Errorf("%s: %q, want %q", c.rule, got, c.want)
		}
		_, out := apiCall(t, s, "admin", "POST", "/api/smart-playlists/preview", `{"rules":{"rules":[`+c.rule+`]}}`)
		if out["songCount"] != float64(len(c.want)) {
			t.Errorf("%s: preview %v", c.rule, out)
		}
	}
	id := newSmart(t, s, "admin", `{"match":"any","rules":[{"field":"title","op":"is","value":"T5"},{"field":"year","op":"atMost","value":2001}]}`)
	if got := smartEntries(t, s, id); got != "15" {
		t.Errorf("any: %q", got)
	}
}

func TestSmartOrderAndLimit(t *testing.T) {
	s := smartFixture(t)
	const all = `"rules":[{"field":"year","op":"atLeast","value":1}]`
	for _, c := range []struct{ order, want string }{
		{`"order":"title"`, "12345"},
		{`"order":"year","descending":true`, "54321"},
		{`"order":"year","descending":true,"limit":2`, "54"},
		{`"order":"bpm"`, "12345"}, // without a value last
		{`"order":"bpm","descending":true`, "21345"},
		{`"order":"added","descending":true`, "21345"},
		{`"order":"playCount","descending":true`, "12345"},
		{`"order":"lastPlayed"`, "21345"},
	} {
		if got := smartEntries(t, s, newSmart(t, s, "admin", "{"+c.order+","+all+"}")); got != c.want {
			t.Errorf("%s: %s, want %s", c.order, got, c.want)
		}
	}
	// The random order is that of the day and of the playlist.
	id := newSmart(t, s, "admin", `{"order":"random",`+all+`}`)
	if a, b := smartEntries(t, s, id), smartEntries(t, s, id); a != b || len(a) != 5 {
		t.Errorf("random: %s, then %s", a, b)
	}
	sr, err := parseSmartRules([]byte(`{"order":"random",`+all+`}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	orders := map[string]bool{}
	for d := range 10 {
		ids, _, err := sr.selectSongs(t.Context(), s.Pool, 1, id, time.Now().AddDate(0, 0, d))
		if err != nil {
			t.Fatal(err)
		}
		orders[fmt.Sprint(ids)] = true
	}
	if len(orders) < 2 {
		t.Error("ten days have one order")
	}
}

func TestSmartRulesAreChecked(t *testing.T) {
	s := smartFixture(t)
	rule := func(r string) string { return `{"rules":[` + r + `]}` }
	many := strings.Repeat(`{"field":"year","op":"is","value":1},`, 51)
	for _, rules := range []string{
		`{"rules":[]}`, `{}`, `null`, `[]`, `"x"`,
		rule(`{"field":"path","op":"is","value":"x"}`),
		rule(`{"field":"s.path","op":"is","value":"x"}`),
		rule(`{"field":"title","op":"= '' OR 1=1 --","value":"x"}`),
		rule(`{"field":"title","op":"is","value":""}`),
		rule(`{"field":"title","op":"is","value":5}`),
		rule(`{"field":"title","op":"is"}`),
		rule(`{"field":"title","op":"is","value":"` + strings.Repeat("x", 201) + `"}`),
		rule(`{"field":"title","op":"atLeast","value":"x"}`),
		rule(`{"field":"title","tag":"DANCE","op":"is","value":"x"}`),
		rule(`{"field":"tag","op":"is","value":"x"}`),
		rule(`{"field":"tag","tag":"USE","op":"is","value":"x"}`),
		rule(`{"field":"tag","tag":"DANCE","op":"contains","value":"x"}`),
		rule(`{"field":"year","op":"is","value":"1 OR 1=1"}`),
		rule(`{"field":"year","op":"is","value":null}`),
		rule(`{"field":"year","op":"is","value":-1}`),
		rule(`{"field":"starred","op":"isNot","value":true}`),
		rule(`{"field":"starred","op":"is","value":null}`),
		rule(`{"field":"lastPlayed","op":"within","value":0}`),
		rule(`{"field":"year","op":"is","value":1,"sql":"x"}`),
		rule(strings.TrimSuffix(many, ",")),
		`{"order":"path",` + rule(`{"field":"year","op":"is","value":1}`)[1:],
		`{"match":"none",` + rule(`{"field":"year","op":"is","value":1}`)[1:],
		`{"limit":5001,` + rule(`{"field":"year","op":"is","value":1}`)[1:],
	} {
		if code, out := apiCall(t, s, "admin", "POST", "/api/smart-playlists", `{"name":"x","rules":`+rules+`}`); code != http.StatusBadRequest {
			t.Errorf("%.90s: %d %v", rules, code, out)
		}
	}
	if code, _ := apiCall(t, s, "admin", "POST", "/api/smart-playlists", `{"rules":`+rule(`{"field":"year","op":"is","value":1}`)+`}`); code != http.StatusBadRequest {
		t.Errorf("without a name: %d", code)
	}
	var n int
	if err := s.Pool.QueryRow("SELECT COUNT(*) FROM playlists").Scan(&n); err != nil || n != 0 {
		t.Errorf("%d playlists stored (%v)", n, err)
	}
}

func TestSmartPlaylistInApps(t *testing.T) {
	s := smartFixture(t)
	s.Progress = nil
	id := newSmart(t, s, "admin", `{"rules":[{"field":"lastPlayed","op":"notWithin","value":30},{"field":"year","op":"atMost","value":2003}]}`)
	plain := call(t, s, "GET", "createPlaylist", url.Values{"name": {"Plain"}, "songId": {"so-1"}}, nil).data["playlist"].(map[string]any)
	list := func() map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, p := range call(t, s, "GET", "getPlaylists", url.Values{}, nil).data["playlists"].(map[string]any)["playlist"].([]any) {
			pl := p.(map[string]any)
			out[pl["id"].(string)] = pl
		}
		return out
	}
	pls := list()
	if p := pls[id]; p["songCount"] != 2.0 || p["duration"] != 300.0 || p["readonly"] != true {
		t.Errorf("list: %v", p)
	}
	if p := pls[plain["id"].(string)]; p["songCount"] != 1.0 || p["readonly"] != nil {
		t.Errorf("plain: %v", p)
	}
	// A play takes the song out.
	if got := smartEntries(t, s, id); got != "23" {
		t.Fatalf("before the play: %s", got)
	}
	call(t, s, "GET", "scrobble", url.Values{"id": {"so-2"}}, nil)
	if got := smartEntries(t, s, id); got != "3" {
		t.Errorf("after the play: %s", got)
	}

	// Songs cannot be changed, the name can.
	for _, c := range []struct {
		endpoint string
		q        url.Values
	}{
		{"updatePlaylist", url.Values{"playlistId": {id}, "songIdToAdd": {"so-5"}, "name": {"No"}}},
		{"updatePlaylist", url.Values{"playlistId": {id}, "songIndexToRemove": {"0"}}},
		{"createPlaylist", url.Values{"playlistId": {id}, "songId": {"so-5"}, "name": {"No"}}},
	} {
		if code := radioErrorCode(t, s, c.endpoint, c.q); code != 50 {
			t.Errorf("%s %v: code %d", c.endpoint, c.q, code)
		}
	}
	call(t, s, "GET", "updatePlaylist", url.Values{"playlistId": {id}, "name": {"Renamed"}, "comment": {"c"}}, nil)
	if p := list()[id]; p["name"] != "Renamed" || p["comment"] != "c" || p["songCount"] != 1.0 {
		t.Errorf("after the changes: %v", p)
	}

	// New rules, and what the API says about them.
	code, out := apiCall(t, s, "admin", "PUT", "/api/smart-playlists/"+id, `{"rules":{"rules":[{"field":"title","op":"is","value":"T5"}]}}`)
	if code != http.StatusOK || out["songCount"] != 1.0 || out["name"] != "Renamed" || smartEntries(t, s, id) != "5" {
		t.Errorf("new rules: %d %v", code, out)
	}
	if code, out = apiCall(t, s, "admin", "GET", "/api/smart-playlists", ""); code != http.StatusOK || len(out["playlists"].([]any)) != 1 {
		t.Errorf("list of smart playlists: %d %v", code, out)
	}
	if code, _ = apiCall(t, s, "admin", "PUT", "/api/smart-playlists/"+plain["id"].(string), `{"rules":{"rules":[{"field":"title","op":"is","value":"T5"}]}}`); code != http.StatusNotFound {
		t.Errorf("a plain playlist became a smart one: %d", code)
	}

	// Another account sees nothing of it.
	for _, c := range [][2]string{{"GET", ""}, {"PUT", `{"rules":{"rules":[{"field":"title","op":"is","value":"T1"}]}}`}} {
		if code, out := apiCall(t, s, "bob", c[0], "/api/smart-playlists/"+id, c[1]); code != http.StatusNotFound {
			t.Errorf("bob, %s: %d %v", c[0], code, out)
		}
	}
	if code, _ := apiCall(t, s, "", "GET", "/api/smart-playlists", ""); code != http.StatusUnauthorized {
		t.Errorf("without a sign-in: %d", code)
	}
	// Stars are the owner's own.
	bobs := newSmart(t, s, "bob", `{"rules":[{"field":"starred","op":"is","value":true}]}`)
	if _, out := apiCall(t, s, "bob", "GET", "/api/smart-playlists/"+bobs, ""); out["songCount"] != 1.0 || out["duration"] != 120.0 {
		t.Errorf("bob's stars: %v", out)
	}

	// Rules that cannot be read any more are an error, not the whole library, and
	// do not hide the other playlists.
	tagged := newSmart(t, s, "admin", `{"rules":[{"field":"tag","tag":"DANCE","op":"isNot","value":"x"}]}`)
	s.SongTags = nil
	if code := radioErrorCode(t, s, "getPlaylist", url.Values{"id": {tagged}}); code != 0 {
		t.Errorf("unreadable rules: code %d", code)
	}
	if p := list(); len(p) != 3 || p[tagged]["songCount"] != 0.0 {
		t.Errorf("list with unreadable rules: %v", p)
	}
	if code, out := apiCall(t, s, "admin", "GET", "/api/smart-playlists/"+tagged, ""); code != http.StatusOK || out["error"] == nil || out["rules"] == nil {
		t.Errorf("unreadable rules over the API: %d %v", code, out)
	}
	call(t, s, "GET", "deletePlaylist", url.Values{"id": {id}}, nil)
	var n int
	if err := s.Pool.QueryRow("SELECT COUNT(*) FROM smart_playlists WHERE playlist_id = ?", id).Scan(&n); err != nil || n != 0 {
		t.Errorf("the rules of a deleted playlist are left (%v)", err)
	}
}
