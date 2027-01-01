package scanner

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsirysndr/tinysonic/internal/db"
)

// testPool is an empty library database.
func testPool(t *testing.T) *sql.DB {
	t.Helper()
	pool, err := db.Init(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	return pool
}

func mustExec(t *testing.T, pool *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func count(t *testing.T, pool *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func mustScan(t *testing.T, pool *sql.DB, p *Progress, roots ...string) Stats {
	t.Helper()
	st, err := Scan(pool, roots, t.TempDir(), nil, p)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// addUserData stars every song, puts it on one playlist and stores an
// analysis value for it.
func addUserData(t *testing.T, pool *sql.DB) {
	t.Helper()
	mustExec(t, pool, "INSERT INTO users (id, username, role, status, created_at) VALUES (1, 'u', 'user', 'active', '2026-01-01T00:00:00Z')")
	mustExec(t, pool, "INSERT INTO starred (user_id, id, starred_at) SELECT 1, id, '2026-01-01T00:00:00Z' FROM songs")
	mustExec(t, pool, "INSERT INTO playlists (id, name, created_at, updated_at) VALUES ('pl-1', 'p', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')")
	mustExec(t, pool, "INSERT INTO playlist_songs (playlist_id, song_id, position) SELECT 'pl-1', id, ROW_NUMBER() OVER (ORDER BY id) FROM songs")
	mustExec(t, pool, "INSERT INTO song_values (song_id, name, value, changed_ms) SELECT id, 'loudness', '{}', 1 FROM songs")
}

// userData counts what removing songs would cost: songs, stars, playlist
// entries, analysis values.
func userData(t *testing.T, pool *sql.DB) [4]int {
	t.Helper()
	return [4]int{
		count(t, pool, "SELECT COUNT(*) FROM songs"),
		count(t, pool, "SELECT COUNT(*) FROM starred"),
		count(t, pool, "SELECT COUNT(*) FROM playlist_songs"),
		count(t, pool, "SELECT COUNT(*) FROM song_values WHERE name = 'loudness'"),
	}
}

func TestMassRemovalRule(t *testing.T) {
	for _, c := range []struct {
		known, missing int
		want           bool
	}{
		{0, 0, false}, {10, 0, false}, {1, 1, true}, {10, 9, false}, {10, 10, true},
		{100, 19, false}, {30, 19, false}, {30, 20, true}, {40, 20, false}, {1000, 500, false}, {1000, 501, true},
	} {
		if got := massRemoval(c.known, c.missing); got != c.want {
			t.Errorf("massRemoval(%d, %d) = %v, want %v", c.known, c.missing, got, c.want)
		}
	}
}

// An unmounted disk leaves an empty mount point. Its songs and their user
// data stay, other folders are pruned as usual, and nothing changes when the
// disk is back (#270).
func TestEmptiedRootKeepsItsSongs(t *testing.T) {
	pool := testPool(t)
	base := t.TempDir()
	disk, other := filepath.Join(base, "disk"), filepath.Join(base, "other")
	for i := range 3 {
		writeAudio(t, filepath.Join(disk, fmt.Sprintf("d%d.mp3", i)))
		writeAudio(t, filepath.Join(other, fmt.Sprintf("o%d.mp3", i)))
	}
	var p Progress
	mustScan(t, pool, &p, disk, other)
	addUserData(t, pool)

	if err := os.Rename(disk, disk+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(disk, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(other, "o0.mp3")); err != nil {
		t.Fatal(err)
	}
	st := mustScan(t, pool, &p, disk, other)
	if st.Pruned != 1 {
		t.Fatalf("Pruned = %d, want 1 (only the healthy folder)", st.Pruned)
	}
	if got := userData(t, pool); got != [4]int{5, 5, 5, 5} {
		t.Fatalf("songs, stars, playlist entries, values = %v, want 5 each", got)
	}
	if b := p.BlockedRemovals(); len(b) != 1 || b[0] != (BlockedRemoval{Folder: disk, Missing: 3, Known: 3}) {
		t.Fatalf("blocked = %+v", b)
	}

	os.Remove(disk)
	if err := os.Rename(disk+".away", disk); err != nil {
		t.Fatal(err)
	}
	st = mustScan(t, pool, &p, disk, other)
	if st.Pruned != 0 || st.Inserted != 0 || st.Updated != 0 || len(p.BlockedRemovals()) != 0 {
		t.Fatalf("after the disk is back: %+v, blocked %+v", st, p.BlockedRemovals())
	}
	if got := userData(t, pool); got != [4]int{5, 5, 5, 5} {
		t.Fatalf("after the disk is back: %v", got)
	}
}

// A blocked folder inside another one is not pruned through the outer one.
func TestBlockedNestedRootIsNotPrunedByTheOuterRoot(t *testing.T) {
	pool := testPool(t)
	outer := t.TempDir()
	inner := filepath.Join(outer, "disk")
	for i := range 5 {
		writeAudio(t, filepath.Join(outer, fmt.Sprintf("o%d.mp3", i)))
	}
	writeAudio(t, filepath.Join(inner, "d.mp3"))
	var p Progress
	mustScan(t, pool, &p, outer, inner)
	if err := os.Remove(filepath.Join(inner, "d.mp3")); err != nil {
		t.Fatal(err)
	}
	if st := mustScan(t, pool, &p, outer, inner); st.Pruned != 0 {
		t.Fatalf("Pruned = %d, want 0", st.Pruned)
	}
}

// A deletion of most of the library on purpose is done after a confirmation,
// which counts for one scan.
func TestConfirmedRemovalCountsOnce(t *testing.T) {
	pool := testPool(t)
	music := t.TempDir()
	path := func(i int) string { return filepath.Join(music, fmt.Sprintf("%02d.mp3", i)) }
	for i := range 50 {
		writeAudio(t, path(i))
	}
	var p Progress
	mustScan(t, pool, &p, music)
	for i := range 26 {
		os.Remove(path(i))
	}
	if st := mustScan(t, pool, &p, music); st.Pruned != 0 || len(st.Blocked) != 1 {
		t.Fatalf("unconfirmed: %+v", st)
	}
	p.ConfirmRemovals()
	if st := mustScan(t, pool, &p, music); st.Pruned != 26 || len(p.BlockedRemovals()) != 0 {
		t.Fatalf("confirmed: %+v", st)
	}
	for i := 26; i < 50; i++ {
		os.Remove(path(i))
	}
	if st := mustScan(t, pool, &p, music); st.Pruned != 0 || len(st.Blocked) != 1 {
		t.Fatalf("the confirmation was used twice: %+v", st)
	}
}

const (
	testDebounce = 30 * time.Millisecond
	testGrace    = 250 * time.Millisecond
)

// startWatcher watches roots with short delays until the test ends.
func startWatcher(t *testing.T, pool *sql.DB, covers string, p *Progress, roots ...string) {
	t.Helper()
	w := newWatcher(pool, roots, covers, nil, p, testDebounce, testGrace)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		// A callback that already started may still use the database.
		time.Sleep(2 * testDebounce)
	})
	// Until the folders are watched, changes go unnoticed: touch a probe file
	// until it shows up.
	probe := filepath.Join(roots[0], "zz-probe.mp3")
	waitFor(t, "the watcher", func() bool {
		if err := os.WriteFile(probe, fakeAudio("probe"), 0o644); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * testDebounce)
		return count(t, pool, "SELECT COUNT(*) FROM songs WHERE path = ?", probe) == 1
	})
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// A file replaced by moving the old one away and writing a new one keeps the
// star and playlist entry, and its new content is read (#260).
func TestWatcherKeepsUserDataOfReplacedFile(t *testing.T) {
	pool, music := testPool(t), t.TempDir()
	song := filepath.Join(music, "a.flac")
	writeTagged := func(title string) {
		if err := os.WriteFile(song, flacWithComments("TITLE="+title, "ARTIST=A", "ALBUM=B"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeTagged("Old")
	var p Progress
	mustScan(t, pool, &p, music)
	addUserData(t, pool)
	startWatcher(t, pool, t.TempDir(), &p, music)

	if err := os.Rename(song, song+".bak"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * testDebounce)
	writeTagged("Newer")
	os.Remove(song + ".bak")

	waitFor(t, "the new title", func() bool {
		return count(t, pool, "SELECT COUNT(*) FROM songs WHERE title = 'Newer'") == 1
	})
	time.Sleep(2 * testGrace)
	if s, pl := count(t, pool, "SELECT COUNT(*) FROM starred"), count(t, pool, "SELECT COUNT(*) FROM playlist_songs"); s != 1 || pl != 1 {
		t.Fatalf("stars %d, playlist entries %d, want 1 and 1", s, pl)
	}
}

// Files and directories that stay deleted are removed after the grace period,
// one that is moved away and back keeps its songs' stars, and a folder that
// loses everything keeps its songs.
func TestWatcherRemovesAfterGracePeriod(t *testing.T) {
	pool, music := testPool(t), t.TempDir()
	for _, f := range []string{"keep1.mp3", "keep2.mp3", "gone.mp3", "dir/x.mp3", "dir/y.mp3", "back/z.mp3"} {
		writeAudio(t, filepath.Join(music, f))
	}
	var p Progress
	mustScan(t, pool, &p, music)
	addUserData(t, pool)
	startWatcher(t, pool, t.TempDir(), &p, music)

	away := filepath.Join(t.TempDir(), "away")
	back := filepath.Join(music, "back")
	if err := os.Rename(back, away); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(music, "gone.mp3"))
	os.RemoveAll(filepath.Join(music, "dir"))
	time.Sleep(testGrace / 4)
	if n := count(t, pool, "SELECT COUNT(*) FROM songs"); n != 7 {
		t.Fatalf("removed before the grace period: %d songs", n)
	}
	if err := os.Rename(away, back); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the removal", func() bool { return count(t, pool, "SELECT COUNT(*) FROM songs") == 4 })
	if n := count(t, pool, "SELECT COUNT(*) FROM starred WHERE id = ?", SongID(filepath.Join(back, "z.mp3"))); n != 1 {
		t.Fatal("the directory moved away and back lost its star")
	}

	entries, _ := os.ReadDir(music)
	for _, e := range entries {
		os.RemoveAll(filepath.Join(music, e.Name()))
	}
	waitFor(t, "the refusal", func() bool { return len(p.BlockedRemovals()) == 1 })
	if n := count(t, pool, "SELECT COUNT(*) FROM songs"); n != 4 {
		t.Fatalf("an emptied folder lost songs: %d left", n)
	}
}
