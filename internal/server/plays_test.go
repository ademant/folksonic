package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tsirysndr/tinysonic/internal/users"
)

// songBody returns getSong for id as the caller of key sees it.
func songBody(t *testing.T, s *State, key, id string) string {
	t.Helper()
	return getWith(t, s.routes(), "/rest/getSong.view?id="+id, key, true).Body.String()
}

// scrobble submits one play (or a now-playing report) and reports the status.
func scrobble(t *testing.T, s *State, key, query string) string {
	t.Helper()
	return getWith(t, s.routes(), "/rest/scrobble.view?"+query, key, true).Body.String()
}

// #136: each submission counts one play for the caller and the song.
func TestScrobbleCountsEachPlay(t *testing.T) {
	s, _, key := keyFixture(t)
	for i := 0; i < 2; i++ {
		// Distinct times: plays of one song in the same millisecond are one
		// play (the dedupe key), which made this test flaky.
		if body := scrobble(t, s, key, fmt.Sprintf("id=so-1&time=%d", 1000*(i+1))); !strings.Contains(body, `"status":"ok"`) {
			t.Fatalf("scrobble: %s", body)
		}
	}
	body := songBody(t, s, key, "so-1")
	if !strings.Contains(body, `"playCount":2`) {
		t.Fatalf("getSong after two plays: %s", body)
	}
	if !strings.Contains(body, `"played":"`) {
		t.Fatalf("getSong after plays has no played: %s", body)
	}
}

// A retried submission carries the same play time, so it counts once, also
// when the time is clamped (more than a year old or in the future, #185).
func TestScrobbleRetryWithSameTimeCountsOnce(t *testing.T) {
	s, _, key := keyFixture(t)
	for _, played := range []string{"1700000000000", fmt.Sprint(time.Now().Add(48 * time.Hour).UnixMilli())} {
		for i := 0; i < 3; i++ {
			scrobble(t, s, key, "id=so-1&time="+played)
		}
	}
	for i := 0; i < 3; i++ {
		scrobble(t, s, key, "id=so-2&time=1700000000000")
	}
	if body := songBody(t, s, key, "so-2"); !strings.Contains(body, `"playCount":1`) {
		t.Fatalf("retried play counted more than once: %s", body)
	}
	if body := songBody(t, s, key, "so-1"); !strings.Contains(body, `"playCount":2`) {
		t.Fatalf("retried plays (two distinct times) counted wrong: %s", body)
	}
}

// The played field is the time of the last play, in UTC.
func TestScrobbleSetsPlayedFromTime(t *testing.T) {
	s, _, key := keyFixture(t)
	played := time.Now().Add(-30 * 24 * time.Hour).Truncate(time.Second).UTC()
	scrobble(t, s, key, fmt.Sprintf("id=so-1&time=%d", played.UnixMilli()))
	if body := songBody(t, s, key, "so-1"); !strings.Contains(body, `"played":"`+played.Format(time.RFC3339)+`"`) {
		t.Fatalf("played: %s", body)
	}
}

// submission=false is now playing: accepted, not counted.
func TestNowPlayingIsNotCounted(t *testing.T) {
	s, _, key := keyFixture(t)
	if body := scrobble(t, s, key, "id=so-1&submission=false"); !strings.Contains(body, `"status":"ok"`) {
		t.Fatalf("now playing: %s", body)
	}
	body := songBody(t, s, key, "so-1")
	if !strings.Contains(body, `"playCount":0`) || strings.Contains(body, `"played"`) {
		t.Fatalf("now playing was counted: %s", body)
	}
}

// Counts belong to the user who played, not to the library.
func TestPlayCountsArePerUser(t *testing.T) {
	s, _, bobKey := keyFixture(t)
	workerKey, err := users.CreateAPIKey(context.Background(), s.Pool, userIDOf(t, s, "worker"), "desk", 0)
	if err != nil {
		t.Fatal(err)
	}
	scrobble(t, s, bobKey, "id=so-1&time=1000")
	scrobble(t, s, bobKey, "id=so-1&time=2000")
	if body := songBody(t, s, workerKey, "so-1"); !strings.Contains(body, `"playCount":0`) {
		t.Fatalf("worker sees bob's plays: %s", body)
	}
	if body := songBody(t, s, bobKey, "so-1"); !strings.Contains(body, `"playCount":2`) {
		t.Fatalf("bob's count: %s", body)
	}
}

