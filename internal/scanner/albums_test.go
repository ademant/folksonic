package scanner

import (
	"database/sql"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/tsirysndr/tinysonic/internal/db"
)

// tagged is an MP3 with the given text frames; "TXXX:Name" is a user text
// frame. Several values are separated by NUL. The audio is the title.
func tagged(frames ...string) []byte {
	var list [][]byte
	audio := ""
	for i := 0; i < len(frames); i += 2 {
		id, value := frames[i], frames[i+1]
		if name, ok := strings.CutPrefix(id, "TXXX:"); ok {
			id, value = "TXXX", name+"\x00"+value
		}
		if id == "TIT2" {
			audio = value
		}
		list = append(list, id3Frame(id, append([]byte{0}, value...)))
	}
	return append(mp3WithID3(list...), audio...)
}

// albumsOf lists the albums as "artist/title/year: songs", sorted.
func albumsOf(t *testing.T, pool *sql.DB) []string {
	t.Helper()
	rows, err := pool.Query(`SELECT a.artist || '/' || a.title || '/' || a.year || ': ' ||
		(SELECT group_concat(title, ' ' ORDER BY title) FROM songs WHERE album_id = a.id) FROM albums a`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s sql.NullString
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s.String)
	}
	sort.Strings(out)
	return out
}

