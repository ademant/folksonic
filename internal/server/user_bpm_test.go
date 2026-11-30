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

// The spread of the taps is returned beside the tempo, and is absent for an
// older value saved before clients sent it (#226).
func TestSetUserBpmStoresDeviation(t *testing.T) {
	s, _, key := keyFixture(t)
	if body := setUserBpm(t, s, key, "id=so-1&bpm=124&deviation=3.25"); !strings.Contains(body, `"status":"ok"`) {
		t.Fatalf("setUserBpm: %s", body)
	}
	body := songBody(t, s, key, "so-1")
	if !strings.Contains(body, `"userBpm":124`) || !strings.Contains(body, `"userBpmDeviation":3.25`) {
		t.Fatalf("getSong after setUserBpm: %s", body)
	}
}

// A second tap replaces both values. An omitted deviation clears an older one,
// while an explicit zero is stored; a BPM of 0 removes both (#226).
func TestSetUserBpmReplacesAndZeroRemoves(t *testing.T) {
	s, _, key := keyFixture(t)
	setUserBpm(t, s, key, "id=so-1&bpm=120&deviation=2.5")
	setUserBpm(t, s, key, "id=so-1&bpm=126&deviation=4.5")
	body := songBody(t, s, key, "so-1")
	if !strings.Contains(body, `"userBpm":126`) || !strings.Contains(body, `"userBpmDeviation":4.5`) {
		t.Fatalf("replaced values: %s", body)
	}
	setUserBpm(t, s, key, "id=so-1&bpm=130&deviation=0")
	body = songBody(t, s, key, "so-1")
	if !strings.Contains(body, `"userBpmDeviation":0`) {
		t.Fatalf("explicit zero deviation: %s", body)
	}
	setUserBpm(t, s, key, "id=so-1&bpm=132")
	body = songBody(t, s, key, "so-1")
	if !strings.Contains(body, `"userBpm":132`) || strings.Contains(body, "userBpmDeviation") {
		t.Fatalf("omitted deviation did not clear the old one: %s", body)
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
	setUserBpm(t, s, key, "id=so-1&bpm=124&deviation=3.5")
	if body := songBody(t, s, carol, "so-1"); strings.Contains(body, "userBpm") {
		t.Fatalf("another user sees the BPM: %s", body)
	}
	setUserBpm(t, s, carol, "id=so-1&bpm=132&deviation=1.5")
	body := songBody(t, s, carol, "so-1")
	if !strings.Contains(body, `"userBpm":132`) || !strings.Contains(body, `"userBpmDeviation":1.5`) {
		t.Fatalf("carol's BPM: %s", body)
	}
	body = songBody(t, s, key, "so-1")
	if !strings.Contains(body, `"userBpm":124`) || !strings.Contains(body, `"userBpmDeviation":3.5`) {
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
		"id=so-1&bpm=19":                `"code":10`,
		"id=so-1&bpm=301":               `"code":10`,
		"id=so-1&bpm=x":                 `"code":10`,
		"id=so-1&bpm=12.5":              `"code":10`,
		"id=so-1&bpm=124&deviation=-1":  `"code":10`,
		"id=so-1&bpm=124&deviation=301": `"code":10`,
		"id=so-1&bpm=124&deviation=x":   `"code":10`,
		"id=so-1&bpm=124&deviation=NaN": `"code":10`,
		"id=so-1":                       `"code":10`,
		"bpm=124":                       `"code":10`,
		"id=so-nope&bpm=124":            `"code":70`,
	}
	for q, want := range cases {
		if body := setUserBpm(t, s, key, q); !strings.Contains(body, want) {
			t.Errorf("%s: %s, want %s", q, body, want)
		}
	}
}

// userBpm and its deviation are data fields, so tinysonic-minimal keeps them
// like userRating.
func TestUserBpmStaysInMinimalResponses(t *testing.T) {
	s, _, key := keyFixture(t)
	setUserBpm(t, s, key, "id=so-1&bpm=124&deviation=3.5")
	req := httptest.NewRequest(http.MethodGet, "/rest/getSong.view?id=so-1", nil)
	req.Header.Set("X-Api-Key", key)
	req.Header.Set("Prefer", "tinysonic-minimal")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, `"userBpm":124`) || !strings.Contains(body, `"userBpmDeviation":3.5`) {
		t.Fatalf("minimal getSong: %s", body)
	}
}
