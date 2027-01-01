package scanner

import (
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func starsOf(t *testing.T, pool *sql.DB, table, name, column string) int {
	t.Helper()
	return count(t, pool, "SELECT COUNT(*) FROM starred s JOIN "+table+" a ON a.id = s.id WHERE a."+column+" = ?", name)
}

// retagLibrary has an album with two songs, starred with its artist, and some
// songs by someone else.
func retagLibrary(t *testing.T) (pool *sql.DB, music string, p *Progress) {
	t.Helper()
	pool, music, p = testPool(t), t.TempDir(), &Progress{}
	put(t, filepath.Join(music, "1.mp3"), taggedMP3("1", "Artsit", "Ablum", "one"))
	put(t, filepath.Join(music, "2.mp3"), taggedMP3("2", "Artsit", "Ablum", "two"))
	numbered(t, music, 3)
	mustScan(t, pool, p, music)
	mustExec(t, pool, "INSERT INTO users (id, username, role, status, created_at) VALUES (1, 'u', 'user', 'active', '2026-01-01T00:00:00Z')")
	mustExec(t, pool, "INSERT INTO starred (user_id, id, starred_at) SELECT 1, id, '2026-01-01T00:00:00Z' FROM albums WHERE title = 'Ablum'")
	mustExec(t, pool, "INSERT INTO starred (user_id, id, starred_at) SELECT 1, id, '2026-01-01T00:00:00Z' FROM artists WHERE name = 'Artsit'")
	return pool, music, p
}

// Corrected tags leave no empty album or artist, and the stars follow (#262).
func TestRetaggedAlbumIsRenamed(t *testing.T) {
	for _, watch := range []bool{false, true} {
		pool, music, p := retagLibrary(t)
		if watch {
			startWatcher(t, pool, t.TempDir(), p, music)
		}
		put(t, filepath.Join(music, "1.mp3"), taggedMP3("1", "Artist", "The Album", "one"))
		put(t, filepath.Join(music, "2.mp3"), taggedMP3("2", "Artist", "The Album", "two"))
		if watch {
			waitFor(t, "the empty album to go", func() bool {
				return count(t, pool, "SELECT COUNT(*) FROM albums WHERE title = 'Ablum'") == 0
			})
		} else {
			mustScan(t, pool, p, music)
		}
		if n := count(t, pool, "SELECT (SELECT COUNT(*) FROM albums WHERE title = 'Ablum') + (SELECT COUNT(*) FROM artists WHERE name = 'Artsit')"); n != 0 {
			t.Errorf("watch=%v: %d empty rows left", watch, n)
		}
		if a, b := starsOf(t, pool, "albums", "The Album", "title"), starsOf(t, pool, "artists", "Artist", "name"); a != 1 || b != 1 {
			t.Errorf("watch=%v: stars on the new album and artist: %d, %d", watch, a, b)
		}
		if n := count(t, pool, "SELECT COUNT(*) FROM starred"); n != 2 {
			t.Errorf("watch=%v: %d stars, want 2", watch, n)
		}
	}
}

// An album that still has songs stays with its star. One whose songs went to
// two albums is gone, and its star with it.
func TestSplitAlbum(t *testing.T) {
	pool, music, p := retagLibrary(t)
	put(t, filepath.Join(music, "1.mp3"), taggedMP3("1", "Artsit", "Left", "one"))
	mustScan(t, pool, p, music)
	if starsOf(t, pool, "albums", "Ablum", "title") != 1 || starsOf(t, pool, "albums", "Left", "title") != 0 {
		t.Fatal("the star of an album that still has songs moved")
	}
	pool, music, p = retagLibrary(t)
	put(t, filepath.Join(music, "1.mp3"), taggedMP3("1", "Artsit", "Left", "one"))
	put(t, filepath.Join(music, "2.mp3"), taggedMP3("2", "Artsit", "Right", "two"))
	mustScan(t, pool, p, music)
	if n := count(t, pool, "SELECT COUNT(*) FROM starred"); n != 1 || starsOf(t, pool, "artists", "Artsit", "name") != 1 {
		t.Fatalf("%d stars, want only the artist's", n)
	}
}

func TestRenamedTo(t *testing.T) {
	to := func(ids ...string) map[string]bool {
		m := map[string]bool{}
		for _, id := range ids {
			m[id] = true
		}
		return m
	}
	moved := map[string]map[string]bool{"a": to("b"), "b": to("c"), "s": to("x", "y"), "p": to("q"), "q": to("p")}
	empty := to("a", "b", "s", "p", "q", "none")
	for id, want := range map[string]string{"a": "c", "b": "c", "s": "", "none": "", "p": ""} {
		if got := renamedTo(id, moved, empty); got != want {
			t.Errorf("renamedTo(%s) = %q, want %q", id, got, want)
		}
	}
}

// Empty albums and artists left by earlier versions go with the next scan, and
// clients learn of it.
func TestScanRemovesOldOrphans(t *testing.T) {
	pool, music, p := retagLibrary(t)
	mustExec(t, pool, "INSERT INTO artists (id, name, name_lower) VALUES ('ar-old', 'Old', 'old')")
	mustExec(t, pool, "INSERT INTO albums (id, title, artist, artist_id) VALUES ('al-old', 'Old', 'Old', 'ar-old')")
	mustScan(t, pool, p, music)
	if n := count(t, pool, "SELECT (SELECT COUNT(*) FROM albums WHERE id = 'al-old') + (SELECT COUNT(*) FROM artists WHERE id = 'ar-old')"); n != 0 {
		t.Fatalf("%d orphans left", n)
	}
	if n := count(t, pool, "SELECT COUNT(*) FROM change_tombstones WHERE item_id IN ('al-old', 'ar-old')"); n != 2 {
		t.Fatalf("%d tombstones, want 2", n)
	}
}

// editKeepingMtime rewrites path and sets its modification time back.
func editKeepingMtime(t *testing.T, path string, data []byte) {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond) // ctime has the resolution of the kernel tick
	put(t, path, data)
	if err := os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
}

