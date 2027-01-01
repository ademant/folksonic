package scanner

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"database/sql"
)

// taggedMP3 is an MP3 whose audio is just the given text.
func taggedMP3(title, artist, album, audio string) []byte {
	text := func(s string) []byte { return append([]byte{0}, s...) }
	body := bytes.Join([][]byte{id3Frame("TIT2", text(title)), id3Frame("TPE1", text(artist)), id3Frame("TALB", text(album))}, nil)
	n := len(body)
	b := append([]byte{'I', 'D', '3', 3, 0, 0, byte(n >> 21 & 0x7f), byte(n >> 14 & 0x7f), byte(n >> 7 & 0x7f), byte(n & 0x7f)}, body...)
	return append(b, "audio "+audio...)
}

func put(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func move(t *testing.T, from, to string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

// idAt is the ID of the song at path, empty when there is none.
func idAt(t *testing.T, pool *sql.DB, path string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow("SELECT id FROM songs WHERE path = ?", path).Scan(&id); err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	return id
}

func hashAll(t *testing.T, pool *sql.DB) {
	t.Helper()
	if err := HashPending(context.Background(), pool, &Progress{}); err != nil {
		t.Fatal(err)
	}
}

// numbered fills dir with n more songs, so that single losses are no mass
// removal.
func numbered(t *testing.T, dir string, n int) {
	t.Helper()
	for i := range n {
		put(t, filepath.Join(dir, fmt.Sprintf("n%d.mp3", i)), taggedMP3(fmt.Sprint("N", i), "N", "N", fmt.Sprint(dir, i)))
	}
}

// A file that is renamed, moved or both, also with new tags, keeps its ID and
// with it all user data (#282).
func TestMovedFileKeepsItsSong(t *testing.T) {
	for _, hashed := range []bool{true, false} {
		for name, c := range map[string]struct {
			to     string
			retag  bool
			needed bool // only the hash can tell
		}{
			"rename":            {to: "x/01 - a.mp3"},
			"other folder":      {to: "y/z/a.mp3"},
			"rename and retag":  {to: "y/b.mp3", retag: true, needed: true},
			"whole folder name": {to: "x2/a.mp3"},
		} {
			if c.needed && !hashed {
				continue
			}
			t.Run(fmt.Sprintf("%s/hashed=%v", name, hashed), func(t *testing.T) {
				pool, music := testPool(t), t.TempDir()
				from, to := filepath.Join(music, "x/a.mp3"), filepath.Join(music, c.to)
				put(t, from, taggedMP3("Old", "A", "B", "one"))
				numbered(t, music, 3)
				var p Progress
				mustScan(t, pool, &p, music)
				if hashed {
					hashAll(t, pool)
				}
				addUserData(t, pool)
				before, id := userData(t, pool), idAt(t, pool, from)
				evicted := map[string]bool{}
				p.SetSongChanged(func(id string) { evicted[id] = true })

				move(t, from, to)
				if c.retag {
					put(t, to, taggedMP3("New", "A2", "B2", "one"))
				}
				st := mustScan(t, pool, &p, music)
				if got := idAt(t, pool, to); got != id {
					t.Fatalf("song at the new path is %q, want %q (%+v)", got, id, st)
				}
				if got := userData(t, pool); got != before || st.Pruned != 0 || st.Inserted != 0 {
					t.Fatalf("user data %v, want %v; %+v", got, before, st)
				}
				if !evicted[id] {
					t.Error("the cached path was not dropped")
				}
				if c.retag && count(t, pool, "SELECT COUNT(*) FROM songs WHERE id = ? AND title = 'New'", id) != 1 {
					t.Error("the new tags were not read")
				}
			})
		}
	}
}

func TestWatcherKeepsMovedSongs(t *testing.T) {
	pool, music := testPool(t), t.TempDir()
	a, b := filepath.Join(music, "x/a.mp3"), filepath.Join(music, "x/b.mp3")
	put(t, a, taggedMP3("A", "A", "B", "one"))
	put(t, b, taggedMP3("B", "A", "B", "two"))
	numbered(t, music, 3)
	var p Progress
	mustScan(t, pool, &p, music)
	hashAll(t, pool)
	addUserData(t, pool)
	before, idA, idB := userData(t, pool), idAt(t, pool, a), idAt(t, pool, b)
	startWatcher(t, pool, t.TempDir(), &p, music)

	// A file with new name and tags, then a whole folder.
	a2 := filepath.Join(music, "x/01 a.mp3")
	move(t, a, a2)
	put(t, a2, taggedMP3("A new", "A", "B", "one"))
	waitFor(t, "the renamed file", func() bool {
		return count(t, pool, "SELECT COUNT(*) FROM songs WHERE id = ? AND path = ? AND title = 'A new'", idA, a2) == 1
	})
	move(t, filepath.Join(music, "x"), filepath.Join(music, "y"))
	waitFor(t, "the renamed folder", func() bool {
		return idAt(t, pool, filepath.Join(music, "y/01 a.mp3")) == idA && idAt(t, pool, filepath.Join(music, "y/b.mp3")) == idB
	})
	time.Sleep(3 * testGrace) // the old paths are dealt with
	after := userData(t, pool)
	after[0]-- // the probe file
	if after != before {
		t.Fatalf("user data %v, want %v", after, before)
	}
}

// A copy is a new song; a new file at the path a song moved away from gets its
// own ID and leaves the moved song alone.
func TestCopyAndReusedPathAreNewSongs(t *testing.T) {
	pool, music := testPool(t), t.TempDir()
	a, b, c := filepath.Join(music, "a.mp3"), filepath.Join(music, "b.mp3"), filepath.Join(music, "c.mp3")
	put(t, a, taggedMP3("A", "A", "B", "one"))
	numbered(t, music, 3)
	var p Progress
	mustScan(t, pool, &p, music)
	hashAll(t, pool)
	addUserData(t, pool)
	id := idAt(t, pool, a)

	put(t, c, taggedMP3("A", "A", "B", "one"))
	mustScan(t, pool, &p, music)
	if idAt(t, pool, a) != id || idAt(t, pool, c) == id || idAt(t, pool, c) == "" {
		t.Fatal("the copy is not a song of its own")
	}
	if err := os.Remove(c); err != nil {
		t.Fatal(err)
	}
	mustScan(t, pool, &p, music)

	// Moved and replaced between two scans.
	move(t, a, b)
	put(t, a, taggedMP3("Other", "A", "B", "another one"))
	mustScan(t, pool, &p, music)
	if got := idAt(t, pool, b); got != id {
		t.Fatalf("moved song is %q, want %q", got, id)
	}
	if got := idAt(t, pool, a); got == id || got == "" {
		t.Fatalf("new file at the old path is %q", got)
	}
	if n := count(t, pool, "SELECT COUNT(*) FROM starred WHERE id = ?", id); n != 1 {
		t.Fatal("the star is gone")
	}
	// The new song's ID is stable too.
	other := idAt(t, pool, a)
	mustScan(t, pool, &p, music)
	if idAt(t, pool, a) != other {
		t.Fatal("the ID changed with a rescan")
	}
}

// Files renumbered over each other's names all keep their songs.
func TestRenumberedFilesKeepTheirSongs(t *testing.T) {
	pool, music := testPool(t), t.TempDir()
	at := func(i int) string { return filepath.Join(music, fmt.Sprintf("%02d.mp3", i)) }
	for i := 1; i <= 5; i++ {
		put(t, at(i), taggedMP3(fmt.Sprint(i), "A", "B", fmt.Sprint("track ", i)))
	}
	var p Progress
	mustScan(t, pool, &p, music)
	hashAll(t, pool)
	want := map[int]string{}
	for i := 1; i <= 5; i++ {
		want[i] = idAt(t, pool, at(i))
	}
	for i := 5; i >= 1; i-- {
		move(t, at(i), at(i+1))
	}
	// Mtimes differ, as they would for real tracks.
	for i := 2; i <= 6; i++ {
		when := time.Now().Add(-time.Duration(i) * time.Hour)
		if err := os.Chtimes(at(i), when, when); err != nil {
			t.Fatal(err)
		}
	}
	mustScan(t, pool, &p, music)
	for i := 1; i <= 5; i++ {
		if got := idAt(t, pool, at(i+1)); got != want[i] {
			t.Errorf("track %d is %q, want %q", i, got, want[i])
		}
	}
}

// Of two identical missing files the one with the same name is taken; without
// one, the file is a new song.
func TestIdenticalMissingFilesAreMatchedByName(t *testing.T) {
	pool, music := testPool(t), t.TempDir()
	a, b := filepath.Join(music, "x/a.mp3"), filepath.Join(music, "x/b.mp3")
	put(t, a, taggedMP3("T", "A", "B", "same"))
	put(t, b, taggedMP3("T", "A", "B", "same"))
	numbered(t, music, 5)
	var p Progress
	mustScan(t, pool, &p, music)
	hashAll(t, pool)
	idA, idB := idAt(t, pool, a), idAt(t, pool, b)
	move(t, b, filepath.Join(music, "y/b.mp3"))
	move(t, a, filepath.Join(music, "y/a.mp3"))
	mustScan(t, pool, &p, music)
	if idAt(t, pool, filepath.Join(music, "y/a.mp3")) != idA || idAt(t, pool, filepath.Join(music, "y/b.mp3")) != idB {
		t.Fatal("not matched by name")
	}
	move(t, filepath.Join(music, "y/a.mp3"), filepath.Join(music, "z/1.mp3"))
	if err := os.Remove(filepath.Join(music, "y/b.mp3")); err != nil {
		t.Fatal(err)
	}
	mustScan(t, pool, &p, music)
	if got := idAt(t, pool, filepath.Join(music, "z/1.mp3")); got == idA || got == idB || got == "" {
		t.Fatalf("an unclear match was taken: %q", got)
	}
}

// A copy on another disk does not take over the song of an unmounted one, but
// a song that was moved to another music folder keeps its ID (#270).
func TestMovesBetweenMusicFolders(t *testing.T) {
	pool, base := testPool(t), t.TempDir()
	disk, other := filepath.Join(base, "disk"), filepath.Join(base, "other")
	numbered(t, disk, 4)
	numbered(t, other, 4)
	var p Progress
	mustScan(t, pool, &p, disk, other)
	hashAll(t, pool)
	n0, n1 := filepath.Join(disk, "n0.mp3"), filepath.Join(disk, "n1.mp3")
	id0, id1 := idAt(t, pool, n0), idAt(t, pool, n1)

	move(t, n0, filepath.Join(other, "moved.mp3"))
	mustScan(t, pool, &p, disk, other)
	if got := idAt(t, pool, filepath.Join(other, "moved.mp3")); got != id0 {
		t.Fatalf("moved song is %q, want %q", got, id0)
	}

	data, err := os.ReadFile(n1)
	if err != nil {
		t.Fatal(err)
	}
	move(t, disk, disk+".away")
	if err := os.Mkdir(disk, 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(other, "n1.mp3"), data)
	mustScan(t, pool, &p, disk, other)
	if idAt(t, pool, n1) != id1 {
		t.Fatal("the copy took over the song of the unmounted disk")
	}
}

// After the whole library moved, its songs are in no configured folder.
func TestMovedLibraryKeepsItsSongs(t *testing.T) {
	pool, base := testPool(t), t.TempDir()
	old, now := filepath.Join(base, "old"), filepath.Join(base, "new")
	numbered(t, old, 30)
	var p Progress
	mustScan(t, pool, &p, old)
	addUserData(t, pool) // no hashes yet: size and mtime are enough
	before, id := userData(t, pool), idAt(t, pool, filepath.Join(old, "n7.mp3"))
	move(t, old, now)
	st := mustScan(t, pool, &p, now)
	if got := userData(t, pool); got != before || st.Inserted != 0 || len(p.BlockedRemovals()) != 0 {
		t.Fatalf("user data %v, want %v; %+v", got, before, st)
	}
	if idAt(t, pool, filepath.Join(now, "n7.mp3")) != id {
		t.Fatal("the songs were mixed up")
	}
}

// The hash covers the audio only, per format.
func TestMusicHash(t *testing.T) {
	flac := func(md5 byte, audio string, entries ...string) []byte {
		b := flacWithComments(entries...)
		for i := range 16 {
			b[8+18+i] = md5
		}
		return append(b, audio...)
	}
	mp4 := func(tags, audio string) []byte {
		box := func(name, body string) []byte {
			return append(binary.BigEndian.AppendUint32(nil, uint32(8+len(body))), name+body...)
		}
		return bytes.Join([][]byte{box("ftyp", "M4A \x00\x00\x00\x00"), box("moov", tags), box("mdat", audio)}, nil)
	}
	wav := func(tags, audio string) []byte {
		chunk := func(name, body string) []byte {
			b := append(binary.LittleEndian.AppendUint32([]byte(name), uint32(len(body))), body...)
			if len(body)%2 == 1 {
				b = append(b, 0)
			}
			return b
		}
		return bytes.Join([][]byte{[]byte("RIFF\x00\x00\x00\x00WAVE"), chunk("LIST", tags), chunk("data", audio)}, nil)
	}
	opus := func(tags, audio string) []byte {
		// Long tags end on another page, as in real files.
		return bytes.Join([][]byte{oggPage(2, []byte("OpusHead\x01")), oggPage(0, []byte("OpusTags"+tags)), oggPage(4, []byte(audio))}, nil)
	}
	v1 := append([]byte("TAG"), make([]byte, 125)...)
	ape := append([]byte("APETAGEX"), 0xD0, 7, 0, 0, 32, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)
	long := string(bytes.Repeat([]byte("x"), 700))
	for name, c := range map[string]struct{ a, retagged, other []byte }{
		"flac":             {flac(1, "x", "TITLE=a"), flac(1, "x", "TITLE="+long), flac(2, "x", "TITLE=a")},
		"flac without MD5": {flac(0, "one", "TITLE=a"), flac(0, "one", "TITLE="+long), flac(0, "two", "TITLE=a")},
		"mp3":              {taggedMP3("a", "b", "c", "one"), append(taggedMP3(long, "b", "c", "one"), v1...), taggedMP3("a", "b", "c", "two")},
		"mp3 with APE":     {taggedMP3("a", "b", "c", "one"), append(append(taggedMP3("a", "b", "c", "one"), ape...), v1...), taggedMP3("a", "b", "c", "two")},
		"m4a":              {mp4("a", "one"), mp4(long, "one"), mp4("a", "two")},
		"wav":              {wav("a", "one"), wav(long, "one"), wav("a", "two")},
		"opus":             {opus("a", "one"), opus(long, "one"), opus("a", "two")},
	} {
		var got [3]string
		for i, data := range [][]byte{c.a, c.retagged, c.other} {
			h, err := musicHash(context.Background(), writeFile(t, "f", data))
			if err != nil {
				t.Errorf("%s %d: %v", name, i, err)
			}
			got[i] = h
		}
		if got[0] != got[1] || got[0] == got[2] {
			t.Errorf("%s: %q, retagged %q, other audio %q", name, got[0], got[1], got[2])
		}
		// Damaged at any point: no panic, no endless loop.
		for n := range c.retagged {
			_, _ = musicHash(context.Background(), writeFile(t, "d", c.retagged[:n]))
			if n > 400 {
				break
			}
		}
	}
	for name, data := range map[string][]byte{
		"empty": {}, "text": []byte("hello"), "flac cut": []byte("fLaC\x00\x00"), "tag only": taggedMP3("a", "b", "c", "")[:41],
		"m4a box too long": []byte("\x00\x00\x00\x08ftyp\xff\xff\xff\xffmdat"),
	} {
		if h, err := musicHash(context.Background(), writeFile(t, "f", data)); err == nil {
			t.Errorf("%s: hash %q", name, h)
		}
	}
}

// A file without a hash is marked and not read again in each pass.
func TestHashPendingMarksFilesWithoutHash(t *testing.T) {
	pool, music := testPool(t), t.TempDir()
	put(t, filepath.Join(music, "a.mp3"), fakeAudio(""))
	put(t, filepath.Join(music, "b.mp3"), taggedMP3("a", "b", "c", "one"))
	var p Progress
	mustScan(t, pool, &p, music)
	hashAll(t, pool)
	if n := count(t, pool, "SELECT COUNT(*) FROM songs WHERE music_hash = ''"); n != 1 {
		t.Fatalf("%d songs marked, want 1", n)
	}
	if n := count(t, pool, "SELECT COUNT(*) FROM songs WHERE music_hash LIKE 'sha256:%'"); n != 1 {
		t.Fatalf("%d songs hashed, want 1", n)
	}
}
