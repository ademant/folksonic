package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// radioStart opens a radio through startRadio and returns its id.
func radioStart(t *testing.T, s *State, q url.Values) string {
	t.Helper()
	r := call(t, s, http.MethodGet, "startRadio", q, nil)
	return r.data["radio"].(map[string]any)["id"].(string)
}

// radioNextIDs asks a radio for count songs and returns their ids.
func radioNextIDs(t *testing.T, s *State, id, count string) []string {
	t.Helper()
	r := call(t, s, http.MethodGet, "getRadioSongs", url.Values{"id": {id}, "count": {count}}, nil)
	return ids(r.data["radioSongs"].(map[string]any)["song"])
}

// radioErrorCode is the Subsonic error code of a radio call that must fail.
func radioErrorCode(t *testing.T, s *State, endpoint string, q url.Values) int {
	t.Helper()
	q.Set("u", "admin")
	q.Set("p", "s3cret")
	req := httptest.NewRequest(http.MethodGet, "/rest/"+endpoint+"?"+q.Encode(), nil)
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	return errorCode(t, rec.Body.String())
}

func TestRadioRejectsBadRequests(t *testing.T) {
	s := pagingFixture(t)
	if c := radioErrorCode(t, s, "startRadio", url.Values{"type": {"jukebox"}}); c != 10 {
		t.Errorf("unknown type: code %d, want 10", c)
	}
	if c := radioErrorCode(t, s, "startRadio", url.Values{"type": {"similarTempo"}}); c != 10 {
		t.Errorf("similarTempo without id: code %d, want 10", c)
	}
	if c := radioErrorCode(t, s, "startRadio", url.Values{"type": {"similarTempo"}, "id": {"so-1"}}); c != 10 {
		t.Errorf("seed without tempo: code %d, want 10", c)
	}
	if c := radioErrorCode(t, s, "startRadio", url.Values{"type": {"tag"}, "tag": {"DANCE"}, "value": {"x"}}); c != 10 {
		t.Errorf("tag not in song_tags: code %d, want 10", c)
	}
	if c := radioErrorCode(t, s, "getRadioSongs", url.Values{"id": {"nope"}}); c != 70 {
		t.Errorf("unknown radio: code %d, want 70", c)
	}
}

// The pool is used up before any song repeats; then it starts again.
func TestRadioRandomNoRepeatsUntilPoolUsed(t *testing.T) {
	s := pagingFixture(t)
	id := radioStart(t, s, url.Values{"type": {"random"}})
	seen := map[string]bool{}
	// The third batch holds the fifth song and the first of the next round (#291).
	for _, count := range []string{"2", "2", "1"} {
		for _, sid := range radioNextIDs(t, s, id, count) {
			if seen[sid] {
				t.Fatalf("song %s repeated before the pool was used up", sid)
			}
			seen[sid] = true
		}
	}
	if len(seen) != 5 {
		t.Fatalf("got %d distinct songs, want all 5", len(seen))
	}
	if again := radioNextIDs(t, s, id, "2"); len(again) != 2 {
		t.Fatalf("after the pool restarts got %d songs, want 2", len(again))
	}
}

func TestRadioStarredPoolIncludesAlbumSongs(t *testing.T) {
	s := pagingFixture(t)
	if _, err := s.Pool.Exec(`INSERT INTO starred (user_id, id, starred_at) VALUES (?, 'al-3', '2026-01-01T00:00:00Z')`,
		userIDOf(t, s, "admin")); err != nil {
		t.Fatal(err)
	}
	got := radioNextIDs(t, s, radioStart(t, s, url.Values{"type": {"starred"}}), "10")
	if len(got) != 2 || !(contains(got, "so-4") && contains(got, "so-5")) {
		t.Fatalf("starred album radio = %v, want so-4 and so-5", got)
	}
}

func TestRadioTagPoolMatchesValueIgnoringCase(t *testing.T) {
	s := pagingFixture(t)
	s.SongTags = []string{"DANCE"}
	if _, err := s.Pool.Exec(`UPDATE songs SET tags = '{"DANCE":["Waltz"]}' WHERE id = 'so-5'`); err != nil {
		t.Fatal(err)
	}
	id := radioStart(t, s, url.Values{"type": {"tag"}, "tag": {"dance"}, "value": {"WALTZ"}})
	if got := radioNextIDs(t, s, id, "10"); len(got) != 1 || got[0] != "so-5" {
		t.Fatalf("tag radio = %v, want [so-5]", got)
	}
}