// An edit that keeps size and modification time is read (#283).
func TestEditThatRestoresMtimeIsRead(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs the change time")
	}
	for _, watch := range []bool{false, true} {
		pool, music, p := testPool(t), t.TempDir(), &Progress{}
		song := filepath.Join(music, "a.mp3")
		put(t, song, taggedMP3("Aaa", "A", "B", "one"))
		mustScan(t, pool, p, music)
		if watch {
			startWatcher(t, pool, t.TempDir(), p, music)
		}
		editKeepingMtime(t, song, taggedMP3("Bbb", "A", "B", "one"))
		if !watch {
			mustScan(t, pool, p, music)
		}
		waitFor(t, "the new title", func() bool {
			return count(t, pool, "SELECT COUNT(*) FROM songs WHERE title = 'Bbb'") == 1
		})
	}
}

// New tags keep the analysis, new audio drops it; chmod alone is no new audio.
func TestAnalysisFollowsTheAudio(t *testing.T) {
	setup := func(hashed bool) (*sql.DB, string, func() (values, bpm int)) {
		pool, music := testPool(t), t.TempDir()
		song := filepath.Join(music, "a.mp3")
		put(t, song, taggedMP3("Aaa", "A", "B", "one"))
		mustScan(t, pool, &Progress{}, music)
		if hashed {
			hashAll(t, pool)
		}
		mustExec(t, pool, "INSERT INTO song_values (song_id, name, value, changed_ms) SELECT id, 'loudness', '{}', 1 FROM songs")
		mustExec(t, pool, "UPDATE songs SET bpm = 120, bpm_source = 'folksentia'")
		return pool, song, func() (int, int) {
			mustScan(t, pool, &Progress{}, music)
			return count(t, pool, "SELECT COUNT(*) FROM song_values WHERE name = 'loudness'"), count(t, pool, "SELECT COUNT(*) FROM songs WHERE bpm = 120")
		}
	}
	for name, c := range map[string]struct {
		unhashed bool
		edit     func(t *testing.T, song string)
		want     int
		title    string
	}{
		"longer title":                      {edit: func(t *testing.T, s string) { put(t, s, taggedMP3("A longer title", "A", "B", "one")) }, want: 1, title: "A longer title"},
		"other audio":                       {edit: func(t *testing.T, s string) { put(t, s, taggedMP3("Aaa", "A", "B", "another")) }, want: 0, title: "Aaa"},
		"other audio of equal size, mtime":  {edit: func(t *testing.T, s string) { editKeepingMtime(t, s, taggedMP3("Aaa", "A", "B", "two")) }, want: 0, title: "Aaa"},
		"longer title, old hash unknown":    {unhashed: true, edit: func(t *testing.T, s string) { put(t, s, taggedMP3("A longer title", "A", "B", "one")) }, want: 0, title: "A longer title"},
		"chmod, old hash unknown":           {unhashed: true, edit: chmod, want: 1, title: "Aaa"},
		"chmod":                             {edit: chmod, want: 1, title: "Aaa"},
		"equal size and mtime, no old hash": {unhashed: true, edit: func(t *testing.T, s string) { editKeepingMtime(t, s, taggedMP3("Bbb", "A", "B", "one")) }, want: 1, title: "Bbb"},
	} {
		if runtime.GOOS != "linux" {
			t.Skip("needs the change time")
		}
		pool, song, scan := setup(!c.unhashed)
		c.edit(t, song)
		if v, b := scan(); v != c.want || b != c.want {
			t.Errorf("%s: analysis values %d, BPM %d, want %d", name, v, b, c.want)
		}
		if n := count(t, pool, "SELECT COUNT(*) FROM songs WHERE title = ?", c.title); n != 1 {
			t.Errorf("%s: the tags were not read", name)
		}
	}
}

func chmod(t *testing.T, path string) {
	t.Helper()
	time.Sleep(20 * time.Millisecond)
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

// After the upgrade unchanged files are not read again; their change time is
// recorded.
func TestChangeTimeIsRecordedWithoutReading(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs the change time")
	}
	pool, music, p := testPool(t), t.TempDir(), &Progress{}
	numbered(t, music, 3)
	put(t, filepath.Join(music, "bad.mp3"), []byte("no audio at all"))
	mustScan(t, pool, p, music)
	mustExec(t, pool, "UPDATE songs SET file_ctime_ns = NULL")
	mustExec(t, pool, "UPDATE scan_failures SET file_ctime_ns = NULL")
	if st := mustScan(t, pool, p, music); st.Skipped != 3 || st.Updated != 0 {
		t.Fatalf("%+v, want 3 skipped", st)
	}
	if n := count(t, pool, "SELECT (SELECT COUNT(*) FROM songs WHERE file_ctime_ns IS NULL) + (SELECT COUNT(*) FROM scan_failures WHERE file_ctime_ns IS NULL)"); n != 0 {
		t.Fatalf("%d files without a change time", n)
	}
}
