package server

import (
	"net/url"
	"sort"
	"strings"
	"testing"

	"github.com/tsirysndr/tinysonic/internal/db"
)

// Folder 1 has albums One and Two, folder 2 has Three and a song of Two (#267).
func folderFixture(t *testing.T) *State {
	t.Helper()
	s := pagingFixture(t)
	for _, q := range []string{
		"UPDATE songs SET path = '/n/' || id || '.mp3' WHERE id IN ('so-4', 'so-5')",
		`INSERT INTO songs (id, path, title, artist, artist_id, album, album_id, genre, suffix, content_type, duration_ms, created_at)
			VALUES ('so-6', '/n/6.mp3', 'Кино', 'Les Bravo', 'ar-2', 'Two', 'al-2', 'Waltz', 'mp3', 'audio/mpeg', 1000, '2026-01-01T00:00:00Z')`,
		"INSERT INTO starred (user_id, id, starred_at) SELECT u.id, x.value, '2026-01-01' FROM users u, json_each('[\"so-1\",\"so-4\",\"al-1\",\"al-2\",\"al-3\",\"ar-1\",\"ar-2\"]') x WHERE u.username = 'admin'",
	} {
		if _, err := s.Pool.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	syncFolders(t, s, "/m=First", "/n=Second")
	return s
}

func syncFolders(t *testing.T, s *State, folders ...string) {
	t.Helper()
	var list []db.MusicFolder
	for _, f := range folders {
		path, name, _ := strings.Cut(f, "=")
		list = append(list, db.MusicFolder{Path: path, Name: name})
	}
	if err := db.SyncMusicFolders(t.Context(), s.Pool, list); err != nil {
		t.Fatal(err)
	}
}

func folderList(t *testing.T, s *State) string {
	t.Helper()
	var out []string
	for _, f := range call(t, s, "GET", "getMusicFolders", url.Values{}, nil).data["musicFolders"].(map[string]any)["musicFolder"].([]any) {
		m := f.(map[string]any)
		out = append(out, jsonNumber(m["id"])+"="+m["name"].(string))
	}
	return strings.Join(out, ",")
}

func jsonNumber(v any) string { return string('0' + rune(v.(float64))) }

func TestMusicFolderFilter(t *testing.T) {
	s := folderFixture(t)
	if got := folderList(t, s); got != "1=First,2=Second" {
		t.Errorf("getMusicFolders: %s", got)
	}
	user := call(t, s, "GET", "getUser", url.Values{}, nil).data["user"].(map[string]any)
	if got := user["folder"].([]any); len(got) != 2 || got[1] != 2.0 {
		t.Errorf("getUser folder: %v", got)
	}
	sorted := func(v any) string {
		list := ids(v)
		sort.Strings(list)
		return strings.Join(list, ",")
	}
	// Per endpoint: what the folders 1, 2 and the unknown 9 hold, and the total header.
	lists := []struct {
		name, endpoint, key, list string
		q                         url.Values
		total                     string
		want                      [3]string
	}{
		{"random", "getRandomSongs", "randomSongs", "song", url.Values{"size": {"50"}}, hdrTotal, [3]string{"so-1,so-2,so-3", "so-4,so-5,so-6", ""}},
		{"genre", "getSongsByGenre", "songsByGenre", "song", url.Values{"genre": {"Folk"}}, hdrTotal, [3]string{"so-1,so-2,so-3", "so-4,so-5", ""}},
		{"albums", "getAlbumList2", "albumList2", "album", url.Values{}, hdrTotal, [3]string{"al-1,al-2", "al-2,al-3", ""}},
		{"albums by year", "getAlbumList", "albumList", "album", url.Values{"type": {"byYear"}, "fromYear": {"2002"}, "toYear": {"2003"}}, hdrTotal, [3]string{"al-2", "al-2,al-3", ""}},
		{"starred songs", "getStarred2", "starred2", "song", url.Values{}, "", [3]string{"so-1", "so-4", ""}},
		{"starred albums", "getStarred", "starred", "album", url.Values{}, "", [3]string{"al-1,al-2", "al-2,al-3", ""}},
		{"starred artists", "getStarred2", "starred2", "artist", url.Values{}, "", [3]string{"ar-1", "ar-1,ar-2", ""}},
		{"search songs", "search3", "searchResult3", "song", url.Values{"query": {"two"}}, "", [3]string{"so-3", "so-6", ""}},
		{"search albums", "search2", "searchResult2", "album", url.Values{"query": {"three"}}, "", [3]string{"", "al-3", ""}},
		{"search artists", "search3", "searchResult3", "artist", url.Values{"query": {"bravo"}}, "", [3]string{"", "ar-2", ""}},
		{"all songs", "search3", "searchResult3", "song", url.Values{"query": {""}}, "", [3]string{"so-1,so-2,so-3", "so-4,so-5,so-6", ""}},
		{"all albums", "search3", "searchResult3", "album", url.Values{"query": {""}}, "", [3]string{"al-1,al-2", "al-2,al-3", ""}},
		{"all artists", "search3", "searchResult3", "artist", url.Values{"query": {""}}, "", [3]string{"ar-1", "ar-1,ar-2,ar-3", ""}},
	}
	for _, l := range lists {
		for i, folder := range []string{"1", "2", "9"} {
			q := url.Values{"musicFolderId": {folder}}
			for k, v := range l.q {
				q[k] = v
			}
			r := call(t, s, "GET", l.endpoint, q, nil)
			got := sorted(r.data[l.key].(map[string]any)[l.list])
			if got != l.want[i] {
				t.Errorf("%s in folder %s: %s, want %s", l.name, folder, got, l.want[i])
			}
			n := 0
			if got != "" {
				n = strings.Count(got, ",") + 1
			}
			if l.total != "" && r.header.Get(l.total) != string('0'+rune(n)) {
				t.Errorf("%s in folder %s: total %s of %s", l.name, folder, r.header.Get(l.total), got)
			}
		}
	}
	for _, endpoint := range []string{"getArtists", "getIndexes"} {
		for folder, want := range map[string]string{"1": "ar-1", "2": "ar-1,ar-3", "9": "", "x": "", "": "ar-1,ar-3"} {
			r := call(t, s, "GET", endpoint, url.Values{"musicFolderId": {folder}}, nil)
			key := map[string]string{"getArtists": "artists", "getIndexes": "indexes"}[endpoint]
			got := indexIDs(r.data[key].(map[string]any)["index"])
			sort.Strings(got)
			if strings.Join(got, ",") != want {
				t.Errorf("%s in folder %q: %v, want %s", endpoint, folder, got, want)
			}
		}
	}
	dir := call(t, s, "GET", "getMusicDirectory", url.Values{"id": {"2"}}, nil).data["directory"].(map[string]any)
	if got := sorted(dir["child"]); got != "ar-1,ar-3" || dir["name"] != "Second" {
		t.Errorf("getMusicDirectory: %s %v", got, dir["name"])
	}
}

// IDs follow the folder, not its place in the config.
func TestMusicFolderIDs(t *testing.T) {
	s := folderFixture(t)
	steps := []struct {
		dirs []string
		want string
	}{
		{[]string{"/n=Second", "/m=First"}, "2=Second,1=First"},
		{[]string{"/n=Renamed"}, "2=Renamed"},
		{[]string{"/m=First", "/n=Second"}, "1=First,2=Second"},
		{[]string{"/m=First", "/moved=Second"}, "1=First,2=Second"},
		{[]string{"/m=First", "/moved=Second", "/m/sub=Inner"}, "1=First,2=Second,3=Inner"},
	}
	for _, c := range steps {
		syncFolders(t, s, c.dirs...)
		if got := folderList(t, s); got != c.want {
			t.Errorf("%v: %s, want %s", c.dirs, got, c.want)
		}
	}
	// The innermost folder holds a song, a path that only begins alike does not
	// count, and moving a song takes it along.
	for path, want := range map[string]string{"/m/sub/a.mp3": "3", "/m/subway/a.mp3": "1", "/moved/a.mp3": "2", "/else/a.mp3": ""} {
		var got string
		if _, err := s.Pool.Exec("UPDATE songs SET path = ? WHERE id = 'so-1'", path); err != nil {
			t.Fatal(err)
		}
		if err := s.Pool.QueryRow("SELECT COALESCE(folder_id, '') FROM songs WHERE id = 'so-1'").Scan(&got); err != nil || got != want {
			t.Errorf("%s is in folder %q, want %q (%v)", path, got, want, err)
		}
	}
}

// Names in other scripts are found by their Latin spelling and the other way
// round, and every name is in the index once (#266).
func TestSearchLatin(t *testing.T) {
	s := newTestState(t)
	for _, name := range []string{"Кино", "Strauß", "Kjærlighet", "Motörhead", "Strauss"} {
		id := "ar-" + name
		if _, err := s.Pool.Exec("INSERT INTO artists (id, name, name_lower) VALUES (?, ?, ?)", id, name, strings.ToLower(name)); err != nil {
			t.Fatal(err)
		}
	}
	var double int
	if err := s.Pool.QueryRow("SELECT COUNT(*) - COUNT(DISTINCT id) FROM artists_fts").Scan(&double); err != nil || double != 0 {
		t.Errorf("%d names are indexed twice (%v)", double, err)
	}
	if _, err := s.Pool.Exec("UPDATE artists SET latin = CASE name WHEN 'Кино' THEN 'kino' WHEN 'Strauß' THEN 'Strauss' WHEN 'Kjærlighet' THEN 'Kjaerlighet' END"); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{
		"kino": "ar-Кино", "Кино": "ar-Кино", "ки": "ar-Кино", "strauss": "ar-Strauss,ar-Strauß", "strauß": "ar-Strauss,ar-Strauß",
		"kjaerlighet": "ar-Kjærlighet", "kjærlighet": "ar-Kjærlighet", "motorhead": "ar-Motörhead", "motörhead": "ar-Motörhead", "kino strauss": "",
	} {
		found, err := repoSearchArtists(t.Context(), s.Pool, query, 10, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, a := range found {
			got = append(got, a.ID)
		}
		sort.Strings(got)
		if strings.Join(got, ",") != want {
			t.Errorf("%q finds %v, want %s", query, got, want)
		}
	}
}
