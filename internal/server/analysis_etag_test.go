package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tsirysndr/tinysonic/internal/users"
)

// analysisRaw calls GET /api/analysis as user and returns the full response.
func analysisRaw(t *testing.T, s *State, user, id, ifNoneMatch string) *httptest.ResponseRecorder {
	t.Helper()
	u, err := users.ByName(context.Background(), s.Pool, user)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := users.CreateSession(context.Background(), s.Pool, u.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/analysis?id="+id, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	return rec
}

// Clients revalidate: an unchanged analysis answers 304 to its ETag, and a
// changed one answers 200 with a new ETag (#233).
func TestAnalysisETagRevalidation(t *testing.T) {
	s := pagingFixture(t)
	if _, err := users.Create(context.Background(), s.Pool, "bob", "pw", users.RoleUser, users.StatusActive); err != nil {
		t.Fatal(err)
	}
	first := analysisRaw(t, s, "bob", "so-1", "")
	if first.Code != http.StatusOK {
		t.Fatalf("first GET: %d", first.Code)
	}
	etag := first.Header().Get("ETag")
	if etag == "" || first.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("ETag %q, Cache-Control %q", etag, first.Header().Get("Cache-Control"))
	}

	same := analysisRaw(t, s, "bob", "so-1", etag)
	if same.Code != http.StatusNotModified || same.Body.Len() != 0 {
		t.Fatalf("matching ETag: %d, %d bytes", same.Code, same.Body.Len())
	}
	if again := analysisRaw(t, s, "bob", "so-1", etag); again.Header().Get("ETag") != etag {
		t.Fatalf("ETag not stable: %q then %q", etag, again.Header().Get("ETag"))
	}

	if _, err := s.Pool.Exec("UPDATE songs SET bpm = 133 WHERE id = 'so-1'"); err != nil {
		t.Fatal(err)
	}
	changed := analysisRaw(t, s, "bob", "so-1", etag)
	if changed.Code != http.StatusOK || changed.Header().Get("ETag") == etag {
		t.Fatalf("after a change: %d, ETag %q", changed.Code, changed.Header().Get("ETag"))
	}
}
