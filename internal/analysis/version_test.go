package analysis

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/tsirysndr/tinysonic/internal/config"
)

func pendingList(t *testing.T, p *Plan, pool *sql.DB, sel Selection) string {
	t.Helper()
	sel.Pending = true
	tasks, err := p.Select(context.Background(), pool, sel)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, task := range tasks {
		s := strings.TrimPrefix(task.SongID, "so-")
		for _, r := range task.Runs {
			s += ":" + r.Group.Tool
		}
		if task.Outdated {
			s += ":old"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

// Raising the version of a tool selects its results again, after those that are
// missing, and the old value is served until then (#276).
func TestOutdatedResults(t *testing.T) {
	pool, _ := library(t, "a", "b", "c", "tagged", "theirs")
	for _, q := range []string{
		"UPDATE songs SET bpm = 120, bpm_source = 'tag' WHERE id = 'so-tagged'",
		"UPDATE songs SET bpm = 120, bpm_source = 'folksentia' WHERE id = 'so-theirs'",
		"UPDATE songs SET bpm = 100, bpm_source = 'calc' WHERE id IN ('so-a', 'so-b')", // b without a record
		"INSERT INTO analysis (song_id, feature, tool, analysed_ms) VALUES ('so-a', 'bpm', 'builtin', 1)",
		"INSERT INTO analysis (song_id, feature, tool, analysed_ms) SELECT id, 'loudness', 'ffmpeg', 1 FROM songs",
		"INSERT INTO song_values (song_id, name, value, changed_ms) VALUES ('so-a', 'loudness', '{}', 1)",
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	p := NewPlan(config.Analysis{Auto: true, BPM: config.ToolBuiltin, Loudness: config.ToolFFmpeg}, "")
	if got := pendingList(t, p, pool, Selection{}); got != "c:builtin" {
		t.Errorf("nothing raised: %q", got)
	}
	p.group(config.ToolBuiltin).resultVersion = 2
	if got := pendingList(t, p, pool, Selection{}); got != "c:builtin a:builtin:old b:builtin:old" {
		t.Errorf("estimator raised: %q", got)
	}
	p.group(config.ToolBuiltin).resultVersion = 1
	p.group(config.ToolFFmpeg).resultVersion = 2
	if got := pendingList(t, p, pool, Selection{}); got != "c:builtin:ffmpeg a:ffmpeg:old b:ffmpeg:old tagged:ffmpeg:old theirs:ffmpeg:old" {
		t.Errorf("ffmpeg raised: %q", got)
	}
	// A failed run of the new version counts as done and keeps the old value.
	run := Run{Group: p.group(config.ToolFFmpeg), Features: []string{"loudness"}}
	if _, err := store(context.Background(), pool, "so-a", run, "7", nil, context.DeadlineExceeded, nil); err != nil {
		t.Fatal(err)
	}
	if got := pendingList(t, p, pool, Selection{IDs: []string{"so-a"}}); got != "" {
		t.Errorf("after a failed run: %q", got)
	}
	var n int
	if err := pool.QueryRow("SELECT COUNT(*) FROM song_values WHERE song_id = 'so-a'").Scan(&n); err != nil || n != 1 {
		t.Errorf("the old value is gone: %d %v", n, err)
	}
	if f, err := p.PendingFeatures(context.Background(), pool, "so-b"); err != nil || len(f) != 1 || f[0] != "loudness" {
		t.Errorf("PendingFeatures: %v %v", f, err)
	}
}

// The server leaves outdated results of an offline tool alone; they are counted
// and exported.
func TestOutdatedOffline(t *testing.T) {
	pool, _ := library(t, "a", "b")
	if _, err := pool.Exec("INSERT INTO analysis (song_id, feature, tool, analysed_ms) VALUES ('so-a', 'key', 'folksentia', 1)"); err != nil {
		t.Fatal(err)
	}
	p := NewPlan(config.Analysis{Auto: true, Key: "folksentia", Tools: map[string]config.AnalysisTool{"folksentia": {}}}, "")
	p.group(OfflineTool).resultVersion = 2
	if got := pendingList(t, p, pool, Selection{}); got != "" {
		t.Errorf("the server would run %q", got)
	}
	if missing, outdated, err := p.Open(context.Background(), pool); missing != 1 || outdated != 1 || err != nil {
		t.Errorf("Open: %d missing, %d outdated (%v)", missing, outdated, err)
	}
	if got := pendingList(t, p, pool, Selection{Tool: OfflineTool}); got != "b:folksentia a:folksentia:old" {
		t.Errorf("export: %q", got)
	}
}
