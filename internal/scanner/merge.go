package scanner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/tsirysndr/tinysonic/internal/logging"
)

// MergeResult says what a merge changed, over all accounts.
type MergeResult struct {
	Keep   string       `json:"keep"`
	Merged []MergedSong `json:"merged"`
	Stars  int64        `json:"stars"`
	// PlaylistEntries now point to the kept song. Playlists is how many
	// playlists they are in, and PlaylistsWithBoth how many of these held more
	// than one of the songs and now hold the kept one several times.
	PlaylistEntries   int64 `json:"playlistEntries"`
	Playlists         int64 `json:"playlists"`
	PlaylistsWithBoth int64 `json:"playlistsWithBoth"`
	Plays             int64 `json:"plays"`
	Skips             int64 `json:"skips"`
	Ratings           int64 `json:"ratings"`
	TappedBPM         int64 `json:"tappedBpm"`
	Bookmarks         int64 `json:"bookmarks"`
	QueueEntries      int64 `json:"queueEntries"`
	// StarsLost counts stars of albums and artists that have no songs left, and
	// that no single other album takes over.
	StarsLost int64 `json:"starsLost"`
}

// MergedSong is a copy that is hidden now. Its file can be deleted.
type MergedSong struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}

// Merge moves the personal data of every account from the songs ids to the song
// keep, and hides them (#288). All of it happens in one transaction; with dryRun
// that is undone, so the numbers are those of a real run.
func Merge(ctx context.Context, pool *sql.DB, keep string, ids []string, dryRun bool, progress *Progress) (MergeResult, error) {
	r := MergeResult{Keep: keep, Merged: []MergedSong{}}
	ids = slices.Compact(slices.Sorted(slices.Values(ids)))
	if len(ids) == 0 {
		return r, ErrNothing
	}
	if slices.Contains(ids, keep) {
		return r, ErrMergeSelf
	}
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	var keptAlbum string
	err = tx.QueryRow("SELECT album_id FROM songs WHERE id = ?", keep).Scan(&keptAlbum)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("%w: %s", ErrUnknownSong, keep)
	}
	if err != nil {
		return r, err
	}
	merged, err := json.Marshal(ids)
	if err != nil {
		return r, err
	}
	now := time.Now()
	if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(SUM(songs > 1), 0) FROM (
			SELECT SUM(song_id <> ?2) AS moved, COUNT(DISTINCT song_id) AS songs FROM playlist_songs
			WHERE song_id = ?2 OR song_id IN (SELECT value FROM json_each(?1)) GROUP BY playlist_id) WHERE moved > 0`,
		string(merged), keep).Scan(&r.Playlists, &r.PlaylistsWithBoth); err != nil {
		return r, err
	}
	if _, err := tx.Exec(`UPDATE playlists SET updated_at = ?, updated_ms = ? WHERE id IN
		(SELECT playlist_id FROM playlist_songs WHERE song_id IN (SELECT value FROM json_each(?)))`,
		now.UTC().Format("2006-01-02T15:04:05Z"), now.UnixMilli(), string(merged)); err != nil {
		return r, err
	}
	for _, id := range ids {
		path, err := r.mergeOne(tx, id, keep, keptAlbum, now)
		if err != nil {
			return r, err
		}
		r.Merged = append(r.Merged, MergedSong{ID: id, Path: path})
	}
	// The change feed tells clients to read the kept song again.
	if _, err := tx.Exec("UPDATE songs SET updated_ms = ? WHERE id = ?", now.UnixMilli(), keep); err != nil {
		return r, err
	}
	if err := markModified(tx); err != nil {
		return r, err
	}
	if dryRun {
		return r, nil
	}
	if err := tx.Commit(); err != nil {
		return r, err
	}
	for _, m := range r.Merged {
		logging.Infof("merged %s into %s; its file %s is hidden", m.ID, keep, m.Path)
		progress.songChanged(m.ID)
	}
	progress.songChanged(keep)
	return r, nil
}

// mergeOne moves the data of one song and hides it.
func (r *MergeResult) mergeOne(tx *sql.Tx, id, keep, keptAlbum string, now time.Time) (string, error) {
	var path, albumID string
	err := tx.QueryRow("SELECT path, album_id FROM songs WHERE id = ?", id).Scan(&path, &albumID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: %s", ErrUnknownSong, id)
	}
	if err != nil {
		return "", err
	}
	// count adds the rows a statement is about to take from the song.
	steps := []struct {
		count *int64
		table string // with song_id, or id for stars
		move  string // ?1 is the song, ?2 the kept one
	}{
		{&r.Stars, "starred", `INSERT INTO starred (user_id, id, starred_at) SELECT user_id, ?2, starred_at FROM starred WHERE id = ?1
			ON CONFLICT(user_id, id) DO UPDATE SET starred_at = MIN(starred_at, excluded.starred_at)`},
		{&r.PlaylistEntries, "playlist_songs", "UPDATE playlist_songs SET song_id = ?2 WHERE song_id = ?1"},
		{&r.Plays, "play_counts", `INSERT INTO play_counts (user_id, song_id, play_count, last_played_ms)
			SELECT user_id, ?2, play_count, last_played_ms FROM play_counts WHERE song_id = ?1
			ON CONFLICT(user_id, song_id) DO UPDATE SET play_count = play_count + excluded.play_count,
				last_played_ms = MAX(last_played_ms, excluded.last_played_ms)`},
		{nil, "play_history", "UPDATE OR IGNORE play_history SET song_id = ?2 WHERE song_id = ?1"},
		{&r.Skips, "skip_events", "UPDATE OR IGNORE skip_events SET song_id = ?2 WHERE song_id = ?1"},
		// The kept song's own value stays.
		{&r.Ratings, "user_ratings", "UPDATE OR IGNORE user_ratings SET song_id = ?2 WHERE song_id = ?1"},
		{&r.TappedBPM, "user_bpms", "UPDATE OR IGNORE user_bpms SET song_id = ?2 WHERE song_id = ?1"},
		// Of two bookmarks the later one.
		{&r.Bookmarks, "bookmarks", `INSERT INTO bookmarks (user_id, song_id, position_ms, comment, created_ms, changed_ms)
			SELECT user_id, ?2, position_ms, comment, created_ms, changed_ms FROM bookmarks WHERE song_id = ?1
			ON CONFLICT(user_id, song_id) DO UPDATE SET position_ms = excluded.position_ms, comment = excluded.comment,
				changed_ms = excluded.changed_ms WHERE excluded.changed_ms > changed_ms`},
		{&r.QueueEntries, "play_queue_items", "UPDATE play_queue_items SET song_id = ?2 WHERE song_id = ?1"},
		{nil, "remote_players", "UPDATE remote_players SET song_id = ?2 WHERE song_id = ?1"},
	}
	for _, s := range steps {
		col, sum := "song_id", "COUNT(*)"
		switch s.table {
		case "starred":
			col = "id"
		case "play_counts":
			sum = "COALESCE(SUM(play_count), 0)"
		}
		if s.count != nil {
			var n int64
			if err := tx.QueryRow("SELECT "+sum+" FROM "+s.table+" WHERE "+col+" = ?", id).Scan(&n); err != nil {
				return "", err
			}
			*s.count += n
		}
		// What is left after the move gave way to the kept song's own.
		for _, q := range []string{s.move, "DELETE FROM " + s.table + " WHERE " + col + " = ?1"} {
			args := []any{id, keep}
			if q != s.move {
				args = args[:1]
			}
			if _, err := tx.Exec(q, args...); err != nil {
				return "", fmt.Errorf("%s: %w", s.table, err)
			}
		}
	}
	for _, q := range []string{
		"UPDATE play_queues SET current_song = ?2 WHERE current_song = ?1",
		// Copies that were merged into this song earlier go along.
		"UPDATE hidden_songs SET kept_id = ?2 WHERE kept_id = ?1",
	} {
		if _, err := tx.Exec(q, id, keep); err != nil {
			return "", err
		}
	}
	if _, err := tx.Exec(`INSERT INTO hidden_songs (id, path, kept_id, album_id, title, artist, album, duration_ms, bitrate, suffix,
			file_size, file_mtime_ms, music_hash, hidden_at)
		SELECT id, path, ?, album_id, title, artist, album, duration_ms, COALESCE(bitrate, 0), suffix, file_size, file_mtime_ms, music_hash, ?
		FROM songs WHERE id = ?`, keep, now.UTC().Format("2006-01-02T15:04:05Z"), id); err != nil {
		return "", err
	}

	// An album whose songs were all merged into one other album goes with its
	// stars to that one, as if it was renamed.
	var left, targets int
	if err := tx.QueryRow("SELECT COUNT(*) FROM songs WHERE album_id = ? AND id <> ?", albumID, id).Scan(&left); err != nil {
		return "", err
	}
	if left == 0 {
		if err := tx.QueryRow(`SELECT COUNT(DISTINCT s.album_id) FROM hidden_songs h JOIN songs s ON s.id = h.kept_id
			WHERE h.album_id = ?`, albumID).Scan(&targets); err != nil {
			return "", err
		}
		if targets == 1 {
			if err := moveStars(tx, albumID, keptAlbum); err != nil {
				return "", err
			}
			if _, err := tx.Exec("DELETE FROM starred WHERE id = ?", albumID); err != nil {
				return "", err
			}
		}
	}
	others := "SELECT COUNT(*) FROM starred WHERE id LIKE 'al-%' OR id LIKE 'ar-%'"
	var before, after int64
	if err := tx.QueryRow(others).Scan(&before); err != nil {
		return "", err
	}
	if _, err := deleteSong(tx, path); err != nil {
		return "", err
	}
	if err := tx.QueryRow(others).Scan(&after); err != nil {
		return "", err
	}
	r.StarsLost += before - after
	return path, nil
}

// ShowHidden makes the hidden copy id a song of the library again, with the ID it
// had and without user data.
func ShowHidden(pool *sql.DB, roots []string, coversDir string, songTags []string, progress *Progress, id string) error {
	found, err := hiddenCopies(pool, "id = ?", id)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return fmt.Errorf("%w: %s", ErrUnknownSong, id)
	}
	h := found[0]
	if _, err := os.Stat(h.path); err != nil {
		return fmt.Errorf("%w: %s", ErrFileGone, h.path)
	}
	ix := newIndexer(pool, roots, coversDir, songTags, progress)
	ix.ids = map[string]string{h.path: h.id}
	if _, err := pool.Exec("DELETE FROM hidden_songs WHERE id = ?", id); err != nil {
		return err
	}
	// Should this fail, the next scan finds the file as a new one.
	res, _, err := ix.process(h.path)
	if err != nil {
		return err
	}
	if res != resultInserted && res != resultUpdated {
		return fmt.Errorf("%s was not added", h.path)
	}
	if err := ix.retags.settle(pool); err != nil {
		return err
	}
	logging.Infof("%s is no hidden copy any more", h.path)
	progress.songChanged(id)
	progress.changed()
	return nil
}
