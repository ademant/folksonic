package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tsirysndr/tinysonic/internal/users"
)

// setUserBpm answers the Subsonic envelope for one personal BPM change.
func setUserBpm(t *testing.T, s *State, key, query string) string {
	t.Helper()
	return getWith(t, s.routes(), "/rest/setUserBpm.view?"+query, key, true).Body.String()
}

// A tapped BPM is stored for the caller and shown as userBpm, without changing
// the library's own tempo.
func TestSetUserBpmStoresForCaller(t *testing.T) {
	s, _, key := keyFixture(t)
	if _, err := s.Pool.Exec("UPDATE songs SET bpm = 90 WHERE id = 'so-1'"); err != nil {
		t.Fatal(err)
	}
	if body := setUserBpm(t, s, key, "id=so-1&bpm=124"); !strings.Contains(body, `"status":"ok"`) {
		t.Fatalf("setUserBpm: %s", body)
	}
	body := songBody(t, s, key, "so-1")
	if !strings.Contains(body, `"userBpm":124`) || !strings.Contains(body, `"bpm":90`) {
		t.Fatalf("getSong after setUserBpm: %s", body)
	}
}

// A second tap replaces the first; 0 removes the value.
func TestSetUserBpmReplacesAndZeroRemoves(t *testing.T) {
	s, _, key := keyFixture(t)
	setUserBpm(t, s, key, "id=so-1&bpm=120")
	setUserBpm(t, s, key, "id=so-1&bpm=126")
	if body := songBody(t, s, key, "so-1"); !strings.Contains(body, `"userBpm":126`) {
		t.Fatalf("replaced BPM: %s", body)
	}
	setUserBpm(t, s, key, "id=so-1&bpm=0")
	if body := songBody(t, s, key, "so-1"); strings.Contains(body, "userBpm") {
		t.Fatalf("BPM still present after 0: %s", body)
	}
}

// A personal BPM is per user: another account neither sees nor overwrites it.
func TestUserBpmIsPerUser(t *testing.T) {
	s, _, key := keyFixture(t)
	if _, err := users.Create(context.Background(), s.Pool, "carol", "pw", users.RoleUser, users.StatusActive); err != nil {
		t.Fatal(err)
	}
	carol := newKeyFor(t, s, "carol")
	setUserBpm(t, s, key, "id=so-1&bpm=124")
	if body := songBody(t, s, carol, "so-1"); strings.Contains(body, "userBpm") {
		t.Fatalf("another user sees the BPM: %s", body)
	}
	setUserBpm(t, s, carol, "id=so-1&bpm=132")
	if body := songBody(t, s, carol, "so-1"); !strings.Contains(body, `"userBpm":132`) {
		t.Fatalf("carol's BPM: %s", body)
	}
	if body := songBody(t, s, key, "so-1"); !strings.Contains(body, `"userBpm":124`) {
		t.Fatalf("carol overwrote Bob's BPM: %s", body)
	}
}

// Rescans and analysis own songs.bpm; a personal value must survive a change to it.
func TestUserBpmSurvivesLibraryTempoChange(t *testing.T) {
	s, _, key := keyFixture(t)
	setUserBpm(t, s, key, "id=so-1&bpm=124")
	if _, err := s.Pool.Exec("UPDATE songs SET bpm = NULL, bpm_source = NULL WHERE id = 'so-1'"); err != nil {
		t.Fatal(err)
	}
	body := songBody(t, s, key, "so-1")
	if !strings.Contains(body, `"userBpm":124`) || strings.Contains(body, `"bpm":`) {
		t.Fatalf("personal BPM after a library change: %s", body)
	}
}

// Out-of-range, non-numeric and missing values are refused; an unknown song is not found.
func TestSetUserBpmRefusesBadInput(t *testing.T) {
	s, _, key := keyFixture(t)
	cases := map[string]string{
		"id=so-1&bpm=19":     `"code":10`,
		"id=so-1&bpm=301":    `"code":10`,
		"id=so-1&bpm=x":      `"code":10`,
		"id=so-1&bpm=12.5":   `"code":10`,
		"id=so-1":            `"code":10`,
		"bpm=124":            `"code":10`,
		"id=so-nope&bpm=124": `"code":70`,
	}
	for q, want := range cases {
		if body := setUserBpm(t, s, key, q); !strings.Contains(body, want) {
			t.Errorf("%s: %s, want %s", q, body, want)
		}
	}
}

// userBpm is a data field, so tinysonic-minimal keeps it like userRating.
func TestUserBpmStaysInMinimalResponses(t *testing.T) {
	s, _, key := keyFixture(t)
	setUserBpm(t, s, key, "id=so-1&bpm=124")
	req := httptest.NewRequest(http.MethodGet, "/rest/getSong.view?id=so-1", nil)
	req.Header.Set("X-Api-Key", key)
	req.Header.Set("Prefer", "tinysonic-minimal")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if body := rec.Body.String(); !strings.Contains(body, `"userBpm":124`) {
		t.Fatalf("minimal getSong: %s", body)
	}
}
