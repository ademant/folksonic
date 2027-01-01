package scanner

import (
	"database/sql"
	"errors"
	"os"

	"github.com/tsirysndr/tinysonic/internal/logging"
)

// Hidden copies are songs a librarian merged into another one (#288). Their files
// stay where they are and are known, but are no songs of the library. When the
// file of the kept song goes, a hidden copy takes its place.

// hiddenCopies is storedSongs for the hidden copies.
func hiddenCopies(pool *sql.DB, where string, args ...any) ([]storedSong, error) {
	rows, err := pool.Query("SELECT id, path, file_size, file_mtime_ms, music_hash, kept_id FROM hidden_songs WHERE "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storedSong
	for rows.Next() {
		var s storedSong
		if err := rows.Scan(&s.id, &s.path, &s.size, &s.mtimeMs, &s.hash, &s.keptID); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// isHidden reports whether the file at path is a hidden copy, and keeps what is
// known about the file up to date. New tags leave it hidden. Other audio under
// the same name is another recording, which nobody hid: the entry goes, and
// the file is a new song.
func (ix *indexer) isHidden(path string, info os.FileInfo) (bool, error) {
	found, err := hiddenCopies(ix.pool, "path = ?", path)
	if err != nil || len(found) == 0 {
		return false, err
	}
	h := found[0]
	if h.sameFile(info) {
		return true, nil
	}
	hash := h.hash
	if h.hasHash() {
		if now := ix.hashOf(path); now != noMusicHash && now != h.hash.String {
			logging.Infof("%s holds other music than the hidden copy it was; it is a song again", path)
			_, err := ix.pool.Exec("DELETE FROM hidden_songs WHERE id = ?", h.id)
			return false, err
		}
	}
	_, err = ix.pool.Exec("UPDATE hidden_songs SET file_size = ?, file_mtime_ms = ?, music_hash = ? WHERE id = ?",
		info.Size(), info.ModTime().UnixMilli(), hash, h.id)
	return true, err
}

// takeover is what became of a song whose file is gone.
type takeover int

const (
	noCopy   takeover = iota // it has no hidden copy
	tookCopy                 // it has the file of a hidden copy now
	copyAway                 // its copy is in a folder that looks unmounted
)

// takeCopy gives the song at path, whose file is gone, the file of a hidden copy.
// The song keeps its ID, and with it all user data.
func (ix *indexer) takeCopy(path string) (takeover, error) {
	copies, err := hiddenCopies(ix.pool, "kept_id = (SELECT id FROM songs WHERE path = ?) ORDER BY bitrate DESC, path", path)
	if err != nil {
		return noCopy, err
	}
	result := noCopy
	for _, h := range copies {
		info, err := os.Stat(h.path)
		if err != nil {
			if root := innermostRoot(ix.roots, h.path); root != "" && emptyDir(root) {
				result = copyAway
			}
			continue
		}
		if !info.Mode().IsRegular() || !Contained(ix.roots, h.path) || ix.progress.rules.excluded(ix.roots, h.path) {
			continue
		}
		ok, err := ix.swapIn(h, path)
		if err != nil {
			return noCopy, err
		}
		if !ok {
			continue
		}
		logging.Infof("%s is gone; its hidden copy %s takes its place", path, h.path)
		ix.progress.songChanged(h.keptID)
		if _, _, err := ix.process(h.path); err != nil {
			logging.Warnf("reading %s: %v", h.path, err)
		}
		return tookCopy, nil
	}
	return result, nil
}

// swapIn moves the kept song from path to the file of its hidden copy h.
func (ix *indexer) swapIn(h storedSong, path string) (bool, error) {
	tx, err := ix.pool.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{"DELETE FROM hidden_songs WHERE id = ? AND path = ? AND kept_id = ?", []any{h.id, h.path, h.keptID}},
		{"UPDATE songs SET path = ?, mtime = 0 WHERE id = ? AND path = ?", []any{h.path, h.keptID, path}},
	} {
		res, err := tx.Exec(q.sql, q.args...)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return false, err
		}
	}
	return true, tx.Commit()
}

// pruneHidden forgets the hidden copies below roots whose files are gone. Those
// below keep, and in a folder that looks unmounted, stay.
func (ix *indexer) pruneHidden(roots, keep []string) error {
	copies, err := hiddenCopies(ix.pool, "1=1")
	if err != nil {
		return err
	}
	for _, h := range copies {
		if !underAny(roots, h.path) || underAny(keep, h.path) || !fileGone(h.path) || emptyDir(innermostRoot(ix.roots, h.path)) {
			continue
		}
		if err := ix.forgetHidden(h.path); err != nil {
			return err
		}
	}
	return nil
}

func (ix *indexer) forgetHidden(path string) error {
	res, err := ix.pool.Exec("DELETE FROM hidden_songs WHERE path = ?", path)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		logging.Infof("the hidden copy %s is gone", path)
	}
	return nil
}

// Errors of Merge and ShowHidden that are the caller's.
var (
	ErrUnknownSong = errors.New("unknown song")
	ErrMergeSelf   = errors.New("the song to keep is among those to merge")
	ErrNothing     = errors.New("no song to merge")
	ErrFileGone    = errors.New("the file is not there")
)
