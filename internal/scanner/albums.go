package scanner

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/tsirysndr/tinysonic/internal/translit"
)

// Which songs form an album (#271) depends on all songs with its title, not on
// one file: a track without an album artist belongs to a compilation when its
// neighbours are by others. So each song keeps what its tags say, and regroup
// works out the albums of one title from these songs alone. The result does not
// depend on the order in which files are read.
//
// An album keeps its ID for life, like a song: a group of songs takes the album
// most of them are in already, and only a new group gets a new one.

const (
	variousArtists = "Various Artists"
	unknownArtist  = "Unknown Artist"
	unknownAlbum   = "Unknown Album"
)

// albumGroup is the value of songs.album_group: songs with different ones are
// never on one album. Songs without an album tag are kept apart by artist.
func albumGroup(album, artist string) string {
	if strings.EqualFold(album, unknownAlbum) {
		return "\x00" + strings.ToLower(artist)
	}
	return strings.ToLower(strings.TrimSpace(album))
}

// albumSong is a song as far as its album depends on it.
type albumSong struct {
	id, dir, albumID, album string
	artist                  string   // the first artist
	albumArtists            []string // as tagged, empty without a tag
	compilation             bool
	year                    int64
	mbid                    string // release
	key                     string
	title                   string // artist to show for the key
}

// weak reports that the tags do not say whose album it is. Some programs copy
// the artist into the album artist, so that says nothing either.
func (s *albumSong) weak() bool {
	return len(s.albumArtists) == 0 || strings.EqualFold(s.albumArtists[0], s.artist)
}

// albumMove is a song that changed its album.
type albumMove struct{ from, to string }

// regroup puts the songs of one album_group on their albums after the song
// changed was stored, or removed from oldAlbum. Only albums that this touches are
// written: hundreds can share a title like "Greatest Hits".
func regroup(tx *sql.Tx, group, changed, oldAlbum string) ([]albumMove, error) {
	songs, err := albumSongs(tx, group)
	if err != nil || len(songs) == 0 {
		return nil, err
	}
	setAlbumKeys(songs, strings.HasPrefix(group, "\x00"))
	byKey := map[string][]*albumSong{}
	for _, s := range songs {
		byKey[s.key] = append(byKey[s.key], s)
	}
	// The largest groups choose their album first.
	keys := slices.SortedFunc(maps.Keys(byKey), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(byKey[b]), len(byKey[a])), cmp.Compare(a, b))
	})
	ids, err := albumIDs(tx, group, keys, byKey)
	if err != nil {
		return nil, err
	}
	touched := map[string]bool{oldAlbum: true}
	for _, s := range songs {
		if s.id == changed || s.albumID != ids[s.key] {
			touched[s.albumID], touched[ids[s.key]] = true, true
		}
	}
	var moves []albumMove
	for _, key := range keys {
		id := ids[key]
		if !touched[id] {
			continue
		}
		if err := storeAlbum(tx, id, key, byKey[key]); err != nil {
			return nil, err
		}
		for _, s := range byKey[key] {
			if s.albumID == id {
				continue
			}
			if _, err := tx.Exec("UPDATE songs SET album_id = ? WHERE id = ?", id, s.id); err != nil {
				return nil, err
			}
			if s.albumID != "" {
				moves = append(moves, albumMove{s.albumID, id})
			}
		}
		if err := fillAlbum(tx, id); err != nil {
			return nil, err
		}
	}
	return moves, nil
}

func albumSongs(tx *sql.Tx, group string) ([]*albumSong, error) {
	rows, err := tx.Query(`SELECT s.id, s.path, s.album_id, s.album, a.name, s.album_artists, s.compilation, COALESCE(s.year, 0), COALESCE(s.album_mbid, '')
		FROM songs s JOIN artists a ON a.id = s.artist_id WHERE s.album_group = ? ORDER BY s.path`, group)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*albumSong
	for rows.Next() {
		var s albumSong
		var path string
		var people sql.NullString
		if err := rows.Scan(&s.id, &path, &s.albumID, &s.album, &s.artist, &people, &s.compilation, &s.year, &s.mbid); err != nil {
			return nil, err
		}
		s.dir = filepath.Dir(path)
		if people.Valid {
			if err := json.Unmarshal([]byte(people.String), &s.albumArtists); err != nil {
				return nil, fmt.Errorf("album artists of %s: %w", s.id, err)
			}
		}
		out = append(out, &s)
	}
	return out, rows.Err()
}

