package scanner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hiddenFixture has a song, a copy of it with the same audio and one of another
// encoding, and some other songs.
type hiddenFixture struct {
	t                   *testing.T
	pool                *sql.DB
	p                   Progress
	music, covers       string
	keep, same, other   string // paths
	keepID, sameID, oID string
}

func newHiddenFixture(t *testing.T) *hiddenFixture {
	t.Helper()
	f := &hiddenFixture{t: t, pool: testPool(t), music: t.TempDir(), covers: t.TempDir()}
	f.keep, f.same, f.other = filepath.Join(f.music, "album/song.mp3"), filepath.Join(f.music, "best of/07.mp3"), filepath.Join(f.music, "old/song.mp3")
	put(t, f.keep, taggedMP3("Song", "A", "Album", "one"))
	put(t, f.same, taggedMP3("Song", "A", "Best of", "one"))
	put(t, f.other, taggedMP3("Song", "A", "Old", "one, encoded differently"))
	numbered(t, f.music, 4)
	f.scan()
	hashAll(t, f.pool)
	f.keepID, f.sameID, f.oID = idAt(t, f.pool, f.keep), idAt(t, f.pool, f.same), idAt(t, f.pool, f.other)
	for _, q := range []string{
		"INSERT INTO users (id, username, role, status, created_at) VALUES (1, 'one', 'user', 'active', ''), (2, 'two', 'user', 'active', '')",
	} {
		if _, err := f.pool.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *hiddenFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(q, args...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

func (f *hiddenFixture) scan() Stats {
	f.t.Helper()
	return mustScan(f.t, f.pool, &f.p, f.music)
}

func (f *hiddenFixture) merge(ids ...string) MergeResult {
	f.t.Helper()
	r, err := Merge(f.t.Context(), f.pool, f.keepID, ids, false, &f.p)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

// rows reads a query as text, one line per row.
func (f *hiddenFixture) rows(q string, args ...any) string {
	f.t.Helper()
	rows, err := f.pool.Query(q, args...)
	if err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		for i := range vals {
			vals[i] = new(sql.NullString)
		}
		if err := rows.Scan(vals...); err != nil {
			f.t.Fatal(err)
		}
		var line []string
		for _, v := range vals {
			line = append(line, v.(*sql.NullString).String)
		}
		out = append(out, strings.Join(line, " "))
	}
	return strings.Join(out, "\n")
}

func (f *hiddenFixture) want(what, q, want string) {
	f.t.Helper()
	q = strings.NewReplacer("KEEP", f.keepID, "SAME", f.sameID, "OTHER", f.oID).Replace(q)
	got := strings.NewReplacer(f.keepID, "KEEP", f.sameID, "SAME", f.oID, "OTHER").Replace(f.rows(q))
	if got != want {
		f.t.Errorf("%s:\n%s\nwant\n%s", what, got, want)
	}
}

// fill gives both accounts data on all three songs.
func (f *hiddenFixture) fill() {
	f.t.Helper()
	for _, q := range []string{
		"INSERT INTO starred (user_id, id, starred_at) VALUES (1, 'KEEP', '2025'), (1, 'SAME', '2024'), (2, 'OTHER', '2026')",
		"INSERT INTO playlists (id, name, public, created_at, updated_at, owner_id) VALUES ('p1', 'x', 0, '', '', 1), ('p2', 'y', 0, '', '', 2), ('p3', 'z', 0, '', '', 2)",
		"INSERT INTO playlist_songs (playlist_id, position, song_id) VALUES ('p1', 0, 'SAME'), ('p1', 1, 'x'), ('p1', 2, 'KEEP'), ('p2', 0, 'x'), ('p2', 1, 'OTHER'), ('p3', 0, 'KEEP')",
		"INSERT INTO play_counts (user_id, song_id, play_count, last_played_ms) VALUES (1, 'KEEP', 2, 500), (1, 'SAME', 3, 900), (1, 'OTHER', 1, 100), (2, 'SAME', 4, 50)",
		"INSERT INTO play_history (user_id, song_id, sent_ms, played_ms) VALUES (1, 'KEEP', 1, 1), (1, 'SAME', 1, 1), (1, 'SAME', 2, 2)",
		"INSERT INTO skip_events (user_id, song_id, skipped_ms) VALUES (1, 'SAME', 7), (2, 'OTHER', 8)",
		"INSERT INTO user_ratings (user_id, song_id, rating) VALUES (1, 'KEEP', 5), (1, 'SAME', 2), (2, 'OTHER', 3)",
		"INSERT INTO user_bpms (user_id, song_id, bpm) VALUES (1, 'SAME', 120)",
		"INSERT INTO bookmarks (user_id, song_id, position_ms, created_ms, changed_ms) VALUES (1, 'KEEP', 10, 1, 1), (1, 'SAME', 20, 1, 2)",
		"INSERT INTO play_queues (user_id, current_song, changed_ms) VALUES (2, 'SAME', 1)",
		"INSERT INTO play_queue_items (user_id, pos, song_id) VALUES (2, 0, 'KEEP'), (2, 1, 'SAME')",
	} {
		f.exec(strings.NewReplacer("KEEP", f.keepID, "SAME", f.sameID, "OTHER", f.oID).Replace(q))
	}
}

func (f *hiddenFixture) dump() string {
	f.t.Helper()
	var out []string
	for _, table := range []string{"songs", "albums", "artists", "hidden_songs", "starred", "playlists", "playlist_songs", "play_counts", "play_history", "skip_events",
		"user_ratings", "user_bpms", "bookmarks", "play_queues", "play_queue_items", "song_genres", "song_artists", "change_tombstones"} {
		out = append(out, table, f.rows("SELECT * FROM "+table+" ORDER BY 1, 2, 3"))
	}
	return strings.Join(out, "\n")
}

func TestMergeMovesUserData(t *testing.T) {
	f := newHiddenFixture(t)
	f.fill()
	before := f.dump()
	dry, err := Merge(t.Context(), f.pool, f.keepID, []string{f.sameID, f.oID}, true, &f.p)
	if err != nil {
		t.Fatal(err)
	}
	if f.dump() != before {
		t.Fatal("the dry run changed something")
	}
	// An error on the way leaves everything as it was.
	f.exec("CREATE TRIGGER broken BEFORE DELETE ON songs BEGIN SELECT RAISE(ABORT, 'broken'); END")
	if _, err := Merge(t.Context(), f.pool, f.keepID, []string{f.sameID}, false, &f.p); err == nil || f.dump() != before {
		t.Fatalf("a failed merge left changes (%v)", err)
	}
	f.exec("DROP TRIGGER broken")

	r := f.merge(f.sameID, f.oID, f.sameID)
	if fmt.Sprint(r) != fmt.Sprint(dry) {
		t.Errorf("dry run %+v, real run %+v", dry, r)
	}
	if r.Stars != 2 || r.PlaylistEntries != 2 || r.Playlists != 2 || r.PlaylistsWithBoth != 1 || r.Plays != 8 || r.Skips != 2 ||
		r.Ratings != 2 || r.TappedBPM != 1 || r.Bookmarks != 1 || r.QueueEntries != 1 || r.StarsLost != 0 || len(r.Merged) != 2 {
		t.Errorf("%+v", r)
	}
	f.want("stars", "SELECT user_id, id, starred_at FROM starred ORDER BY 1", "1 KEEP 2024\n2 KEEP 2026")
	f.want("playlists", "SELECT playlist_id, position, song_id FROM playlist_songs ORDER BY 1, 2", "p1 0 KEEP\np1 1 x\np1 2 KEEP\np2 0 x\np2 1 KEEP\np3 0 KEEP")
	f.want("changed playlists", "SELECT id FROM playlists WHERE updated_at <> '' ORDER BY 1", "p1\np2")
	f.want("plays", "SELECT user_id, song_id, play_count, last_played_ms FROM play_counts ORDER BY 1", "1 KEEP 6 900\n2 KEEP 4 50")
	f.want("history", "SELECT user_id, song_id, sent_ms FROM play_history ORDER BY 1, 3", "1 KEEP 1\n1 KEEP 2")
	f.want("skips", "SELECT user_id, song_id, skipped_ms FROM skip_events ORDER BY 1", "1 KEEP 7\n2 KEEP 8")
	f.want("ratings", "SELECT user_id, song_id, rating FROM user_ratings ORDER BY 1", "1 KEEP 5\n2 KEEP 3")
	f.want("tapped BPM", "SELECT user_id, song_id, bpm FROM user_bpms", "1 KEEP 120")
	f.want("bookmarks", "SELECT user_id, song_id, position_ms FROM bookmarks", "1 KEEP 20")
	f.want("queue", "SELECT user_id, current_song FROM play_queues", "2 KEEP")
	f.want("queue entries", "SELECT pos, song_id FROM play_queue_items ORDER BY 1", "0 KEEP\n1 KEEP")
	f.want("hidden", "SELECT id, kept_id FROM hidden_songs ORDER BY album", "SAME KEEP\nOTHER KEEP")
	f.want("songs", "SELECT COUNT(*) FROM songs WHERE id IN ('SAME', 'OTHER')", "0")
	f.want("albums", "SELECT title FROM albums WHERE title IN ('Album', 'Best of', 'Old')", "Album")
	f.want("change feed", "SELECT item_id FROM change_tombstones WHERE kind = 'song' AND item_id IN ('SAME', 'OTHER') ORDER BY item_id = 'OTHER'", "SAME\nOTHER")
}

func TestMergeRefuses(t *testing.T) {
	f := newHiddenFixture(t)
	before := f.dump()
	for _, c := range []struct {
		keep string
		ids  []string
		want error
	}{
		{f.keepID, []string{f.sameID, f.keepID}, ErrMergeSelf},
		{f.keepID, []string{f.sameID, "so-unknown"}, ErrUnknownSong},
		{"so-unknown", []string{f.sameID}, ErrUnknownSong},
		{f.keepID, nil, ErrNothing},
	} {
		if _, err := Merge(t.Context(), f.pool, c.keep, c.ids, false, &f.p); !errors.Is(err, c.want) {
			t.Errorf("%v into %s: %v, want %v", c.ids, c.keep, err, c.want)
		}
	}
	if f.dump() != before {
		t.Error("a refused merge changed something")
	}
}

// The star of an album that was merged as a whole goes along. One whose songs went
// to several albums cannot, and is reported.
func TestMergeAlbumStars(t *testing.T) {
	for _, split := range []bool{false, true} {
		pool, music := testPool(t), t.TempDir()
		for i := range 2 {
			put(t, filepath.Join(music, "cd", fmt.Sprintf("%d.mp3", i)), taggedMP3(fmt.Sprint(i), "A", "CD", fmt.Sprint("cd", i)))
			album := "LP"
			if split {
				album = fmt.Sprint("LP", i)
			}
			put(t, filepath.Join(music, album, fmt.Sprintf("%d.mp3", i)), taggedMP3(fmt.Sprint(i), "A", album, fmt.Sprint("lp", i)))
		}
		var p Progress
		mustScan(t, pool, &p, music)
		if _, err := pool.Exec("INSERT INTO starred (user_id, id, starred_at) SELECT NULL, id, 'x' FROM albums WHERE title = 'CD'"); err != nil {
			t.Fatal(err)
		}
		var lost int64
		for i := range 2 {
			album := "LP"
			if split {
				album = fmt.Sprint("LP", i)
			}
			r, err := Merge(t.Context(), pool, idAt(t, pool, filepath.Join(music, album, fmt.Sprintf("%d.mp3", i))),
				[]string{idAt(t, pool, filepath.Join(music, "cd", fmt.Sprintf("%d.mp3", i)))}, false, &p)
			if err != nil {
				t.Fatal(err)
			}
			lost += r.StarsLost
		}
		onLP := count(t, pool, "SELECT COUNT(*) FROM starred WHERE id IN (SELECT id FROM albums WHERE title = 'LP')")
		if split && (lost != 1 || onLP != 0) || !split && (lost != 0 || onLP != 1) {
			t.Errorf("split=%v: %d stars lost, %d on the other album", split, lost, onLP)
		}
	}
}

func TestHiddenCopyStaysHidden(t *testing.T) {
	f := newHiddenFixture(t)
	f.merge(f.sameID, f.oID)
	hidden := func(what, path string) {
		t.Helper()
		if n := count(t, f.pool, "SELECT COUNT(*) FROM songs WHERE title <> 'Song' AND title NOT LIKE 'N%' OR album IN ('Best of', 'Old', 'New')"); n != 0 {
			t.Errorf("%s: %d hidden songs are back", what, n)
		}
		if n := count(t, f.pool, "SELECT COUNT(*) FROM hidden_songs WHERE path = ?", path); n != 1 {
			t.Errorf("%s: not hidden at %s", what, path)
		}
	}
	f.scan()
	hidden("rescan", f.same)
	put(t, f.same, taggedMP3("New title", "A", "New", "one"))
	f.scan()
	hidden("new tags", f.same)
	moved := filepath.Join(f.music, "sorted/a.mp3")
	move(t, f.same, moved)
	f.scan()
	hidden("moved", moved)
	if got := idAt(t, f.pool, f.keep); got != f.keepID {
		t.Errorf("the kept song is now %q", got)
	}
	// Merging the kept song takes its copies along.
	n0 := idAt(t, f.pool, filepath.Join(f.music, "n0.mp3"))
	if _, err := Merge(t.Context(), f.pool, n0, []string{f.keepID}, false, &f.p); err != nil {
		t.Fatal(err)
	}
	if n := count(t, f.pool, "SELECT COUNT(*) FROM hidden_songs WHERE kept_id = ?", n0); n != 3 {
		t.Errorf("%d copies of the new kept song, want 3", n)
	}

	// Another recording under the name of a hidden copy is a new song, with an
	// ID of its own.
	put(t, f.other, taggedMP3("Another", "A", "New", "something else"))
	f.scan()
	if got := idAt(t, f.pool, f.other); got == "" {
		t.Error("other music was hidden")
	}
	// The file of a hidden copy is deleted.
	if err := os.Remove(moved); err != nil {
		t.Fatal(err)
	}
	f.scan()
	if n := count(t, f.pool, "SELECT COUNT(*) FROM hidden_songs WHERE path = ?", moved); n != 0 {
		t.Error("the deleted copy is still known")
	}
}

func TestShowHidden(t *testing.T) {
	f := newHiddenFixture(t)
	f.fill()
	f.merge(f.sameID)
	moved := filepath.Join(f.music, "x/y.mp3")
	move(t, f.same, moved)
	f.scan()
	if err := ShowHidden(f.pool, []string{f.music}, f.covers, nil, &f.p, f.sameID); err != nil {
		t.Fatal(err)
	}
	if got := idAt(t, f.pool, moved); got != f.sameID {
		t.Errorf("ID %q, want %q", got, f.sameID)
	}
	f.want("user data", "SELECT COUNT(*) FROM starred WHERE id = 'SAME'", "0")
	f.want("hidden", "SELECT COUNT(*) FROM hidden_songs", "0")
	if err := ShowHidden(f.pool, []string{f.music}, f.covers, nil, &f.p, f.sameID); !errors.Is(err, ErrUnknownSong) {
		t.Errorf("twice: %v", err)
	}
	f.merge(f.oID)
	if err := os.Remove(f.other); err != nil {
		t.Fatal(err)
	}
	if err := ShowHidden(f.pool, []string{f.music}, f.covers, nil, &f.p, f.oID); !errors.Is(err, ErrFileGone) {
		t.Errorf("without a file: %v", err)
	}
}

// When the kept file is deleted, a hidden copy goes on with its ID and data, found
// by a scan or by the watcher.
func TestHiddenCopyTakesOver(t *testing.T) {
	for _, watch := range []bool{false, true} {
		for _, merged := range []string{"same", "other"} {
			t.Run(fmt.Sprintf("%s/watch=%v", merged, watch), func(t *testing.T) {
				f := newHiddenFixture(t)
				f.fill()
				id, path, album := f.sameID, f.same, "Best of"
				if merged == "other" {
					id, path, album = f.oID, f.other, "Old"
				}
				f.merge(id)
				stars := f.rows("SELECT user_id, starred_at FROM starred WHERE id = ? ORDER BY 1", f.keepID)
				f.exec("INSERT INTO song_values (song_id, name, value, changed_ms) VALUES (?, 'key', '1', 0)", f.keepID)
				var evicted bool
				f.p.SetSongChanged(func(id string) { evicted = evicted || id == f.keepID })
				if watch {
					startWatcher(t, f.pool, f.covers, &f.p, f.music)
				}
				if err := os.Remove(f.keep); err != nil {
					t.Fatal(err)
				}
				taken := func() bool {
					return count(t, f.pool, "SELECT COUNT(*) FROM songs WHERE id = ? AND path = ? AND album = ?", f.keepID, path, album) == 1
				}
				if watch {
					waitFor(t, "the copy to take over", taken)
				} else if f.scan(); !taken() {
					t.Fatalf("songs:\n%s", f.rows("SELECT id, path, album FROM songs"))
				}
				if got := f.rows("SELECT user_id, starred_at FROM starred WHERE id = ? ORDER BY 1", f.keepID); got != stars || stars == "" {
					t.Errorf("stars %q, were %q", got, stars)
				}
				if n := count(t, f.pool, "SELECT COUNT(*) FROM hidden_songs"); n != 0 {
					t.Error("the copy is still hidden")
				}
				// Values of the same audio stay, those of another encoding go.
				if n := count(t, f.pool, "SELECT COUNT(*) FROM song_values WHERE song_id = ? AND name = 'key'", f.keepID); (n == 1) != (merged == "same") {
					t.Errorf("%d analysis values left", n)
				}
				waitFor(t, "the empty album to go", func() bool {
					return count(t, f.pool, "SELECT COUNT(*) FROM albums WHERE title = 'Album'") == 0
				})
				if !watch && !evicted {
					t.Error("the cached path was not dropped")
				}
			})
		}
	}
}

// A moved kept file is a move, not a loss, even beside a copy with the same audio.
func TestMovedKeptSong(t *testing.T) {
	f := newHiddenFixture(t)
	f.merge(f.sameID)
	to, to2 := filepath.Join(f.music, "new/07.mp3"), filepath.Join(f.music, "new/08.mp3")
	move(t, f.keep, to)
	f.scan()
	if idAt(t, f.pool, to) != f.keepID || count(t, f.pool, "SELECT COUNT(*) FROM hidden_songs WHERE path = ?", f.same) != 1 {
		t.Errorf("songs:\n%s", f.rows("SELECT id, path FROM songs"))
	}
	// Both moved at once: the song is found first.
	to3 := filepath.Join(f.music, "newer/07.mp3")
	move(t, to, to3)
	move(t, f.same, to2)
	f.scan()
	if n := count(t, f.pool, "SELECT COUNT(*) FROM songs WHERE id = ? AND path IN (?, ?)", f.keepID, to2, to3); n != 1 ||
		count(t, f.pool, "SELECT COUNT(*) FROM hidden_songs WHERE path IN (?, ?)", to2, to3) != 1 {
		t.Errorf("both moved:\n%s\nhidden:\n%s", f.rows("SELECT id, path FROM songs"), f.rows("SELECT id, path FROM hidden_songs"))
	}
}

// A hidden copy on a disk that is not mounted keeps the song alive.
func TestHiddenCopyOnMissingDisk(t *testing.T) {
	pool, home, disk := testPool(t), t.TempDir(), t.TempDir()
	keep, copyPath := filepath.Join(home, "a.mp3"), filepath.Join(disk, "a.mp3")
	put(t, keep, taggedMP3("Song", "A", "Album", "one"))
	put(t, copyPath, taggedMP3("Song", "A", "Album", "two"))
	numbered(t, home, 4)
	var p Progress
	mustScan(t, pool, &p, home, disk)
	id := idAt(t, pool, keep)
	if _, err := Merge(context.Background(), pool, id, []string{idAt(t, pool, copyPath)}, false, &p); err != nil {
		t.Fatal(err)
	}
	away := filepath.Join(t.TempDir(), "a.mp3")
	move(t, copyPath, away)
	mustScan(t, pool, &p, home, disk)
	if err := os.Remove(keep); err != nil {
		t.Fatal(err)
	}
	mustScan(t, pool, &p, home, disk)
	if idAt(t, pool, keep) != id || count(t, pool, "SELECT COUNT(*) FROM hidden_songs") != 1 {
		t.Fatal("the song went although its copy may come back")
	}
	move(t, away, copyPath)
	mustScan(t, pool, &p, home, disk)
	if idAt(t, pool, copyPath) != id {
		t.Errorf("the copy did not take over")
	}
}
