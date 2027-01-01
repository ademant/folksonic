package db

import (
	"path/filepath"
	"testing"
)

// An existing library is searchable by Latin spellings after the migration, and
// has every row in the index once (#266).
func TestMigrateSearchLatin(t *testing.T) {
	d, err := Init(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, q := range []string{
		"INSERT INTO artists (id, name, name_lower) VALUES ('ar-1', 'Кино', 'кино')",
		"INSERT INTO albums (id, title, artist, artist_id) VALUES ('al-1', 'Gruppa', 'Кино', 'ar-1')",
		`INSERT INTO songs (id, path, title, artist, artist_id, album, album_id, suffix, content_type)
			VALUES ('so-1', '/m/1.mp3', 'Strauß', 'Кино', 'ar-1', 'Gruppa', 'al-1', 'mp3', 'audio/mpeg')`,
		// As before: an index without the column, with a row twice.
		"DROP TABLE artists_fts",
		"CREATE VIRTUAL TABLE artists_fts USING fts5(id UNINDEXED, name)",
		"INSERT INTO artists_fts (id, name) VALUES ('ar-1', 'Кино'), ('ar-1', 'Кино')",
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for range 2 { // a second run changes nothing
		tx, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := migrateSearchLatin(tx); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		for table, word := range map[string]string{"artists": "kino", "albums": "kino", "songs": "strauss AND kino"} {
			var n int
			if err := d.QueryRow("SELECT COUNT(*) FROM "+table+"_fts WHERE "+table+"_fts MATCH ?", word).Scan(&n); err != nil || n != 1 {
				t.Errorf("%s: %q found %d times, want 1 (%v)", table, word, n, err)
			}
		}
	}
	// An update replaces the entry.
	if _, err := d.Exec("UPDATE artists SET name = 'Aquarium', latin = NULL"); err != nil {
		t.Fatal(err)
	}
	var n, old int
	if err := d.QueryRow("SELECT COUNT(*), COUNT(*) FILTER (WHERE latin <> '') FROM artists_fts").Scan(&n, &old); err != nil || n != 1 || old != 0 {
		t.Errorf("%d entries, %d with the old spelling (%v)", n, old, err)
	}
}