// A batch with a song that left the library counts the others, so plays queued
// offline can be delivered; only unknown songs are refused (#280).
func TestScrobbleSkipsUnknownSongs(t *testing.T) {
	s, _, key := keyFixture(t)
	batch := "id=so-1&time=1000&id=so-missing&time=2000&id=so-2&time=3000"
	for range 2 { // the repeated batch counts nothing new
		if body := scrobble(t, s, key, batch); !strings.Contains(body, `"status":"ok"`) {
			t.Fatalf("batch: %s", body)
		}
	}
	for _, id := range []string{"so-1", "so-2"} {
		if got := songBody(t, s, key, id); !strings.Contains(got, `"playCount":1`) {
			t.Fatalf("%s after the batch: %s", id, got)
		}
	}
	if body := scrobble(t, s, key, "id=so-gone&id=so-missing"); !strings.Contains(body, `"code":70`) {
		t.Fatalf("only unknown songs: %s", body)
	}
	if n := historyRows(t, s, "1=1"); n != 2 {
		t.Fatalf("history rows = %d, want 2", n)
	}
}

func historyRows(t *testing.T, s *State, where string, args ...any) int {
	t.Helper()
	var n int
	if err := s.Pool.QueryRow("SELECT COUNT(*) FROM play_history WHERE "+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A play writes one history row with a copy of the song's tags and the details
// the client sent. Bad details are stored as unknown (#279).
func TestPlayHistoryRow(t *testing.T) {
	s, _, key := keyFixture(t)
	scrobble(t, s, key, "id=so-1&time=1000&id=so-2&time=2000&id=so-3&time=3000&c=phone"+
		"&tinysonicListened=61000&tinysonicListened=-5&tinysonicListened=999999999999&tinysonicSource=radio")
	for where, want := range map[string]int{
		"song_id = 'so-1' AND listened_ms = 61000 AND client = 'phone' AND title <> '' AND artist <> '' AND album <> ''": 1,
		"song_id = 'so-2' AND listened_ms IS NULL":     1,
		"song_id = 'so-3' AND listened_ms = 86400000":  1,
		"source = 'radio'":                             3,
		"sent_ms = 1000 AND played_ms > 1000000000000": 1, // clamped to a year ago (#185)
	} {
		if n := historyRows(t, s, where); n != want {
			t.Errorf("%s: %d rows, want %d", where, n, want)
		}
	}
	// One source per play, an unknown one, and a retry with another source.
	scrobble(t, s, key, "id=so-4&time=1&id=so-5&time=2&tinysonicSource=album&tinysonicSource=nonsense")
	scrobble(t, s, key, "id=so-4&time=1&tinysonicSource=search")
	if historyRows(t, s, "song_id = 'so-4' AND source = 'album'") != 1 || historyRows(t, s, "song_id = 'so-5' AND source IS NULL") != 1 ||
		historyRows(t, s, "song_id = 'so-4'") != 1 {
		t.Error("sources stored wrong, or a retry was counted")
	}
}

// The history stays when the song goes, and goes with the account.
func TestPlayHistoryLifetime(t *testing.T) {
	s, _, key := keyFixture(t)
	ctx := context.Background()
	scrobble(t, s, key, "id=so-1&time=1000")
	if _, err := s.Pool.Exec("DELETE FROM songs WHERE id = 'so-1'"); err != nil {
		t.Fatal(err)
	}
	if n := historyRows(t, s, "title <> ''"); n != 1 {
		t.Fatalf("history rows after the song is gone: %d", n)
	}
	if err := users.Delete(ctx, s.Pool, userIDOf(t, s, "bob")); err != nil {
		t.Fatal(err)
	}
	if n := historyRows(t, s, "1=1"); n != 0 {
		t.Fatalf("history rows after the account is gone: %d", n)
	}
}

// The skip rate compares skips and plays of the same 90 days, of one user.
func TestWindowPlaysIgnoreOldAndForeignPlays(t *testing.T) {
	s, _, _ := keyFixture(t)
	ctx, now := context.Background(), time.Now()
	bob, worker := userIDOf(t, s, "bob"), userIDOf(t, s, "worker")
	at := func(days int) play {
		ms := now.Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
		return play{songID: "so-1", sentMs: ms, playedMs: ms}
	}
	if err := repoRecordPlays(ctx, s.Pool, bob, []play{at(1), at(89), at(91), at(300)}); err != nil {
		t.Fatal(err)
	}
	if err := repoRecordPlays(ctx, s.Pool, worker, []play{at(2)}); err != nil {
		t.Fatal(err)
	}
	got, err := repoWindowPlayTotals(ctx, s.Pool, bob, []any{"so-1", "so-2"}, now.Add(-skipWindow).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if got["so-1"] != 2 || got["so-2"] != 0 {
		t.Fatalf("plays in the window: %v, want so-1: 2", got)
	}
}

// Without an id the request is malformed.
func TestScrobbleNeedsAnID(t *testing.T) {
	s, _, key := keyFixture(t)
	if body := scrobble(t, s, key, ""); !strings.Contains(body, `"code":10`) {
		t.Fatalf("no id: %s", body)
	}
}
