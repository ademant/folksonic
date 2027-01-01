package db

import (
	"database/sql"
	"fmt"
)

// migrateMusicHash (#282, #283) adds what recognises a moved or edited file:
// the hash of its audio without the tags, and its change time (ctime). Both
// are unknown (NULL) for existing songs: the scan records the change time of
// an unchanged file without reading it, and the hashes follow in the
// background. The change time is added to the files the scanner failed on too.
func migrateMusicHash(tx *sql.Tx) error {
	for _, c := range [][2]string{
		{"songs", "music_hash TEXT"},
		{"songs", "file_ctime_ns INTEGER"},
		{"scan_failures", "file_ctime_ns INTEGER"},
	} {
		if err := addColumn(tx, c[0], c[1]); err != nil {
			return err
		}
	}
	_, err := tx.Exec("CREATE INDEX IF NOT EXISTS idx_songs_music_hash ON songs(music_hash)")
	return err
}

// addColumn adds a column given as "name type…" unless the table has it.
func addColumn(tx *sql.Tx, table, column string) error {
	var name string
	if _, err := fmt.Sscan(column, &name); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?", table, name).Scan(&n); err != nil || n > 0 {
		return err
	}
	_, err := tx.Exec("ALTER TABLE " + table + " ADD COLUMN " + column)
	return err
}

// migrateSidecars (#264, #272) records the cover and lyrics files beside a song
// it was read with. Unknown (NULL) makes the next scan read the songs that have
// such files once more.
func migrateSidecars(tx *sql.Tx) error { return addColumn(tx, "songs", "sidecars TEXT") }

// migrateVideos (#281) makes the next scan look at the MP4 files again, so that
// videos added by earlier versions are removed.
func migrateVideos(tx *sql.Tx) error {
	_, err := tx.Exec("UPDATE songs SET mtime = 0 WHERE suffix IN ('mp4', 'm4a', 'aac', 'alac')")
	return err
}