func TestRadioSimilarTempoUsesTheSeedWindow(t *testing.T) {
	s := pagingFixture(t)
	for _, q := range []string{
		`UPDATE songs SET bpm = 120 WHERE id = 'so-1'`,
		`UPDATE songs SET bpm = 121 WHERE id = 'so-2'`,
		`UPDATE songs SET bpm = 200 WHERE id = 'so-3'`,
	} {
		if _, err := s.Pool.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	id := radioStart(t, s, url.Values{"type": {"similarTempo"}, "id": {"so-1"}})
	got := radioNextIDs(t, s, id, "10")
	if len(got) != 1 || got[0] != "so-2" {
		t.Fatalf("similarTempo radio = %v, want [so-2]", got)
	}
}

// lessPlayed orders the least played songs first, and a song never played first of all.
func TestRadioLessPlayedOrdersLeastPlayedFirst(t *testing.T) {
	s := pagingFixture(t)
	admin := userIDOf(t, s, "admin")
	for _, q := range []string{
		`INSERT INTO play_counts (user_id, song_id, play_count, last_played_ms) VALUES
			(?, 'so-1', 5, 1000), (?, 'so-2', 1, 1000), (?, 'so-3', 2, 1000), (?, 'so-4', 1, 5000)`,
	} {
		if _, err := s.Pool.Exec(q, admin, admin, admin, admin); err != nil {
			t.Fatal(err)
		}
	}
	sess := &radioSession{userID: admin, kind: radioLessPlayed, seen: map[string]struct{}{}}
	songs, err := s.radioCandidates(context.Background(), sess, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(songs) != 5 || songs[0].ID != "so-5" || songs[1].ID != "so-2" {
		t.Fatalf("order = %v, want so-5 then so-2 first", songs)
	}
}

// A song with many recent skips is drawn seldom; one without skips is drawn often.
func TestRadioSkippedSongIsDrawnSeldom(t *testing.T) {
	s := pagingFixture(t)
	admin := userIDOf(t, s, "admin")
	now := time.Now()
	for i := range 10 {
		if err := repoRecordSkip(context.Background(), s.Pool, admin, "so-1", now.Add(-time.Duration(i+2)*time.Hour).UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	candidates, err := s.radioCandidates(context.Background(), &radioSession{userID: admin, kind: radioRandom, seen: map[string]struct{}{}}, now)
	if err != nil {
		t.Fatal(err)
	}
	picks := map[string]int{}
	for range 400 {
		one, err := s.radioPick(context.Background(), &radioSession{userID: admin}, candidates, 1, now)
		if err != nil {
			t.Fatal(err)
		}
		picks[one[0].ID]++
	}
	if picks["so-1"]*3 >= picks["so-2"]+picks["so-3"]+picks["so-4"]+picks["so-5"] {
		t.Fatalf("skipped song drawn too often: %v", picks)
	}
}

func TestRadioExpiresAndBelongsToItsCaller(t *testing.T) {
	s := pagingFixture(t)
	id := radioStart(t, s, url.Values{"type": {"random"}})
	if s.radios.get(id, userIDOf(t, s, "admin")+999, time.Now()) != nil {
		t.Fatal("another user got the radio")
	}
	s.radios.mu.Lock()
	s.radios.sessions[id].used = time.Now().Add(-radioIdle - time.Minute)
	s.radios.mu.Unlock()
	if c := radioErrorCode(t, s, "getRadioSongs", url.Values{"id": {id}}); c != 70 {
		t.Fatalf("expired radio: code %d, want 70", c)
	}
}

func TestRadioCapsSessionsPerUser(t *testing.T) {
	s := pagingFixture(t)
	first := radioStart(t, s, url.Values{"type": {"random"}})
	var last string
	for range radioPerUser {
		last = radioStart(t, s, url.Values{"type": {"random"}})
	}
	if s.radios.get(first, userIDOf(t, s, "admin"), time.Now()) != nil {
		t.Fatal("the oldest radio is still open after the cap")
	}
	if s.radios.get(last, userIDOf(t, s, "admin"), time.Now()) == nil {
		t.Fatal("the newest radio was dropped")
	}
}

func TestRadioGenreFilterNarrowsThePool(t *testing.T) {
	s := pagingFixture(t)
	id := radioStart(t, s, url.Values{"type": {"random"}, "genre": {"Rock"}})
	if got := radioNextIDs(t, s, id, "10"); len(got) != 0 {
		t.Fatalf("Rock radio = %v, want empty", got)
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
