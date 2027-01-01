package server

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

// skip reports one skip of id through tinysonicSkip and returns the body.
func skip(t *testing.T, s *State, key, query string) string {
	t.Helper()
	return getWith(t, s.routes(), "/rest/tinysonicSkip.view?"+query, key, true).Body.String()
}

// A song without skips keeps its weight; more skips lower it; the floor holds.
func TestSkipWeight(t *testing.T) {
	for _, c := range []struct {
		name         string
		skips, plays int64
		want         float64
	}{
		{"no skips", 0, 50, 1},
		{"no skips and no plays", 0, 0, 1},
		{"half skipped", 5, 5, 0.5},
		{"one in four", 2, 6, 0.75},
		{"only skips", 10, 0, 0.1},
		{"floor holds", 100, 1, 0.1},
	} {
		if got := skipWeight(c.skips, c.plays); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: skipWeight(%d, %d) = %v, want %v", c.name, c.skips, c.plays, got, c.want)
		}
	}
}

// A skip changes no play count and no scrobble; songs carry the caller's total.
func TestSkipIsNotAPlay(t *testing.T) {
	s, _, key := keyFixture(t)
	if body := skip(t, s, key, "id=so-1"); !strings.Contains(body, `"status":"ok"`) {
		t.Fatalf("tinysonicSkip: %s", body)
	}
	body := songBody(t, s, key, "so-1")
	if !strings.Contains(body, `"tinysonicSkipCount":1`) {
		t.Fatalf("getSong after a skip: %s", body)
	}
	if strings.Contains(body, `"played"`) || strings.Contains(body, `"playCount":1`) {
		t.Fatalf("a skip counted as a play: %s", body)
	}
}

// Each skip counts. A retried report with the same time counts once; a
// missing or future time means now.
func TestSkipCountsEachReportOnce(t *testing.T) {
	s, _, key := keyFixture(t)
	skip(t, s, key, "id=so-1&time=1000")
	skip(t, s, key, "id=so-1&time=1000")
	skip(t, s, key, fmt.Sprintf("id=so-1&time=%d", time.Now().Add(48*time.Hour).UnixMilli()))
	skip(t, s, key, "id=so-1")
	if body := songBody(t, s, key, "so-1"); !strings.Contains(body, `"tinysonicSkipCount":3`) {
		t.Fatalf("expected 3 skips (one retry ignored): %s", body)
	}
}

// Skips without a time made in a burst, often within one millisecond, each
// count: a missing time is not a retry.
func TestSkipsWithoutTimeInABurstAllCount(t *testing.T) {
	s, _, key := keyFixture(t)
	for range 20 {
		skip(t, s, key, "id=so-2")
	}
	if body := songBody(t, s, key, "so-2"); !strings.Contains(body, `"tinysonicSkipCount":20`) {
		t.Fatalf("expected 20 skips: %s", body)
	}
}

// Missing id, bad time and unknown song are refused and record nothing.
func TestSkipRefusals(t *testing.T) {
	s, _, key := keyFixture(t)
	if body := skip(t, s, key, ""); !strings.Contains(body, `"code":10`) {
		t.Errorf("no id: %s", body)
	}
	if body := skip(t, s, key, "id=so-1&time=soon"); !strings.Contains(body, `"code":10`) {
		t.Errorf("bad time: %s", body)
	}
	if body := skip(t, s, key, "id=so-unknown"); !strings.Contains(body, `"code":70`) {
		t.Errorf("unknown song: %s", body)
	}
	if body := songBody(t, s, key, "so-1"); !strings.Contains(body, `"tinysonicSkipCount":0`) {
		t.Fatalf("refused skips were recorded: %s", body)
	}
}

// The window counts only skips at or after the cut-off.
func TestWindowSkipsCountsOnlyRecent(t *testing.T) {
	s, _, _ := keyFixture(t)
	ctx := context.Background()
	var uid int64
	if err := s.Pool.QueryRowContext(ctx, "SELECT id FROM users LIMIT 1").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	old := now - int64(skipWindow/time.Millisecond) - 1000
	for _, at := range []int64{old, now - 1000, now} {
		if err := repoRecordSkip(ctx, s.Pool, uid, "so-1", at); err != nil {
			t.Fatal(err)
		}
	}
	n, err := repoWindowSkips(ctx, s.Pool, uid, "so-1", now-int64(skipWindow/time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("window count = %d, want 2 (the skip older than the window is not counted)", n)
	}
}
