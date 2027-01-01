package scanner

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

var (
	testJPG = "\xFF\xD8\xFFjpeg "
	testPNG = "\x89PNG\r\n\x1a\npng "
)

// mp3WithPicture is taggedMP3 with an embedded cover.
func mp3WithPicture(title, album, picture string) []byte {
	text := func(s string) []byte { return append([]byte{0}, s...) }
	apic := append(append(text("image/jpeg\x00"), 3, 0), picture...)
	return append(mp3WithID3(id3Frame("TIT2", text(title)), id3Frame("TPE1", text("A")), id3Frame("TALB", text(album)), id3Frame("APIC", apic)), "audio "+title...)
}

// coverOf is the content of the cover of the album and of the song at path,
// empty without one.
func coverOf(t *testing.T, pool *sql.DB, covers, path string) (album, song string) {
	t.Helper()
	var a, s sql.NullString
	if err := pool.QueryRow("SELECT a.cover_art, s.cover_art FROM songs s JOIN albums a ON a.id = s.album_id WHERE s.path = ?", path).Scan(&a, &s); err != nil {
		t.Fatal(err)
	}
	read := func(name sql.NullString) string {
		if !name.Valid {
			return ""
		}
		b, err := os.ReadFile(filepath.Join(covers, name.String))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	return read(a), read(s)
}

// sidecarRun scans dir, and gives a function that makes a change known: through
// another scan, or by waiting for the watcher until ok.
func sidecarRun(t *testing.T, pool *sql.DB, covers, music string, watch bool) func(what string, ok func() bool) {
	t.Helper()
	p := &Progress{}
	scan := func() {
		if _, err := Scan(pool, []string{music}, covers, nil, p); err != nil {
			t.Fatal(err)
		}
	}
	scan()
	if watch {
		startWatcher(t, pool, covers, p, music)
		return func(what string, ok func() bool) { t.Helper(); waitFor(t, what, ok) }
	}
	return func(what string, ok func() bool) {
		t.Helper()
		scan()
		if !ok() {
			t.Fatalf("%s: not after a scan", what)
		}
	}
}

// A folder cover added, replaced or removed later is noticed (#264).
func TestFolderCoverChanges(t *testing.T) {
	for _, watch := range []bool{false, true} {
		pool, music, covers := testPool(t), t.TempDir(), t.TempDir()
		song := filepath.Join(music, "x/a.mp3")
		put(t, song, taggedMP3("T", "A", "B", "one"))
		notice := sidecarRun(t, pool, covers, music, watch)
		shows := func(want string) func() bool {
			return func() bool {
				a, s := coverOf(t, pool, covers, song)
				return a == want && s == want
			}
		}
		mustExec(t, pool, "INSERT INTO song_values (song_id, name, value, changed_ms) SELECT id, 'loudness', '{}', 1 FROM songs WHERE path = ?", song)
		put(t, filepath.Join(music, "x/Folder.jpg"), []byte(testJPG+"1"))
		notice("added", shows(testJPG+"1"))
		put(t, filepath.Join(music, "x/COVER.JPG"), []byte(testJPG+"22"))
		notice("a preferred name", shows(testJPG+"22"))
		put(t, filepath.Join(music, "x/COVER.JPG"), []byte(testPNG+"now a png"))
		notice("replaced", shows(testPNG+"now a png"))
		for _, n := range []string{"COVER.JPG", "Folder.jpg"} {
			if err := os.Remove(filepath.Join(music, "x", n)); err != nil {
				t.Fatal(err)
			}
		}
		notice("removed", shows(""))
		if n := count(t, pool, "SELECT COUNT(*) FROM song_values WHERE name = 'loudness'"); n != 1 {
			t.Errorf("watch=%v: a cover cost the analysis", watch)
		}
	}
}

// An embedded picture wins over the folder cover, for its song and the album,
// whichever file is read last.
func TestEmbeddedCoverWins(t *testing.T) {
	pool, music, covers := testPool(t), t.TempDir(), t.TempDir()
	with, without := filepath.Join(music, "b.mp3"), filepath.Join(music, "a.mp3")
	put(t, with, mp3WithPicture("b", "B", testJPG+"embedded"))
	put(t, without, taggedMP3("a", "A", "B", "one"))
	put(t, filepath.Join(music, "zz.mp3"), taggedMP3("zz", "A", "B", "two"))
	notice := sidecarRun(t, pool, covers, music, false)
	put(t, filepath.Join(music, "cover.jpg"), []byte(testJPG+"folder"))
	notice("folder cover", func() bool {
		a1, s1 := coverOf(t, pool, covers, with)
		_, s2 := coverOf(t, pool, covers, without)
		return a1 == testJPG+"embedded" && s1 == testJPG+"embedded" && s2 == testJPG+"folder"
	})
}

func TestCoverNamePreference(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"Folder.jpg", "front.png", "cover.jpg", "Cover.jpg", "a.jpg"} {
		put(t, filepath.Join(dir, n), []byte(testJPG))
	}
	got := readFolder(dir).covers
	if len(got) != 4 || got[0] != "Cover.jpg" || got[1] != "cover.jpg" || got[2] != "Folder.jpg" || got[3] != "front.png" {
		t.Fatalf("%v", got)
	}
}

