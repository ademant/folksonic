package server

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"
)

// radioLibrary replaces the fixture's songs by albums×perAlbum songs, each
// album by its own artist unless artist is given. Song r<n> is on album
// n/perAlbum.
func radioLibrary(t *testing.T, albums, perAlbum int, artist string) (*State, int64) {
	t.Helper()
	s := pagingFixture(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.Pool.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec("DELETE FROM songs")
	for a := range albums {
		name := artist
		if name == "" {
			name = fmt.Sprintf("Artist %d", a)
		}
		arID, alID := "ar-r"+name, fmt.Sprintf("al-r%d", a)
		exec("INSERT OR IGNORE INTO artists (id, name, name_lower) VALUES (?, ?, ?)", arID, name, name)
		exec("INSERT INTO albums (id, title, artist, artist_id) VALUES (?, ?, ?, ?)", alID, alID, name, arID)
		exec(`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM n WHERE i+1 < ?)
			INSERT INTO songs (id, path, title, artist, artist_id, album, album_id, suffix, content_type)
			SELECT 'r'||(?+i), '/r'||(?+i), 'T', ?, ?, ?, ?, 'mp3', 'audio/mpeg' FROM n`,
			perAlbum, a*perAlbum, a*perAlbum, name, arID, alID, alID)
	}
	return s, userIDOf(t, s, "admin")
}

func openRadio(user int64, kind radioKind) *radioSession {
	return &radioSession{userID: user, kind: kind, seen: map[string]struct{}{}}
}

// nextSongs is getRadioSongs without the request around it.
func nextSongs(t *testing.T, s *State, sess *radioSession, count int) []string {
	t.Helper()
	songs, err := s.radioNext(context.Background(), sess, count, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(songs))
	for _, sg := range songs {
		out = append(out, sg.ID)
	}
	return out
}

func songNo(t *testing.T, id string) int {
	t.Helper()
	n, err := strconv.Atoi(id[1:])
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func setPlays(t *testing.T, s *State, user int64, from, to, plays int, last time.Time) {
	t.Helper()
	if _, err := s.Pool.Exec(`INSERT INTO play_counts (user_id, song_id, play_count, last_played_ms)
		SELECT ?, id, ?, ? FROM songs WHERE CAST(substr(id, 2) AS INTEGER) >= ? AND CAST(substr(id, 2) AS INTEGER) < ?`,
		user, plays, last.UnixMilli(), from, to); err != nil {
		t.Fatal(err)
	}
}

// lessPlayed hands out unplayed songs, not only reads them first (#290). Before,
// about half of the 200 songs had 20 plays.
func TestRadioLessPlayedHandsOutUnplayedSongs(t *testing.T) {
	s, user := radioLibrary(t, 100, 8, "")
	setPlays(t, s, user, 400, 800, 20, time.Now().Add(-48*time.Hour))
	often := 0
	for range 20 {
		for _, id := range nextSongs(t, s, openRadio(user, radioLessPlayed), 10) {
			if songNo(t, id) >= 400 {
				often++
			}
		}
	}
	if often > 10 {
		t.Fatalf("%d of 200 songs had 20 plays", often)
	}
}

func TestLessPlayedWeight(t *testing.T) {
	day := 24 * time.Hour
	never := lessPlayedWeight(0, false, 0)
	for _, c := range []struct {
		name         string
		more, lesser float64
	}{
		{"unplayed before played once", never, lessPlayedWeight(1, true, 999*day)},
		// The comparison is with the least played song, so 50 against 60 plays
		// is as clear as 0 against 10.
		{"fewer plays than others in a well-played pool", lessPlayedWeight(0, true, day) / 20, lessPlayedWeight(10, true, day)},
		{"equal counts, longer ago", lessPlayedWeight(3, true, 300*day), lessPlayedWeight(3, true, day)},
	} {
		if c.more <= c.lesser {
			t.Errorf("%s: %v <= %v", c.name, c.more, c.lesser)
		}
	}
	if w := lessPlayedWeight(1000, true, 0); w <= 0 {
		t.Errorf("a song is excluded: %v", w)
	}
}

// No neighbours from one album or artist, and at most 2 of an album in any 10,
// also across calls and when the pool starts again (#291).
func TestRadioSpreadsAlbumsAndArtists(t *testing.T) {
	for _, count := range []int{1, 5, 20} {
		s, user := radioLibrary(t, 10, 12, "")
		id := openRadio(user, radioRandom)
		var albums []int
		for len(albums) < 100 {
			got := nextSongs(t, s, id, count)
			if len(got) != count {
				t.Fatalf("count=%d: got %d songs", count, len(got))
			}
			for _, sid := range got {
				albums = append(albums, songNo(t, sid)/12)
			}
		}
		for i := range albums {
			if i > 0 && albums[i] == albums[i-1] {
				t.Fatalf("count=%d: neighbours from album %d at %d", count, albums[i], i)
			}
			// Towards the end of the pool only a few albums are left, and the
			// limit is the first rule to go.
			if i+10 > 80 {
				continue
			}
			n := 0
			for _, a := range albums[i : i+10] {
				if a == albums[i] {
					n++
				}
			}
			if n > radioAlbumMax {
				t.Fatalf("count=%d: album %d has %d of 10 songs: %v", count, albums[i], n, albums[i:i+10])
			}
		}
	}
}

// Songs by one artist, or on one album, still play completely.
func TestRadioPlaysAUniformPool(t *testing.T) {
	for name, albums := range map[string]int{"one artist": 4, "one album": 1} {
		s, user := radioLibrary(t, albums, 12/albums, "Solo")
		id := openRadio(user, radioRandom)
		seen := map[string]bool{}
		for range 3 {
			for _, sid := range nextSongs(t, s, id, 4) {
				seen[sid] = true
			}
		}
		if len(seen) != 12 {
			t.Errorf("%s: %d of 12 songs", name, len(seen))
		}
	}
}

// Songs played or skipped within the last hour wait until the others are used
// up, also in a new radio (#291).
func TestRadioHoldsBackJustPlayedSongs(t *testing.T) {
	s, user := radioLibrary(t, 10, 10, "")
	setPlays(t, s, user, 0, 15, 1, time.Now().Add(-10*time.Minute))
	setPlays(t, s, user, 15, 30, 1, time.Now().Add(-2*time.Hour))
	if _, err := s.Pool.Exec("INSERT INTO skip_events (user_id, song_id, skipped_ms) SELECT ?, id, ? FROM songs WHERE id IN ('r95','r96','r97','r98','r99')",
		user, time.Now().Add(-5*time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	id := openRadio(user, radioRandom)
	// 80 songs were not heard. Among the last few of them, all may be on the album
	// that just played; then a song heard lately is the better choice.
	for i, sid := range append(nextSongs(t, s, id, 50), nextSongs(t, s, id, 10)...) {
		if n := songNo(t, sid); n < 15 || n >= 95 {
			t.Fatalf("song %d of the radio, %s, was just heard", i, sid)
		}
	}
	if got := nextSongs(t, s, id, 40); len(got) != 40 {
		t.Fatalf("the held back songs are not played at the end: %d", len(got))
	}
}

// A batch is filled from the next round, which does not open with the songs
// that ended the last one; a pool smaller than the batch is returned once.
func TestRadioStartsAgainWithinABatch(t *testing.T) {
	s, user := radioLibrary(t, 6, 2, "")
	for range 30 {
		id := openRadio(user, radioRandom)
		first, second := nextSongs(t, s, id, 10), nextSongs(t, s, id, 10)
		if len(first) != 10 || len(second) != 10 {
			t.Fatalf("batches of %d and %d, want 10 and 10", len(first), len(second))
		}
		all := append(first, second...)
		for i := 1; i < len(all); i++ {
			if all[i] == all[i-1] {
				t.Fatalf("%s twice in a row", all[i])
			}
		}
		// Songs 11 and 12 end the first round.
		if round := all[:12]; len(unique(round)) != 12 {
			t.Fatalf("the first round repeats a song: %v", round)
		}
		if len(unique(second)) != 10 {
			t.Fatalf("a batch repeats a song: %v", second)
		}
		if got := nextSongs(t, s, openRadio(user, radioRandom), 50); len(got) != 12 || len(unique(got)) != 12 {
			t.Fatalf("a small pool gave %d songs", len(got))
		}
	}
}

func unique(list []string) map[string]bool {
	m := map[string]bool{}
	for _, v := range list {
		m[v] = true
	}
	return m
}

func TestRadioArtistNames(t *testing.T) {
	for in, want := range map[string]string{"Various Artists": "", "Unknown Artist": "", "": "", " Duo ": "duo"} {
		if got := radioArtist(in); got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
}
