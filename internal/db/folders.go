package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
)

// MusicFolder is a configured music folder.
type MusicFolder struct {
	ID   int64
	Path string
	Name string
}

// folderOf selects the folder of a song with the path ref: the innermost one.
func folderOf(ref string) string {
	return "(SELECT f.id FROM music_folders f WHERE f.position IS NOT NULL AND substr(" + ref + ", 1, length(f.prefix)) = f.prefix " +
		"ORDER BY length(f.prefix) DESC LIMIT 1)"
}

// migrateMusicFolders (#267) gives the music folders IDs that do not depend on
// their order in the config, and each song the ID of its folder. A trigger keeps
// that in step with the path; SyncMusicFolders fills both in at every start.
func migrateMusicFolders(tx *sql.Tx) error {
	if err := addColumn(tx, "songs", "folder_id INTEGER"); err != nil {
		return err
	}
	set := "UPDATE songs SET folder_id = " + folderOf("NEW.path") + " WHERE id = NEW.id; END"
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS music_folders (
			id       INTEGER PRIMARY KEY AUTOINCREMENT, -- never used twice
			prefix   TEXT NOT NULL UNIQUE,              -- path with a separator at the end
			name     TEXT NOT NULL,
			position INTEGER                            -- in the config, NULL when it is not there
		)`,
		"CREATE INDEX IF NOT EXISTS idx_songs_folder ON songs(folder_id)",
		"DROP TRIGGER IF EXISTS songs_folder_ai",
		"DROP TRIGGER IF EXISTS songs_folder_au",
		"CREATE TRIGGER songs_folder_ai AFTER INSERT ON songs BEGIN " + set,
		"CREATE TRIGGER songs_folder_au AFTER UPDATE OF path ON songs BEGIN " + set,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// SyncMusicFolders stores the configured folders, in their order, and the folder
// of each song. A known folder keeps its ID and a new one gets the next, so the
// first folder of a new library is 1. When exactly one folder went and one came,
// it was moved and keeps its ID too.
func SyncMusicFolders(ctx context.Context, d *sql.DB, folders []MusicFolder) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	prefixes := make([]string, len(folders))
	for i, f := range folders {
		prefixes[i] = strings.TrimSuffix(f.Path, string(filepath.Separator)) + string(filepath.Separator)
	}
	var known, gone []string
	rows, err := tx.QueryContext(ctx, "SELECT prefix, position IS NOT NULL FROM music_folders")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p string
		var used bool
		if err := rows.Scan(&p, &used); err != nil {
			return err
		}
		known = append(known, p)
		if used && !slices.Contains(prefixes, p) {
			gone = append(gone, p)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	added := slices.DeleteFunc(slices.Clone(prefixes), func(p string) bool { return slices.Contains(known, p) })
	if len(gone) == 1 && len(added) == 1 {
		if _, err := tx.ExecContext(ctx, "UPDATE music_folders SET prefix = ? WHERE prefix = ?", added[0], gone[0]); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE music_folders SET position = NULL"); err != nil {
		return err
	}
	for i, f := range folders {
		// Not an upsert, which would use up an ID at every start.
		res, err := tx.ExecContext(ctx, "UPDATE music_folders SET name = ?, position = ? WHERE prefix = ?", f.Name, i, prefixes[i])
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO music_folders (prefix, name, position) VALUES (?, ?, ?)", prefixes[i], f.Name, i); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE songs SET folder_id = "+folderOf("songs.path")+" WHERE folder_id IS NOT "+folderOf("songs.path")); err != nil {
		return err
	}
	return tx.Commit()
}

// MusicFolders lists the configured folders in their order.
func MusicFolders(ctx context.Context, d *sql.DB) ([]MusicFolder, error) {
	rows, err := d.QueryContext(ctx, "SELECT id, prefix, name FROM music_folders WHERE position IS NOT NULL ORDER BY position")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MusicFolder
	for rows.Next() {
		var f MusicFolder
		if err := rows.Scan(&f.ID, &f.Path, &f.Name); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