const (
	relA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	relB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

// Which songs form an album, whatever the order they are read in (#271).
func TestAlbumGrouping(t *testing.T) {
	type files map[string][]byte
	f := func(title, artist, album, year string, more ...string) []byte {
		return tagged(append([]string{"TIT2", title, "TPE1", artist, "TALB", album, "TYER", year}, more...)...)
	}
	for name, c := range map[string]struct {
		files files
		want  []string
	}{
		"year does not split": {files{"a": f("1", "A", "T", "2001"), "b": f("2", "A", "T", "2002"), "c": f("3", "A", "t", "2002")}, []string{"A/T/2002: 1 2 3"}},
		"compilation tag, years and folders differ": {
			files{"x/a": f("1", "A", "T", "1990", "TCMP", "1"), "y/b": f("2", "B", "T", "1995", "TCMP", "1")}, []string{"Various Artists/T/1990: 1 2"}},
		"one folder, no tag":              {files{"a": f("1", "A", "T", "2000"), "b": f("2", "B", "T", "2000"), "c": f("3", "C", "T", "2000")}, []string{"Various Artists/T/2000: 1 2 3"}},
		"one folder, artist copied":       {files{"a": f("1", "A", "T", "2000", "TPE2", "A"), "b": f("2", "B", "T", "2000", "TPE2", "B")}, []string{"Various Artists/T/2000: 1 2"}},
		"two folders, same title":         {files{"x/a": f("1", "A", "T", "2000"), "y/b": f("2", "B", "T", "2000")}, []string{"A/T/2000: 1", "B/T/2000: 2"}},
		"two compilations, same title":    {files{"x/a": f("1", "A", "T", "2000"), "x/b": f("2", "B", "T", "2000"), "y/c": f("3", "A", "T", "2000"), "y/d": f("4", "B", "T", "2000")}, []string{"Various Artists/T/2000: 1 2", "Various Artists/T/2000: 3 4"}},
		"two discs by one artist":         {files{"CD1/a": f("1", "A", "T", "2000"), "CD2/b": f("2", "A", "T", "2000")}, []string{"A/T/2000: 1 2"}},
		"guest named in the album artist": {files{"a": f("1", "A", "T", "2000", "TPE2", "A"), "b": f("2", "A feat. B", "T", "2000", "TPE2", "A"), "c": f("3", "C", "T", "2000")}, []string{"A/T/2000: 1 2 3"}},
		"two releases":                    {files{"x/a": f("1", "A", "T", "2000", "TXXX:MusicBrainz Album Id", relA), "y/b": f("2", "A", "T", "2000", "TXXX:MusicBrainz Album Id", relB)}, []string{"A/T/2000: 1", "A/T/2000: 2"}},
		"release on some files":           {files{"a": f("1", "A", "T", "2000", "TXXX:MusicBrainz Album Id", relA), "b": f("2", "A", "T", "2000")}, []string{"A/T/2000: 1 2"}},
		"file without one goes with its folder": {files{"x/a": f("1", "A", "T", "2000", "TXXX:MusicBrainz Album Id", relA), "x/b": f("2", "A", "T", "2000", "TXXX:MusicBrainz Album Id", relA),
			"y/c": f("3", "A", "T", "2000", "TXXX:MusicBrainz Album Id", relB), "y/d": f("4", "A", "T", "2000")}, []string{"A/T/2000: 1 2", "A/T/2000: 3 4"}},
		"no album tag": {files{"a": tagged("TIT2", "1", "TPE1", "A"), "b": tagged("TIT2", "2", "TPE1", "B"), "c": tagged("TIT2", "3", "TPE1", "B")}, []string{"A/Unknown Album/0: 1", "B/Unknown Album/0: 2 3"}},
	} {
		for round := range 4 {
			pool, music := testPool(t), t.TempDir()
			ix := newIndexer(pool, []string{music}, t.TempDir(), nil, &Progress{})
			names := make([]string, 0, len(c.files))
			for n, data := range c.files {
				names = append(names, n)
				put(t, filepath.Join(music, n+".mp3"), data)
			}
			sort.Strings(names)
			rand.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
			for _, n := range names {
				if _, _, err := ix.process(filepath.Join(music, n+".mp3")); err != nil {
					t.Fatal(err)
				}
			}
			if err := ix.retags.settle(pool); err != nil {
				t.Fatal(err)
			}
			if got := albumsOf(t, pool); !slices.Equal(got, c.want) {
				t.Errorf("%s (round %d, read %v):\n got %q\nwant %q", name, round, names, got, c.want)
			}
		}
	}
}

// A file added or removed later changes the album, not its ID, and the star
// stays.
func TestAlbumKeepsItsID(t *testing.T) {
	pool, music, p := testPool(t), t.TempDir(), &Progress{}
	a, b := filepath.Join(music, "x/a.mp3"), filepath.Join(music, "x/b.mp3")
	put(t, a, tagged("TIT2", "1", "TPE1", "A", "TALB", "T"))
	numbered(t, music, 3)
	mustScan(t, pool, p, music)
	mustExec(t, pool, "INSERT INTO users (id, username, role, status, created_at) VALUES (1, 'u', 'user', 'active', '2026-01-01T00:00:00Z')")
	album := func() (id, artist string) {
		t.Helper()
		if err := pool.QueryRow("SELECT id, artist FROM albums WHERE title = 'T'").Scan(&id, &artist); err != nil {
			t.Fatal(err)
		}
		return id, artist
	}
	id, _ := album()
	mustExec(t, pool, "INSERT INTO starred (user_id, id, starred_at) VALUES (1, ?, '2026-01-01T00:00:00Z')", id)
	check := func(what, artist string) {
		t.Helper()
		mustScan(t, pool, p, music)
		if got, by := album(); got != id || by != artist {
			t.Fatalf("%s: %s by %s, want %s by %s", what, got, by, id, artist)
		}
		if count(t, pool, "SELECT COUNT(*) FROM starred WHERE id = ?", id) != 1 {
			t.Fatalf("%s: the star is gone", what)
		}
	}
	put(t, b, tagged("TIT2", "2", "TPE1", "B", "TALB", "T"))
	check("song added", variousArtists)
	move(t, filepath.Join(music, "x"), filepath.Join(music, "renamed"))
	check("folder renamed", variousArtists)
	if err := os.Remove(filepath.Join(music, "renamed/a.mp3")); err != nil {
		t.Fatal(err)
	}
	check("song removed", "B")
	if n := count(t, pool, "SELECT COUNT(*) FROM artists WHERE name IN ('A', 'Various Artists')"); n != 0 {
		t.Errorf("%d unused artists left", n)
	}
}

// A renamed folder keeps its compilation through the watcher too.
func TestWatcherKeepsMovedCompilation(t *testing.T) {
	pool, music, p := testPool(t), t.TempDir(), &Progress{}
	for i, artist := range []string{"A", "B", "C", "D"} {
		put(t, filepath.Join(music, "x", artist+".mp3"), tagged("TIT2", fmt.Sprint(i), "TPE1", artist, "TALB", "T"))
	}
	numbered(t, music, 2)
	mustScan(t, pool, p, music)
	hashAll(t, pool)
	var id string
	if err := pool.QueryRow("SELECT id FROM albums WHERE title = 'T'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	startWatcher(t, pool, t.TempDir(), p, music)
	move(t, filepath.Join(music, "x"), filepath.Join(music, "y"))
	waitFor(t, "the songs", func() bool {
		return count(t, pool, "SELECT COUNT(*) FROM songs WHERE mtime > 0 AND album_id = ? AND path LIKE ?", id, filepath.Join(music, "y")+"/%") == 4
	})
	time.Sleep(2 * testGrace)
	if got := albumsOf(t, pool); !slices.Contains(got, "Various Artists/T/0: 0 1 2 3") || len(got) != 3 {
		t.Fatalf("%q", got)
	}
}

// Artists of songs and of albums are rows of their own, with their own
// MusicBrainz IDs (#263).
func TestCompilationArtists(t *testing.T) {
	pool, music, p := testPool(t), t.TempDir(), &Progress{}
	song := filepath.Join(music, "a.mp3")
	put(t, song, tagged("TIT2", "1", "TPE1", "Alice", "TPE2", "Various Artists", "TALB", "T",
		"TXXX:MusicBrainz Artist Id", relA, "TXXX:MusicBrainz Album Artist Id", relB))
	numbered(t, music, 2)
	mustScan(t, pool, p, music)
	get := func(q string) (out string) {
		t.Helper()
		if err := pool.QueryRow(q).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := get("SELECT a.name || ' ' || a.mbid FROM songs s JOIN artists a ON a.id = s.artist_id WHERE s.title = '1'"); got != "Alice "+relA {
		t.Errorf("song artist: %s", got)
	}
	if got := get("SELECT a.name || ' ' || a.mbid FROM albums l JOIN artists a ON a.id = l.artist_id WHERE l.title = 'T'"); got != "Various Artists "+relB {
		t.Errorf("album artist: %s", got)
	}
	if err := os.Remove(song); err != nil {
		t.Fatal(err)
	}
	mustScan(t, pool, p, music)
	if n := count(t, pool, "SELECT COUNT(*) FROM artists"); n != 1 {
		t.Errorf("%d artists left, want 1", n)
	}
}

// All values are stored in tag order, the first one is the single value, and a
// star on the name that several values were joined to follows (#265, #292).
func TestSeveralArtistsAndGenres(t *testing.T) {
	pool, music, p := testPool(t), t.TempDir(), &Progress{}
	song := filepath.Join(music, "a.mp3")
	put(t, song, tagged("TIT2", "1", "TPE1", "SantanaJuanes", "TALB", "T", "TCON", "FolkWaltz"))
	numbered(t, music, 2)
	mustScan(t, pool, p, music)
	mustExec(t, pool, "INSERT INTO users (id, username, role, status, created_at) VALUES (1, 'u', 'user', 'active', '2026-01-01T00:00:00Z')")
	mustExec(t, pool, "INSERT INTO starred (user_id, id, starred_at) SELECT 1, id, '2026-01-01T00:00:00Z' FROM artists WHERE name = 'SantanaJuanes'")
	albumID := idOfAlbum(t, pool, "T")
	put(t, song, tagged("TIT2", "1", "TPE1", "Santana\x00Juanes\x00santana", "TALB", "T", "TCON", "Folk\x0098\x00(31)"))
	mustScan(t, pool, p, music)
	var artist, genre, artists, genres string
	if err := pool.QueryRow(`SELECT artist, genre,
		(SELECT group_concat(a.name, ',' ORDER BY position) FROM song_artists l JOIN artists a ON a.id = l.artist_id WHERE song_id = s.id),
		(SELECT group_concat(genre, ',' ORDER BY position) FROM song_genres WHERE song_id = s.id) FROM songs s WHERE title = '1'`).Scan(&artist, &genre, &artists, &genres); err != nil {
		t.Fatal(err)
	}
	if artist != "Santana" || artists != "Santana,Juanes" || genre != "Folk" || genres != "Folk,"+id3Genres[98]+","+id3Genres[31] {
		t.Errorf("%q %q %q %q", artist, artists, genre, genres)
	}
	if starsOf(t, pool, "artists", "Santana", "name") != 1 || count(t, pool, "SELECT COUNT(*) FROM starred") != 1 {
		t.Error("the star did not follow")
	}
	if idOfAlbum(t, pool, "T") != albumID {
		t.Error("the album has another ID")
	}
}

func idOfAlbum(t *testing.T, pool *sql.DB, title string) (id string) {
	t.Helper()
	if err := pool.QueryRow("SELECT id FROM albums WHERE title = ?", title).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestTagValuesID3(t *testing.T) {
	utf := func(order binary.AppendByteOrder, bom bool, s string) []byte {
		var b []byte
		if bom {
			b = order.AppendUint16(b, 0xFEFF)
		}
		for _, u := range utf16.Encode([]rune(s)) {
			b = order.AppendUint16(b, u)
		}
		return b
	}
	tag := func(version byte, id string, body []byte) []byte {
		size := binary.BigEndian.AppendUint32(nil, uint32(len(body)))
		if version == 4 {
			size = []byte{0, 0, byte(len(body) >> 7), byte(len(body) & 0x7f)}
		}
		frame := slices.Concat([]byte(id), size, []byte{0, 0}, body)
		if version == 2 {
			frame = slices.Concat([]byte(id), size[1:], body)
		}
		n := len(frame)
		return slices.Concat([]byte{'I', 'D', '3', version, 0, 0, 0, 0, byte(n >> 7), byte(n & 0x7f)}, frame, []byte("audio"))
	}
	long := strings.Repeat("x", 300)
	for name, c := range map[string]struct {
		data []byte
		want []string
	}{
		"latin1":             {tag(3, "TPE1", []byte("\x00Jos\xe9\x00B\x00")), []string{"José", "B"}},
		"utf16 le":           {tag(3, "TPE1", append([]byte{1}, utf(binary.LittleEndian, true, "É\x00B\x00C")...)), []string{"É", "B", "C"}},
		"utf16, each a mark": {tag(3, "TPE1", slices.Concat([]byte{1}, utf(binary.LittleEndian, true, "É\x00"), utf(binary.LittleEndian, true, "B"))), []string{"É", "B"}},
		"utf16 be":           {tag(4, "TPE1", append([]byte{2}, utf(binary.BigEndian, false, "É\x00B")...)), []string{"É", "B"}},
		"utf8":               {tag(4, "TPE1", []byte("\x03É\x00\x00B\x00")), []string{"É", "B"}},
		"v2.2":               {tag(2, "TP1", []byte("\x00A\x00B")), []string{"A", "B"}},
		"over 127 bytes":     {tag(4, "TPE1", []byte("\x03"+long+"\x00B")), []string{long, "B"}},
		"one, with slash":    {tag(4, "TPE1", []byte("\x03AC/DC")), []string{"AC/DC"}},
		"one, with and":      {tag(3, "TPE1", []byte("\x00Simon & Garfunkel; X")), []string{"Simon & Garfunkel; X"}},
		"unknown encoding":   {tag(4, "TPE1", []byte("\x09A\x00B")), nil},
		"frame past the tag": {[]byte("ID3\x03\x00\x00\x00\x00\x00\x14TPE1\x00\x00\x40\x00\x00\x00\x00A\x00B......"), nil},
	} {
		got := readTagValues(writeFile(t, "a.mp3", c.data), "mp3")["ARTIST"]
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
		for n := range min(len(c.data), 60) { // cut anywhere: no panic
			readTagValues(writeFile(t, "b.mp3", c.data[:n]), "mp3")
		}
	}
}

func TestTagValuesOtherFormats(t *testing.T) {
	data := func(s string) []byte { return mp4Box("data", []byte("\x00\x00\x00\x01\x00\x00\x00\x00"+s)) }
	free := func(name string, values ...string) []byte {
		b := slices.Concat(mp4Box("mean", []byte("\x00\x00\x00\x00com.apple.iTunes")), mp4Box("name", []byte("\x00\x00\x00\x00"+name)))
		for _, v := range values {
			b = append(b, data(v)...)
		}
		return mp4Box("----", b)
	}
	ilst := mp4Box("ilst", mp4Box("\xa9ART", data("Bob"), data("Carol")), mp4Box("\xa9gen", data("Folk"), data("Waltz")), mp4Box("cpil", data("\x01")), free("ARTISTS", "Bob", "Carol"))
	m4a := slices.Concat(mp4Box("ftyp", []byte("M4A \x00\x00\x00\x00")), mp4Box("moov", mp4Box("udta", mp4Box("meta", []byte{0, 0, 0, 0}, ilst))))
	comments := []string{"ARTIST=Bob", "ARTIST=Carol", "GENRE=Folk", "genre=Waltz", "GENRE=folk", "COMPILATION=1", "ARTISTS=Bob", "ARTISTS=Carol"}
	ogg := slices.Concat(oggPage(2, []byte("OpusHead\x01")), oggPage(0, append([]byte("OpusTags"), vorbisBlock(comments...)...)))
	for name, b := range map[string][]byte{"a.flac": flacWithComments(comments...), "a.opus": ogg, "a.m4a": m4a} {
		v := readTagValues(writeFile(t, name, b), strings.TrimPrefix(filepath.Ext(name), "."))
		for _, f := range []string{"ARTIST", "ARTISTS"} {
			if !slices.Equal(v[f], []string{"Bob", "Carol"}) {
				t.Errorf("%s: %s %q", name, f, v[f])
			}
		}
		if !slices.Equal(v["GENRE"], []string{"Folk", "Waltz"}) || !v.compilation() {
			t.Errorf("%s: genres %q, compilation %v", name, v["GENRE"], v.compilation())
		}
	}
}

// Covers that no song shows any more go, other files in the folder stay.
func TestUnusedCoversAreRemoved(t *testing.T) {
	pool, music, covers := testPool(t), t.TempDir(), t.TempDir()
	put(t, filepath.Join(music, "a.mp3"), taggedMP3("a", "A", "B", "one"))
	put(t, filepath.Join(music, "cover.jpg"), []byte(testJPG+"1"))
	old := "al-" + strings.Repeat("0", 32)
	for _, n := range []string{old + ".jpg", "sized/" + old + ".128.10.99.jpg", "mine.jpg", "sized/mine.jpg"} {
		put(t, filepath.Join(covers, n), []byte(testJPG))
	}
	if _, err := Scan(pool, []string{music}, covers, nil, &Progress{}); err != nil {
		t.Fatal(err)
	}
	var cover string
	if err := pool.QueryRow("SELECT cover_art FROM albums").Scan(&cover); err != nil {
		t.Fatal(err)
	}
	sized := "sized/" + strings.TrimSuffix(cover, ".jpg") + ".128.10.99.png"
	put(t, filepath.Join(covers, sized), nil)
	if _, err := Scan(pool, []string{music}, covers, nil, &Progress{}); err != nil {
		t.Fatal(err)
	}
	var left []string
	_ = filepath.WalkDir(covers, func(p string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			rel, _ := filepath.Rel(covers, p)
			left = append(left, rel)
		}
		return nil
	})
	want := []string{cover, "mine.jpg", "sized/mine.jpg", sized}
	sort.Strings(want)
	sort.Strings(left)
	if !slices.Equal(left, want) {
		t.Fatalf("%q, want %q", left, want)
	}
}

// An existing library keeps its album IDs and stars through the migration and the
// scan after it: albums split by year are joined, and a MusicBrainz ID stored for
// the wrong artist is gone (#263, #271).
func TestMigrateAlbums(t *testing.T) {
	path, music := filepath.Join(t.TempDir(), "t.db"), t.TempDir()
	pool, err := db.Init(path)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(music, "x/a.mp3"), tagged("TIT2", "1", "TPE1", "A", "TPE2", "VA", "TALB", "T", "TYER", "2000", "TXXX:MusicBrainz Artist Id", relA))
	put(t, filepath.Join(music, "x/b.mp3"), tagged("TIT2", "2", "TPE1", "B", "TPE2", "VA", "TALB", "T", "TYER", "2000"))
	put(t, filepath.Join(music, "x/c.mp3"), tagged("TIT2", "3", "TPE1", "B", "TPE2", "VA", "TALB", "T", "TYER", "2001"))
	mustScan(t, pool, &Progress{}, music)
	var version int
	if err := pool.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	// The library as the version before left it.
	for _, q := range []string{
		"INSERT INTO albums (id, title, artist, artist_id, year) SELECT 'al-2000', title, artist, artist_id, 2000 FROM albums",
		"INSERT INTO albums (id, title, artist, artist_id, year) SELECT 'al-2001', title, artist, artist_id, 2001 FROM albums LIMIT 1",
		"UPDATE songs SET album_id = 'al-' || year",
		"DELETE FROM albums WHERE id NOT IN ('al-2000', 'al-2001')",
		"UPDATE artists SET mbid = CASE name WHEN 'VA' THEN '" + relA + "' END",
		"DROP TRIGGER songs_links_ai", "DROP TRIGGER albums_links_ai",
		"DROP TABLE song_genres", "DROP TABLE song_artists", "DROP TABLE album_artists",
		"UPDATE songs SET album_group = NULL, album_artists = NULL", "UPDATE albums SET group_key = NULL",
		"INSERT INTO users (id, username, role, status, created_at) VALUES (1, 'u', 'user', 'active', '2026-01-01T00:00:00Z')",
		"INSERT INTO starred (user_id, id, starred_at) VALUES (1, 'al-2001', '2026-01-01T00:00:00Z')",
		fmt.Sprintf("PRAGMA user_version = %d", version-1),
	} {
		mustExec(t, pool, q)
	}
	pool.Close()
	if pool, err = db.Init(path); err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if n := count(t, pool, "SELECT (SELECT COUNT(*) FROM song_artists) * 10 + (SELECT COUNT(*) FROM album_artists)"); n != 32 {
		t.Errorf("links after the migration: %d, want 3 songs and 2 albums", n)
	}
	mustScan(t, pool, &Progress{}, music)
	if got := albumsOf(t, pool); !slices.Equal(got, []string{"VA/T/2000: 1 2 3"}) || idOfAlbum(t, pool, "T") != "al-2000" {
		t.Errorf("%q with ID %s", got, idOfAlbum(t, pool, "T"))
	}
	if count(t, pool, "SELECT COUNT(*) FROM starred WHERE id = 'al-2000'") != 1 {
		t.Error("the star of the joined album is gone")
	}
	if count(t, pool, "SELECT COUNT(*) FROM artists WHERE name = 'VA' AND mbid IS NULL") != 1 || count(t, pool, "SELECT COUNT(*) FROM artists WHERE name = 'A' AND mbid = ?", relA) != 1 {
		t.Error("MusicBrainz IDs are not with their artists")
	}
}
