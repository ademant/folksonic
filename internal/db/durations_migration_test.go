package db

import "testing"

// Only songs without a duration in the formats with a new reader are read
// again (#274).
func TestMigrateMoreDurations(t *testing.T) {
	path, done := openTemp(t)
	defer done()
	d, err := Init(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, q := range []string{
		"INSERT INTO artists (id, name, name_lower) VALUES ('ar-1', 'A', 'a')",
		"INSERT INTO albums (id, title, artist, artist_id) VALUES ('al-1', 'B', 'A', 'ar-1')",
		`INSERT INTO songs (id, path, title, artist, artist_id, album, album_id, suffix, content_type, mtime, duration_ms)
		 SELECT 'so-' || column1, '/' || column1, 'T', 'A', 'ar-1', 'B', 'al-1', column2, 'audio/x', 42, column3
		 FROM (VALUES (1, 'wv', 0), (2, 'wv', 5000), (3, 'mp3', 0), (4, 'wma', 0), (5, 'aif', 0), (6, 'ape', 0))`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateMoreDurations(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var ids string
	if err := d.QueryRow("SELECT group_concat(id ORDER BY id) FROM songs WHERE mtime = 0").Scan(&ids); err != nil || ids != "so-1,so-4,so-5" {
		t.Fatalf("songs to read again: %q (%v)", ids, err)
	}
}
