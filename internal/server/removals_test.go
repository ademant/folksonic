package server

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsirysndr/tinysonic/internal/scanner"
)

// The library page and getScanStatus report songs kept although their files
// are missing, and a librarian can confirm the removal for one scan (#270).
func TestConfirmRemovalsOverAPI(t *testing.T) {
	s := pagingFixture(t)
	dir := t.TempDir()
	s.Progress, s.MusicDirs, s.CoversDir = &scanner.Progress{}, []string{dir}, t.TempDir()
	if _, err := s.Pool.Exec("UPDATE songs SET path = ? || id || '.mp3'", dir+string(filepath.Separator)); err != nil {
		t.Fatal(err)
	}
	wait := func() {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); s.Progress.Running(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("scan did not finish")
			}
		}
	}
	scan := func(body string) {
		t.Helper()
		if code, out := apiCall(t, s, "admin", "POST", "/api/library/scan", body); code != http.StatusAccepted {
			t.Fatalf("scan: %d %v", code, out)
		}
		wait()
	}
	scan("")
	_, st := apiCall(t, s, "admin", "GET", "/api/library/stats", "")
	blocked := st["scan"].(map[string]any)["blockedRemovals"].([]any)
	if st["songs"] != 5.0 || len(blocked) != 1 || blocked[0].(map[string]any)["missing"] != 5.0 {
		t.Fatalf("songs %v, blocked %v", st["songs"], blocked)
	}
	status := call(t, s, "GET", "getScanStatus", url.Values{}, nil).data["scanStatus"].(map[string]any)
	if status["missingSongsKept"] != 5.0 {
		t.Fatalf("scanStatus: %v", status)
	}
	if code, _ := apiCall(t, s, "admin", "POST", "/api/library/scan", `{"confirmRemovals":`); code != http.StatusBadRequest {
		t.Fatalf("malformed body: %d", code)
	}
	scan(`{"confirmRemovals": true}`)
	_, st = apiCall(t, s, "admin", "GET", "/api/library/stats", "")
	if st["songs"] != 0.0 || len(st["scan"].(map[string]any)["blockedRemovals"].([]any)) != 0 {
		t.Fatalf("after confirming: %v", st)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
}
