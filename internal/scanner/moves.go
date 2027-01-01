package scanner

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/tsirysndr/tinysonic/internal/logging"
)

// A song keeps its ID for life. The ID is derived from the path when the song
// is added and then stays with the row, so a file that is renamed, moved or
// retagged, even all at once, only gets a new path: stars, playlists, counts
// and analysis stay attached (#282). Songs are therefore looked up by path, and
// never by an ID calculated from one.

// storedSong is what the library knows about a song's file.
type storedSong struct {
	id, path      string
	size, mtimeMs sql.NullInt64
	hash          sql.NullString
	keptID        string // set for a hidden copy, see hidden.go
}

func (s storedSong) hasHash() bool { return s.hash.Valid && s.hash.String != noMusicHash }

// sameFile reports whether the file described by info is the stored one, as far
// as size and modification time tell.
func (s storedSong) sameFile(info os.FileInfo) bool {
	return s.size.Valid && s.mtimeMs.Valid && s.size.Int64 == info.Size() && s.mtimeMs.Int64 == info.ModTime().UnixMilli()
}

func storedSongs(pool *sql.DB, where string, args ...any) ([]storedSong, error) {
	rows, err := pool.Query("SELECT id, path, file_size, file_mtime_ms, music_hash FROM songs WHERE "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storedSong
	for rows.Next() {
		var s storedSong
		if err := rows.Scan(&s.id, &s.path, &s.size, &s.mtimeMs, &s.hash); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// hashOf is the music hash of the file at path, empty when it has none. It is
// calculated once per indexer and kept for process, which needs it again.
func (ix *indexer) hashOf(path string) string {
	ix.mu.Lock()
	h, ok := ix.hashes[path]
	ix.mu.Unlock()
	if ok {
		return h
	}
	h, err := musicHash(context.Background(), path)
	if err != nil && !errors.Is(err, errNoMusicHash) {
		logging.Warnf("music hash: %s: %v", path, err)
	}
	ix.mu.Lock()
	ix.hashes[path] = h
	ix.mu.Unlock()
	return h
}

// cachedHash is the hash hashOf calculated before, or unknown.
func (ix *indexer) cachedHash(path string) sql.NullString {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	h, ok := ix.hashes[path]
	return sql.NullString{String: h, Valid: ok}
}

func (ix *indexer) forgetHash(path string) {
	ix.mu.Lock()
	delete(ix.hashes, path)
	ix.mu.Unlock()
}

// lostSongs are songs whose files are gone, by what identifies them.
type lostSongs struct {
	byHash map[string][]storedSong
	byFile map[fileStamp][]storedSong // songs whose hash is not known yet
}

type fileStamp struct{ size, mtimeMs int64 }

func (l *lostSongs) add(s storedSong) {
	if l.byHash == nil {
		l.byHash, l.byFile = map[string][]storedSong{}, map[fileStamp][]storedSong{}
	}
	if s.hasHash() {
		l.byHash[s.hash.String] = append(l.byHash[s.hash.String], s)
	} else if s.size.Valid && s.mtimeMs.Valid {
		k := fileStamp{s.size.Int64, s.mtimeMs.Int64}
		l.byFile[k] = append(l.byFile[k], s)
	}
}

func (l *lostSongs) remove(s storedSong) {
	same := func(o storedSong) bool { return o.id == s.id }
	if s.hasHash() {
		l.byHash[s.hash.String] = slices.DeleteFunc(l.byHash[s.hash.String], same)
	} else {
		k := fileStamp{s.size.Int64, s.mtimeMs.Int64}
		l.byFile[k] = slices.DeleteFunc(l.byFile[k], same)
	}
}

func (l *lostSongs) all() []storedSong {
	return append(slices.Concat(slices.Collect(maps.Values(l.byHash))...), slices.Concat(slices.Collect(maps.Values(l.byFile))...)...)
}

// findMoved returns the one of lost whose audio the file at path holds: by music
// hash, or by size and modification time for songs whose hash is not known
// yet. Songs that allowed refuses are left out. Of several, only the one with
// the same file name counts.
func (ix *indexer) findMoved(path string, lost *lostSongs, allowed func(storedSong) bool) (storedSong, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return storedSong{}, false
	}
	found := slices.Clone(lost.byFile[fileStamp{info.Size(), info.ModTime().UnixMilli()}])
	if len(lost.byHash) > 0 {
		if h := ix.hashOf(path); h != noMusicHash {
			found = append(found, lost.byHash[h]...)
		}
	}
	found = slices.DeleteFunc(found, func(s storedSong) bool { return !allowed(s) })
	if len(found) > 1 {
		// Of a song and its hidden copy, the song gets the file.
		songs := map[string]bool{}
		for _, s := range found {
			songs[s.id] = true
		}
		found = slices.DeleteFunc(found, func(s storedSong) bool { return s.keptID != "" && songs[s.keptID] })
	}
	if len(found) > 1 {
		found = slices.DeleteFunc(found, func(s storedSong) bool { return filepath.Base(s.path) != filepath.Base(path) })
	}
	if len(found) != 1 {
		return storedSong{}, false
	}
	return found[0], true
}

// relocate gives a song its file's new path. It reports false when the song is
// no longer where it was, or the path has a song already. mtime = 0 makes the
// file be read again, since a title may come from the file name.
func (ix *indexer) relocate(s storedSong, path string) bool {
	set := "songs SET path = ?1, mtime = 0"
	if s.keptID != "" {
		set = "hidden_songs SET path = ?1"
	}
	res, err := ix.pool.Exec("UPDATE "+set+` WHERE id = ?2 AND path = ?3
		AND NOT EXISTS (SELECT 1 FROM songs WHERE path = ?1)
		AND NOT EXISTS (SELECT 1 FROM hidden_songs WHERE path = ?1)`, path, s.id, s.path)
	if err != nil {
		logging.Errorf("moving %s to %s: %v", s.path, path, err)
		return false
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false
	}
	logging.Infof("moved: %s is now %s", s.path, path)
	ix.progress.songChanged(s.id)
	return true
}

// relocateMoved finds the files of a scan that belong to songs whose own file
// is gone, and gives those songs their new path. paths are the files found,
// complete and unread the music folders that were read completely and not.
//
// A file is gone only if its music folder was read completely, or if its path
// is in no configured folder any more, as after the whole library was moved.
// A song of a folder that looks unmounted is only matched with files of that
// folder: a copy elsewhere must not take it over (#270).
//
// A song also counts as gone when its path now holds other audio. Moving it
// frees that path, whose file is then looked at again; this follows files that
// were renumbered.
func (ix *indexer) relocateMoved(paths, complete, unread []string, confirmed bool) error {
	songs, err := storedSongs(ix.pool, "1=1")
	if err != nil {
		return err
	}
	copies, err := hiddenCopies(ix.pool, "1=1")
	if err != nil {
		return err
	}
	// Their files are known, and they can be moved as well.
	songs = append(songs, copies...)
	byPath := make(map[string]storedSong, len(songs))
	for _, s := range songs {
		byPath[s.path] = s
	}
	seen := make(map[string]bool, len(paths))
	var unknown []string
	for _, p := range paths {
		seen[p] = true
		if _, ok := byPath[p]; !ok {
			unknown = append(unknown, p)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	var lost lostSongs
	names := map[string]bool{}
	lose := func(s storedSong) {
		lost.add(s)
		names[filepath.Base(s.path)] = true
	}
	known, missing := map[string]int{}, map[string]int{} // by music folder
	for _, s := range songs {
		root := innermostRoot(ix.roots, s.path)
		if s.keptID == "" {
			known[root]++
		}
		switch {
		case root == "":
			lose(s)
		case underAny(unread, s.path) || !underAny(complete, s.path):
		case !seen[s.path]:
			if fileGone(s.path) {
				if s.keptID == "" {
					missing[root]++
				}
				lose(s)
			}
		case s.hasHash():
			if info, err := os.Stat(s.path); err == nil && !s.sameFile(info) {
				if h := ix.hashOf(s.path); h != "" && h != s.hash.String {
					lose(s)
				}
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	// Files that kept their name choose first.
	sort.SliceStable(unknown, func(i, j int) bool {
		return names[filepath.Base(unknown[i])] && !names[filepath.Base(unknown[j])]
	})

	kept := map[string]bool{}
	match := func(otherFolders bool) {
		var left []string
		for queue := unknown; len(queue) > 0; {
			path := queue[0]
			queue = queue[1:]
			root := innermostRoot(ix.roots, path)
			s, ok := ix.findMoved(path, &lost, func(s storedSong) bool {
				from := innermostRoot(ix.roots, s.path)
				return from == "" || from == root || otherFolders && (confirmed || !kept[from])
			})
			if !ok || !ix.relocate(s, path) {
				left = append(left, path)
				continue
			}
			lost.remove(s)
			if from := innermostRoot(ix.roots, s.path); seen[s.path] {
				queue = append(queue, s.path) // freed, and its file is another one
			} else if from != "" && s.keptID == "" {
				missing[from]--
			}
		}
		unknown = left
	}
	match(false)
	// What still counts as unmounted once moves inside the folders are known.
	for root, n := range missing {
		kept[root] = massRemoval(known[root], n)
	}
	match(true)
	return nil
}