// An unchanged cover is neither read nor written again, and songs without files
// beside them are not read because of the upgrade.
func TestUnchangedCoverIsNotCopiedAgain(t *testing.T) {
	pool, music, covers := testPool(t), t.TempDir(), t.TempDir()
	put(t, filepath.Join(music, "x/a.mp3"), taggedMP3("a", "A", "B", "one"))
	put(t, filepath.Join(music, "x/b.mp3"), taggedMP3("b", "A", "B", "two"))
	put(t, filepath.Join(music, "y/c.mp3"), taggedMP3("c", "A", "C", "three"))
	put(t, filepath.Join(music, "x/cover.jpg"), []byte(testJPG))
	var p Progress
	scan := func() Stats {
		st, err := Scan(pool, []string{music}, covers, nil, &p)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	scan()
	stat := func() os.FileInfo {
		m, _ := filepath.Glob(filepath.Join(covers, "co-*.folder.jpg"))
		if len(m) != 1 {
			t.Fatalf("covers: %v", m)
		}
		st, err := os.Stat(m[0])
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	before := stat()
	if st := scan(); st.Skipped != 3 {
		t.Fatalf("%+v, want 3 skipped", st)
	}
	mustExec(t, pool, "UPDATE songs SET sidecars = NULL")
	if st := scan(); st.Updated != 2 || st.Skipped != 1 {
		t.Fatalf("after the upgrade: %+v, want the 2 songs with a cover read", st)
	}
	if !os.SameFile(before, stat()) {
		t.Fatal("the cover was written again")
	}
	if n := count(t, pool, "SELECT COUNT(*) FROM songs WHERE sidecars IS NULL"); n != 0 {
		t.Fatalf("%d songs not recorded", n)
	}
}

// A .lrc file added, changed or removed later is noticed (#272).
func TestLyricsFileChanges(t *testing.T) {
	for _, watch := range []bool{false, true} {
		pool, music := testPool(t), t.TempDir()
		song, other := filepath.Join(music, "a.mp3"), filepath.Join(music, "b.mp3")
		put(t, song, taggedMP3("T", "A", "B", "one"))
		put(t, other, taggedMP3("U", "A", "B", "two"))
		notice := sidecarRun(t, pool, t.TempDir(), music, watch)
		has := func(want string) func() bool {
			return func() bool {
				var got sql.NullString
				if err := pool.QueryRow("SELECT (SELECT text FROM song_lyrics WHERE song_id = s.id) FROM songs s WHERE path = ?", song).Scan(&got); err != nil {
					t.Fatal(err)
				}
				return got.String == want
			}
		}
		lrc := filepath.Join(music, "a.LRC")
		put(t, lrc, []byte("[00:01.00]a"))
		notice("added", has("[00:01.00]a"))
		put(t, lrc, []byte("[00:01.00]changed"))
		notice("changed", has("[00:01.00]changed"))
		if err := os.Remove(lrc); err != nil {
			t.Fatal(err)
		}
		notice("removed", has(""))
		if n := count(t, pool, "SELECT COUNT(*) FROM song_lyrics"); n != 0 {
			t.Errorf("watch=%v: another song got the lyrics", watch)
		}
	}
}

func TestChooseLyrics(t *testing.T) {
	v := func(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }
	for _, c := range [][3]string{
		{"tag", "", "tag"}, {"", "file", "file"}, {"", "", ""}, {"tag", "file", "tag"},
		{"tag", "[00:01]file", "[00:01]file"}, {"[00:01]tag", "[00:01]file", "[00:01]tag"}, {"[00:01]tag", "file", "[00:01]tag"},
	} {
		if got := chooseLyrics(v(c[0]), v(c[1])); got.String != c[2] {
			t.Errorf("tag %q, file %q: %q, want %q", c[0], c[1], got.String, c[2])
		}
	}
}

// The limits for covers hold for lyrics files: inside the music folders, regular
// files, bounded size. Old encodings are read.
func TestLyricsFileLimitsAndEncodings(t *testing.T) {
	music, outside := t.TempDir(), t.TempDir()
	put(t, filepath.Join(outside, "secret"), []byte("secret"))
	mustSymlink(t, filepath.Join(outside, "secret"), filepath.Join(music, "out.lrc"))
	put(t, filepath.Join(music, "big.lrc"), make([]byte, maxLyricsBytes+1))
	put(t, filepath.Join(music, "utf16.lrc"), []byte("\xff\xfe\xfc\x00b\x00"))
	put(t, filepath.Join(music, "latin.lrc"), []byte("\xfcb"))
	put(t, filepath.Join(music, "bom.lrc"), []byte("\xef\xbb\xbfüb"))
	for name, want := range map[string]string{"out": "", "big": "", "none": "", "utf16": "üb", "latin": "üb", "bom": "üb"} {
		if got := fileLyrics([]string{music}, filepath.Join(music, name+".flac")); got.String != want || got.Valid != (want != "") {
			t.Errorf("%s: %q, want %q", name, got.String, want)
		}
	}
}
