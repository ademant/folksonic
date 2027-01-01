package scanner

import (
	"database/sql"
	"sync"

	"github.com/tsirysndr/tinysonic/internal/logging"
)

// retagLog remembers which albums and artists songs left when their tags
// changed, and for which others. Files are read one at a time, so only
// afterwards it is clear whether an album was renamed or split (#262).
type retagLog struct {
	mu      sync.Mutex
	albums  map[string]map[string]bool // old ID → new IDs
	artists map[string]map[string]bool
}

func (l *retagLog) addAlbum(from, to string)  { l.add(&l.albums, from, to) }
func (l *retagLog) addArtist(from, to string) { l.add(&l.artists, from, to) }

func (l *retagLog) add(m *map[string]map[string]bool, from, to string) {
	if from == "" || from == to {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if *m == nil {
		*m = map[string]map[string]bool{}
	}
	if (*m)[from] == nil {
		(*m)[from] = map[string]bool{}
	}
	(*m)[from][to] = true
}

// take empties the log.
func (l *retagLog) take() (albums, artists map[string]map[string]bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	albums, artists = l.albums, l.artists
	l.albums, l.artists = nil, nil
	return albums, artists
}

// settle removes the albums without songs, then the artists without songs and
// albums, with their stars. An album whose songs all went to one other album was
// renamed: its star moves there. The same goes for artists.
func (l *retagLog) settle(pool *sql.DB) error {
	albums, artists := l.take()
	tx, err := pool.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const (
		emptyAlbums  = "SELECT id FROM albums a WHERE NOT EXISTS (SELECT 1 FROM songs WHERE album_id = a.id)"
		emptyArtists = "SELECT id FROM artists a WHERE NOT EXISTS (SELECT 1 FROM song_artists WHERE artist_id = a.id)" +
			" AND NOT EXISTS (SELECT 1 FROM album_artists WHERE artist_id = a.id)" +
			" AND NOT EXISTS (SELECT 1 FROM songs WHERE artist_id = a.id) AND NOT EXISTS (SELECT 1 FROM albums WHERE artist_id = a.id)"
	)
	removed := 0
	for _, kind := range []struct {
		table, empty string
		movedTo      map[string]map[string]bool
	}{{"albums", emptyAlbums, albums}, {"artists", emptyArtists, artists}} {
		ids, err := queryIDs(tx, kind.empty)
		if err != nil {
			return err
		}
		empty := make(map[string]bool, len(ids))
		for _, id := range ids {
			empty[id] = true
		}
		for _, id := range ids {
			if newID := renamedTo(id, kind.movedTo, empty); newID != "" {
				if err := moveStars(tx, id, newID); err != nil {
					return err
				}
			}
			if _, err := tx.Exec("DELETE FROM starred WHERE id = ?", id); err != nil {
				return err
			}
			if _, err := tx.Exec("DELETE FROM "+kind.table+" WHERE id = ?", id); err != nil {
				return err
			}
			removed++
		}
	}
	if removed == 0 {
		return nil
	}
	if err := markModified(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	logging.Infof("removed %d albums and artists that have no songs left", removed)
	return nil
}

// renamedTo is the item that all songs of id went to, or empty when they went to
// several or none. It follows an item that was renamed more than once.
func renamedTo(id string, movedTo map[string]map[string]bool, empty map[string]bool) string {
	for range len(movedTo) {
		if len(movedTo[id]) != 1 {
			return ""
		}
		for to := range movedTo[id] {
			id = to
		}
		if !empty[id] {
			return id
		}
	}
	return ""
}

// moveStars gives every star on from to the item to, keeping the earlier date
// where an account starred both.
func moveStars(tx *sql.Tx, from, to string) error {
	_, err := tx.Exec(`INSERT INTO starred (user_id, id, starred_at)
		SELECT user_id, ?, starred_at FROM starred WHERE id = ?
		ON CONFLICT(user_id, id) DO UPDATE SET starred_at = MIN(starred_at, excluded.starred_at)`, to, from)
	return err
}

func queryIDs(tx *sql.Tx, q string, args ...any) ([]string, error) {
	rows, err := tx.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
