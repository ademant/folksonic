package db

import "database/sql"

// migrateHiddenSongs (#288) adds the songs a librarian merged into another one.
// They are no rows of songs any more, so nothing that reads the library can show
// them by mistake. Their files are still known here, so that a scan does not add
// them again, and kept_id leads from the old ID to the song that is kept.
//
// What describes the song is as it was at the merge, for the list of hidden
// copies.
func migrateHiddenSongs(tx *sql.Tx) error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS hidden_songs (
			id            TEXT PRIMARY KEY,
			path          TEXT NOT NULL UNIQUE,
			kept_id       TEXT NOT NULL REFERENCES songs(id) ON DELETE CASCADE ON UPDATE CASCADE,
			album_id      TEXT NOT NULL,
			title         TEXT NOT NULL,
			artist        TEXT NOT NULL,
			album         TEXT NOT NULL,
			duration_ms   INTEGER NOT NULL DEFAULT 0,
			bitrate       INTEGER NOT NULL DEFAULT 0,
			suffix        TEXT NOT NULL DEFAULT '',
			file_size     INTEGER,
			file_mtime_ms INTEGER,
			music_hash    TEXT,
			hidden_at     TEXT NOT NULL
		)`,
		"CREATE INDEX IF NOT EXISTS idx_hidden_songs_kept ON hidden_songs(kept_id)",
		// For a merge, and for finding the playlists of a song.
		"CREATE INDEX IF NOT EXISTS idx_playlist_songs_song ON playlist_songs(song_id)",
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// migrateSmartPlaylists (#293) adds the rules of playlists that are filled when
// they are read. A playlist without a row here is a list of songs.
func migrateSmartPlaylists(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS smart_playlists (
		playlist_id TEXT PRIMARY KEY REFERENCES playlists(id) ON DELETE CASCADE,
		rules       TEXT NOT NULL
	)`)
	return err
}
