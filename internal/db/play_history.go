package db

import "database/sql"

// migratePlayHistory (#279) adds one row per play, kept without a time limit
// and deleted with the account. Title, artist, album, genre and duration are
// copied, so a play stays readable after the song was removed or retagged;
// song_id has no foreign key for the same reason.
//
// sent_ms is the time as the client sent it. With user and song it is the key
// that recognises a repeated submission, which play_keys did for one day. The
// keys still held there are plays of the last day: they move over, and the
// table goes. Older plays exist only as totals in play_counts.
//
// listened_ms and source are what a client may tell about a play. NULL means
// that it did not.
func migratePlayHistory(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS play_history (
		id          INTEGER PRIMARY KEY,
		user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		song_id     TEXT NOT NULL,
		sent_ms     INTEGER NOT NULL,
		played_ms   INTEGER NOT NULL,
		client      TEXT NOT NULL DEFAULT '',
		title       TEXT NOT NULL DEFAULT '',
		artist      TEXT NOT NULL DEFAULT '',
		album       TEXT NOT NULL DEFAULT '',
		genre       TEXT,
		duration_ms INTEGER NOT NULL DEFAULT 0,
		listened_ms INTEGER,
		source      TEXT,
		UNIQUE (user_id, song_id, sent_ms)
	)`); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'play_keys'").Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	// The stored play time was bounded to at most now and at least a year ago
	// (#185); seen_ms is when the play arrived.
	if _, err := tx.Exec(`INSERT INTO play_history
		(user_id, song_id, sent_ms, played_ms, title, artist, album, genre, duration_ms)
		SELECT k.user_id, k.song_id, k.played_ms,
			MAX(MIN(k.played_ms, k.seen_ms), k.seen_ms - 31536000000),
			COALESCE(s.title, ''), COALESCE(s.artist, ''), COALESCE(s.album, ''), s.genre, COALESCE(s.duration_ms, 0)
		FROM play_keys k LEFT JOIN songs s ON s.id = k.song_id
		WHERE k.user_id IN (SELECT id FROM users)
		ON CONFLICT(user_id, song_id, sent_ms) DO NOTHING`); err != nil {
		return err
	}
	_, err := tx.Exec("DROP TABLE play_keys")
	return err
}