// setAlbumKeys sets the key and the artist of each song's album:
//
//   - An album artist that differs from the artist, or a compilation tag, decides.
//   - Otherwise the folder does. Songs with the same year in it are one album:
//     by the album artist the other songs there name, by their common artist, or
//     by "Various Artists".
//   - Songs with different MusicBrainz releases are apart. One without a release
//     goes with its folder, else with the most frequent release.
//
// Songs without an album tag are never joined across artists.
func setAlbumKeys(songs []*albumSong, untitled bool) {
	type folder struct {
		dir  string
		year int64
	}
	named := map[string]map[string]string{} // folder → artists named there, by lower case
	tracks := map[folder]map[string]string{}
	note := func(m map[string]string, name string) map[string]string {
		if m == nil {
			m = map[string]string{}
		}
		if _, ok := m[strings.ToLower(name)]; !ok {
			m[strings.ToLower(name)] = name
		}
		return m
	}
	by := func(s *albumSong, artist string) {
		s.title = artist
		s.key = strings.ToLower(artist) + "\x00" + strings.ToLower(strings.TrimSpace(s.album))
	}
	for _, s := range songs {
		switch {
		case !s.weak():
			by(s, s.albumArtists[0])
			named[s.dir] = note(named[s.dir], s.title)
		case s.compilation && len(s.albumArtists) == 0 && !untitled:
			by(s, variousArtists)
			named[s.dir] = note(named[s.dir], s.title)
		default:
			f := folder{s.dir, s.year}
			tracks[f] = note(tracks[f], s.artist)
		}
	}
	for _, s := range songs {
		if s.key != "" {
			continue
		}
		f := folder{s.dir, s.year}
		switch {
		case untitled || len(tracks[f]) == 1 && len(named[s.dir]) != 1:
			by(s, s.artist)
		case len(named[s.dir]) == 1:
			for _, artist := range named[s.dir] {
				by(s, artist)
			}
		default:
			by(s, variousArtists)
			s.key += "\x00" + s.dir + "\x00" + strconv.FormatInt(s.year, 10)
		}
	}

	releases, inFolder := map[string]map[string]int{}, map[string]map[string]int{}
	tally := func(m map[string]map[string]int, k, mbid string) {
		if m[k] == nil {
			m[k] = map[string]int{}
		}
		m[k][mbid]++
	}
	for _, s := range songs {
		if s.mbid != "" {
			tally(releases, s.key, s.mbid)
			tally(inFolder, s.key+"\x00"+s.dir, s.mbid)
		}
	}
	for _, s := range songs {
		r := releases[s.key]
		if len(r) < 2 {
			continue
		}
		mbid := s.mbid
		if mbid == "" {
			if in := inFolder[s.key+"\x00"+s.dir]; len(in) > 0 {
				r = in
			}
			mbid = mostFrequent(r)
		}
		s.key += "\x00" + mbid
	}
}

// mostFrequent is the key with the highest count, the lowest one of several.
func mostFrequent(counts map[string]int) string {
	return slices.MinFunc(slices.Collect(maps.Keys(counts)), func(a, b string) int {
		return cmp.Or(cmp.Compare(counts[b], counts[a]), cmp.Compare(a, b))
	})
}

// albumIDs chooses an album per key: the one that has the key, else the one most
// of its songs are in, unless another group has it or its title is another one.
func albumIDs(tx *sql.Tx, group string, keys []string, byKey map[string][]*albumSong) (map[string]string, error) {
	ids, taken := map[string]string{}, map[string]bool{}
	rows, err := tx.Query(`SELECT group_key, MIN(id) FROM albums WHERE group_key IN (SELECT value FROM json_each(?)) GROUP BY group_key`, jsonList(keys))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, id string
		if err := rows.Scan(&key, &id); err != nil {
			return nil, err
		}
		ids[key], taken[id] = id, true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, key := range keys {
		if ids[key] != "" {
			continue
		}
		in := map[string]int{}
		for _, s := range byKey[key] {
			if s.albumID != "" && !taken[s.albumID] {
				in[s.albumID]++
			}
		}
		for len(in) > 0 {
			id := mostFrequent(in)
			delete(in, id)
			// With another title it is another album, whose star follows if all
			// songs went the same way (retagLog).
			var title string
			var others int
			if err := tx.QueryRow("SELECT title, (SELECT COUNT(*) FROM songs WHERE album_id = ?1 AND album_group IS NOT ?2) FROM albums WHERE id = ?1",
				id, group).Scan(&title, &others); err != nil {
				return nil, err
			}
			if others == 0 && strings.EqualFold(strings.TrimSpace(title), strings.TrimSpace(byKey[key][0].album)) {
				ids[key], taken[id] = id, true
				break
			}
		}
		if ids[key] == "" {
			id, err := freeID(tx, "albums", AlbumID, key)
			if err != nil {
				return nil, err
			}
			ids[key], taken[id] = id, true
		}
	}
	return ids, nil
}

func jsonList(list []string) string {
	b, _ := json.Marshal(list) // strings always encode
	return string(b)
}

