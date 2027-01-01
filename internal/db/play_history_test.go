package db

import "testing"

// The play keys of the last day become history rows, so their plays stay
// counted once, and a second run changes nothing (#279).
func TestPlayHistoryMigration(t *testing.T) {
	path, done := openTemp(t)
	defer done()
	d, err := Init(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	const now = 1_800_000_000_000
	for _, q := range []string{
		"DROP TABLE play_history",
		"INSERT INTO users (id, username, role, status, created_at) VALUES (1, 'u', 'user', 'active', '2026-01-01T00:00:00Z')",
		"INSERT INTO artists (id, name, name_lower) VALUES ('ar-1', 'A', 'a')",
		"INSERT INTO albums (id, title, artist, artist_id) VALUES ('al-1', 'B', 'A', 'ar-1')",
		"INSERT INTO songs (id, path, title, artist, artist_id, album, album_id, suffix, content_type) VALUES ('so-1', '/a', 'T', 'A', 'ar-1', 'B', 'al-1', 'mp3', 'audio/mpeg')",
		"INSERT INTO play_counts (user_id, song_id, play_count, last_played_ms) VALUES (1, 'so-1', 7, 5)",
		`CREATE TABLE play_keys (user_id INTEGER, song_id TEXT NOT NULL, played_ms INTEGER NOT NULL, seen_ms INTEGER NOT NULL,
			PRIMARY KEY (user_id, song_id, played_ms))`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// A normal play, one from the future, one from 1970 of a song that is gone.
	if _, err := d.Exec("INSERT INTO play_keys VALUES (1, 'so-1', ?, ?), (1, 'so-1', ?, ?), (1, 'so-9', 1000, ?)",
		now-50, now, now+99999999, now, now); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		tx, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := migratePlayHistory(tx); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	for q, want := range map[string]int64{
		"SELECT COUNT(*) FROM play_history":                                                    3,
		"SELECT COUNT(*) FROM play_history WHERE title = 'T' AND artist = 'A' AND album = 'B'": 2,
		"SELECT played_ms FROM play_history WHERE sent_ms = 1799999999950":                     now - 50,
		"SELECT played_ms FROM play_history WHERE sent_ms > 1800000000000":                     now,
		"SELECT played_ms FROM play_history WHERE song_id = 'so-9'":                            now - 31536000000,
		"SELECT play_count FROM play_counts":                                                   7,
		"SELECT COUNT(*) FROM sqlite_master WHERE name IN ('play_keys', 'play_keys_seen')":     0,
	} {
		var got int64
		if err := d.QueryRow(q).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %d (%v), want %d", q, got, err, want)
		}
	}
}
