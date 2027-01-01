package db

import (
	"database/sql"
	"encoding/json"
	"strings"
)

// migrateAlbums (#263, #265, #271, #292) prepares several artists and genres per
// song and albums that do not depend on the year:
//
//   - Link tables for the genres and artists of songs and the artists of albums,
//     filled with the one value known so far. Triggers link the single value of a
//     new row, so that no song or album is without.
//   - What the tags say about the album is stored per song, estimated from the
//     album row until the file is read again.
//   - MusicBrainz artist IDs are cleared: the track artist's ID was stored for the
//     album artist.
//
// All IDs stay. The next scan reads every file once and joins or splits albums.
func migrateAlbums(tx *sql.Tx) error {
	for _, c := range [][2]string{
		{"songs", "album_artists TEXT"}, // JSON array, NULL without a tag
		{"songs", "compilation INTEGER NOT NULL DEFAULT 0"},
		{"songs", "album_mbid TEXT"},
		{"songs", "album_group TEXT"},
		{"albums", "group_key TEXT"},
	} {
		if err := addColumn(tx, c[0], c[1]); err != nil {
			return err
		}
	}
	for _, q := range []string{
		"CREATE INDEX IF NOT EXISTS idx_songs_album_group ON songs(album_group)",
		"CREATE INDEX IF NOT EXISTS idx_albums_group_key ON albums(group_key)",
		`CREATE TABLE IF NOT EXISTS song_genres (
			song_id  TEXT NOT NULL REFERENCES songs(id) ON DELETE CASCADE ON UPDATE CASCADE,
			position INTEGER NOT NULL,
			genre    TEXT NOT NULL COLLATE NOCASE,
			PRIMARY KEY (song_id, position)) WITHOUT ROWID`,
		"CREATE INDEX IF NOT EXISTS idx_song_genres_genre ON song_genres(genre, song_id)",
		`CREATE TABLE IF NOT EXISTS song_artists (
			song_id   TEXT NOT NULL REFERENCES songs(id) ON DELETE CASCADE ON UPDATE CASCADE,
			position  INTEGER NOT NULL,
			artist_id TEXT NOT NULL,
			PRIMARY KEY (song_id, position)) WITHOUT ROWID`,
		"CREATE INDEX IF NOT EXISTS idx_song_artists_artist ON song_artists(artist_id, song_id)",
		`CREATE TABLE IF NOT EXISTS album_artists (
			album_id  TEXT NOT NULL REFERENCES albums(id) ON DELETE CASCADE ON UPDATE CASCADE,
			position  INTEGER NOT NULL,
			artist_id TEXT NOT NULL,
			PRIMARY KEY (album_id, position)) WITHOUT ROWID`,
		"CREATE INDEX IF NOT EXISTS idx_album_artists_artist ON album_artists(artist_id, album_id)",
		"INSERT OR IGNORE INTO song_genres (song_id, position, genre) SELECT id, 0, genre FROM songs WHERE genre <> ''",
		"INSERT OR IGNORE INTO song_artists (song_id, position, artist_id) SELECT id, 0, artist_id FROM songs",
		"INSERT OR IGNORE INTO album_artists (album_id, position, artist_id) SELECT id, 0, artist_id FROM albums",
		`CREATE TRIGGER IF NOT EXISTS songs_links_ai AFTER INSERT ON songs BEGIN
			INSERT OR IGNORE INTO song_genres (song_id, position, genre) SELECT NEW.id, 0, NEW.genre WHERE NEW.genre <> '';
			INSERT OR IGNORE INTO song_artists (song_id, position, artist_id) VALUES (NEW.id, 0, NEW.artist_id);
		END`,
		`CREATE TRIGGER IF NOT EXISTS albums_links_ai AFTER INSERT ON albums BEGIN
			INSERT OR IGNORE INTO album_artists (album_id, position, artist_id) VALUES (NEW.id, 0, NEW.artist_id);
		END`,
		"UPDATE artists SET mbid = NULL WHERE mbid IS NOT NULL",
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}

	type song struct{ id, artist, album, albumArtist, mbid string }
	rows, err := tx.Query(`SELECT s.id, s.artist, s.album, a.artist, COALESCE(a.mbid, '') FROM songs s JOIN albums a ON a.id = s.album_id
		WHERE s.album_group IS NULL`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var songs []song
	for rows.Next() {
		var s song
		if err := rows.Scan(&s.id, &s.artist, &s.album, &s.albumArtist, &s.mbid); err != nil {
			return err
		}
		songs = append(songs, s)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, s := range songs {
		people, err := json.Marshal([]string{s.albumArtist})
		if err != nil {
			return err
		}
		// As scanner.albumGroup.
		group := strings.ToLower(strings.TrimSpace(s.album))
		if group == "unknown album" {
			group = "\x00" + strings.ToLower(s.albumArtist)
		}
		if _, err := tx.Exec("UPDATE songs SET album_artists = ?, album_group = ?, album_mbid = NULLIF(?, '') WHERE id = ?",
			string(people), group, s.mbid, s.id); err != nil {
			return err
		}
	}
	_, err = tx.Exec("UPDATE songs SET mtime = 0")
	return err
}