// storeAlbum writes the album row and its artists.
func storeAlbum(tx *sql.Tx, id, key string, songs []*albumSong) error {
	first := songs[0]
	people := []string{first.title}
	for _, s := range songs { // songs sorted by path, so the choice is stable
		if len(s.albumArtists) > 0 && strings.EqualFold(s.albumArtists[0], first.title) {
			people = s.albumArtists
			break
		}
	}
	years, mbids := map[string]int{}, map[string]int{}
	for _, s := range songs {
		if s.year > 0 {
			years[fmt.Sprintf("%05d", s.year)]++
		}
		if s.mbid != "" {
			mbids[s.mbid]++
		}
	}
	var year int64
	if len(years) > 0 {
		year, _ = strconv.ParseInt(mostFrequent(years), 10, 64)
	}
	mbid := sql.NullString{}
	if len(mbids) > 0 {
		mbid = sql.NullString{String: mostFrequent(mbids), Valid: true}
	}
	artistIDs, err := storeArtists(tx, people, nil)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO albums (id, title, artist, artist_id, year, mbid, group_key, latin) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET title = excluded.title, artist = excluded.artist, artist_id = excluded.artist_id,
		  year = excluded.year, mbid = excluded.mbid, group_key = excluded.group_key, latin = excluded.latin
		WHERE title IS NOT excluded.title OR artist IS NOT excluded.artist OR artist_id IS NOT excluded.artist_id
		  OR year IS NOT excluded.year OR mbid IS NOT excluded.mbid OR group_key IS NOT excluded.group_key OR latin IS NOT excluded.latin`,
		id, first.album, first.title, artistIDs[0], year, mbid, key, translit.Index(first.album, first.title)); err != nil {
		return err
	}
	return storeLinks(tx, "album_artists", "album_id", "artist_id", id, artistIDs)
}

// fillAlbum sets the cover: an embedded one of its songs, else a folder cover.
func fillAlbum(tx *sql.Tx, id string) error {
	_, err := tx.Exec(`UPDATE albums SET cover_art = c.name FROM (SELECT (SELECT cover_art FROM songs
		WHERE album_id = ?1 AND cover_art IS NOT NULL
		ORDER BY cover_art LIKE '%.folder.%', disc_number, track_number, path LIMIT 1) AS name) c
		WHERE id = ?1 AND cover_art IS NOT c.name`, id)
	return err
}

// storeArtists adds the artists that are new and returns their IDs. mbids are
// their MusicBrainz IDs, where known.
func storeArtists(tx *sql.Tx, names, mbids []string) ([]string, error) {
	ids := make([]string, len(names))
	for i, name := range names {
		var mbid sql.NullString
		if i < len(mbids) && mbids[i] != "" {
			mbid = sql.NullString{String: mbids[i], Valid: true}
		}
		if err := tx.QueryRow(`INSERT INTO artists (id, name, name_lower, mbid, latin) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(name_lower) DO UPDATE SET name = excluded.name, latin = excluded.latin, mbid = COALESCE(excluded.mbid, artists.mbid)
			RETURNING id`, ArtistID(name), name, strings.ToLower(name), mbid, translit.Index(name)).Scan(&ids[i]); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// storeLinks writes the ordered values of one owner into a link table, unless
// they are there already.
func storeLinks(tx *sql.Tx, table, ownerCol, valueCol, owner string, values []string) error {
	old, err := queryIDs(tx, "SELECT "+valueCol+" FROM "+table+" WHERE "+ownerCol+" = ? ORDER BY position", owner)
	if err != nil || slices.Equal(old, values) {
		return err
	}
	if _, err := tx.Exec("DELETE FROM "+table+" WHERE "+ownerCol+" = ?", owner); err != nil {
		return err
	}
	for i, v := range values {
		if _, err := tx.Exec("INSERT INTO "+table+" ("+ownerCol+", position, "+valueCol+") VALUES (?, ?, ?)", owner, i, v); err != nil {
			return err
		}
	}
	return nil
}

// freeID derives an ID from s that no row of table has. The plain one may belong
// to an item that was added under s and is something else now.
func freeID(tx *sql.Tx, table string, derive func(string) string, s string) (string, error) {
	id := derive(s)
	for i := 2; ; i++ {
		var n int
		q := "SELECT COUNT(*) FROM " + table + " WHERE id = ?1"
		if table == "songs" {
			// The ID of a hidden copy still leads to the song it was merged into.
			q = "SELECT (" + q + ") + (SELECT COUNT(*) FROM hidden_songs WHERE id = ?1)"
		}
		if err := tx.QueryRow(q, id).Scan(&n); err != nil || n == 0 {
			return id, err
		}
		id = derive(fmt.Sprintf("%s\x00%d", s, i))
	}
}
