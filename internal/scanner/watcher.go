package scanner

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/tsirysndr/tinysonic/internal/logging"
)

// watchDebounce is how long we wait after the last Create/Write event for a
// given file before reading its metadata. Without this we'd race against
// in-progress copies and read truncated tag data.
const watchDebounce = 750 * time.Millisecond

// Watch monitors every root recursively and keeps the library in sync with the
// filesystem: new audio files are scanned and inserted, removed files are
// purged from the database. It blocks until ctx is cancelled.
func Watch(ctx context.Context, pool *sql.DB, roots []string, coversDir string, songTags []string, progress *Progress) error {
	return newWatcher(pool, roots, coversDir, songTags, progress, watchDebounce, removeGrace).run(ctx)
}

// watcher is the state of one Watch call. debounce and grace are watchDebounce
// and removeGrace, shorter in tests.
type watcher struct {
	*indexer
	fs      *fsnotify.Watcher
	changed *debouncer
	removed *removalQueue
	// settled runs once no file was read for the grace period, see settle.
	settled *debouncer
	// moving is held for writing while the songs of a renamed folder get their
	// new paths and while missing songs are removed, so that no song is removed
	// on its way. It is held for reading while a file is stored: an album
	// regrouped with half of its songs moved would be split and could lose its
	// ID (#271).
	moving sync.RWMutex
}

func newWatcher(pool *sql.DB, roots []string, coversDir string, songTags []string, progress *Progress, debounce, grace time.Duration) *watcher {
	w := &watcher{indexer: newIndexer(pool, roots, coversDir, songTags, progress)}
	w.changed = newDebouncer(debounce)
	w.removed = newRemovalQueue(grace, w.handleRemoved)
	w.settled = newDebouncer(grace)
	return w
}

func (w *watcher) run(ctx context.Context) error {
	var err error
	if w.fs, err = fsnotify.NewWatcher(); err != nil {
		return err
	}
	defer w.fs.Close()

	for _, root := range w.roots {
		w.progress.watchFailures.Add(int64(addRecursive(w.fs, w.roots, w.progress.rules, root)))
	}
	logging.Infof("watch: monitoring %d music director(ies) for changes (%d directories not watched)", len(w.roots), w.progress.WatchFailures())

	defer w.changed.stopAll()
	defer w.removed.stop()
	defer w.settled.stopAll()

	for {
		select {
		case <-ctx.Done():
			return nil
		case err, ok := <-w.fs.Errors:
			if !ok {
				return nil
			}
			logging.Errorf("watch error: %v", err)
		case ev, ok := <-w.fs.Events:
			if !ok {
				return nil
			}
			w.handleEvent(ev)
		}
	}
}

// schedule reads the file at path once it has been quiet for the debounce time.
func (w *watcher) schedule(path string) {
	w.changed.schedule(path, func() { w.read(path) })
}

// settle moves the stars of renamed albums and artists and removes the empty
// ones. The files of an album are read one by one, so it waits until no file
// was read for the grace period (#262).
func (w *watcher) settle() {
	if err := w.retags.settle(w.pool); err != nil {
		logging.Errorf("watch: removing empty albums and artists: %v", err)
	}
}

// lost collects the songs at and below the paths waiting to be removed whose
// files are gone. A new file may be one of them under another name (#282).
func (w *watcher) lost() *lostSongs {
	var lost lostSongs
	for _, p := range w.removed.paths() {
		songs, err := storedSongs(w.pool, `path = ? OR path LIKE ? ESCAPE '\'`, p, likePrefix(p))
		if err != nil {
			logging.Errorf("watch: songs at %s: %v", p, err)
			continue
		}
		copies, err := hiddenCopies(w.pool, `path = ? OR path LIKE ? ESCAPE '\'`, p, likePrefix(p))
		if err != nil {
			logging.Errorf("watch: hidden copies at %s: %v", p, err)
			continue
		}
		for _, s := range append(songs, copies...) {
			if fileGone(s.path) {
				lost.add(s)
			}
		}
	}
	return &lost
}

// readBeside looks again at the songs in dir, whose cover or lyrics files
// changed. Songs these files do not belong to are not read (#264, #272).
func (w *watcher) readBeside(dir string) {
	paths, err := songPathsUnder(w.pool, dir)
	if err != nil {
		logging.Errorf("watch: songs in %s: %v", dir, err)
		return
	}
	for _, p := range paths {
		if filepath.Dir(p) == dir {
			w.read(p)
		}
	}
}

// applyMarker follows a marker file that was added to dir or removed (#269).
func (w *watcher) applyMarker(dir string) {
	if !w.progress.rules.excluded(w.roots, dir) {
		w.progress.watchFailures.Add(int64(addRecursive(w.fs, w.roots, w.progress.rules, dir)))
		w.progress.rules.walkAudio(w.roots, dir, make(map[string]bool), w.schedule)
		return
	}
	paths, err := songPathsUnder(w.pool, dir)
	if err != nil {
		logging.Errorf("watch: songs below %s: %v", dir, err)
		return
	}
	paths = slices.DeleteFunc(paths, func(p string) bool { return !w.progress.rules.excluded(w.roots, p) })
	if n := w.removeSongs(paths); n > 0 {
		logging.Infof("watch: %s is excluded by %s; removed its %d songs", dir, ignoreMarker, n)
	}
}

func (w *watcher) handleEvent(ev fsnotify.Event) {
	if filepath.Base(ev.Name) == ignoreMarker && ev.Op&(fsnotify.Create|fsnotify.Remove|fsnotify.Rename) != 0 {
		w.changed.schedule(ev.Name, func() { w.applyMarker(filepath.Dir(ev.Name)) })
		return
	}
	if isSidecar(ev.Name) && ev.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) != 0 {
		dir := filepath.Dir(ev.Name)
		// The key is no path of an audio file.
		w.changed.schedule(filepath.Join(dir, "*"), func() { w.readBeside(dir) })
		return
	}
	switch {
	case ev.Op&fsnotify.Create != 0:
		info, err := os.Stat(ev.Name)
		if err != nil {
			return
		}
		if info.IsDir() {
			// A new directory, or a link to one: watched and walked only
			// while it stays inside the music folders (#177).
			if !Contained(w.roots, ev.Name) {
				logging.Warnf("watch: skipping %s: it leads outside the music folders", ev.Name)
				return
			}
			w.progress.watchFailures.Add(int64(addRecursive(w.fs, w.roots, w.progress.rules, ev.Name)))
			w.progress.rules.walkAudio(w.roots, ev.Name, make(map[string]bool), w.schedule)
			return
		}
		if hasAudioExt(ev.Name) {
			w.removed.cancel(ev.Name)
			w.schedule(ev.Name)
		}

	case ev.Op&fsnotify.Write != 0:
		if hasAudioExt(ev.Name) {
			w.removed.cancel(ev.Name)
			w.schedule(ev.Name)
		}

	case ev.Op&(fsnotify.Remove|fsnotify.Rename) != 0:
		// Nothing is deleted yet: the file may be back in a moment (#260).
		w.changed.cancel(ev.Name)
		w.removed.add(ev.Name)
	}
}

// handleRemoved removes the songs at and below paths whose files are still
// gone after the grace period. A file that is back is read as an update.
func (w *watcher) handleRemoved(paths []string) {
	// Songs whose folder is being moved have their new paths after this.
	w.moving.Lock()
	defer w.moving.Unlock()
	gone := map[string][]string{} // by music folder
	seen := map[string]bool{}
	for _, path := range paths {
		songs := []string{path}
		// We don't know whether the path was a file or a directory anymore. A
		// file cannot contain songs, so the directory sweep is only needed for
		// paths that are not audio files. This avoids a full-table LIKE scan
		// on every removed audio file.
		if !hasAudioExt(path) {
			below, err := songPathsUnder(w.pool, path)
			if err != nil {
				logging.Errorf("watch: songs below %s: %v", path, err)
				continue
			}
			songs = append(songs, below...)
		}
		for _, p := range songs {
			if seen[p] {
				continue
			}
			seen[p] = true
			if !fileGone(p) {
				if hasAudioExt(p) {
					w.schedule(p)
				}
				continue
			}
			var known int
			if err := w.pool.QueryRow("SELECT COUNT(*) FROM songs WHERE path = ?", p).Scan(&known); err != nil {
				logging.Errorf("watch: looking up %s: %v", p, err)
			} else if known > 0 {
				root := innermostRoot(w.roots, p)
				gone[root] = append(gone[root], p)
			}
		}
		if fileGone(path) {
			if _, err := w.pool.Exec(`DELETE FROM scan_failures WHERE path = ? OR path LIKE ? ESCAPE '\'`, path, likePrefix(path)); err != nil {
				logging.Errorf("watch delete failures under %s: %v", path, err)
			}
		}
	}
	// First, so a renamed album's star is not removed with its last old song.
	w.settle()
	var kept []string
	defer func() {
		// Last: a song that is removed here may go on with such a copy.
		if err := w.pruneHiddenBelow(paths, kept); err != nil {
			logging.Errorf("watch: hidden copies: %v", err)
		}
	}()
	for root, missing := range gone {
		known, err := songPathsUnder(w.pool, root)
		if err != nil {
			logging.Errorf("watch: songs below %s: %v", root, err)
			continue
		}
		if massRemoval(len(known), len(missing)) {
			b := BlockedRemoval{Folder: root, Missing: len(missing), Known: len(known)}
			logBlocked(b)
			w.progress.addBlocked(b)
			kept = append(kept, root)
			continue
		}
		w.removeSongs(missing)
	}
}

// pruneHiddenBelow is pruneHidden for the hidden copies at and below paths.
func (w *watcher) pruneHiddenBelow(paths, keep []string) error {
	for _, p := range paths {
		if fileGone(p) {
			if err := w.pruneHidden([]string{p}, keep); err != nil {
				return err
			}
		}
	}
	return nil
}

// follow gives the song whose file was moved to path, and the others of its
// folder, their new paths.
func (w *watcher) follow(path string) {
	w.moving.Lock()
	defer w.moving.Unlock()
	var known int
	if err := w.pool.QueryRow("SELECT (SELECT COUNT(*) FROM songs WHERE path = ?1) + (SELECT COUNT(*) FROM hidden_songs WHERE path = ?1)", path).Scan(&known); err != nil {
		logging.Errorf("watch: looking up %s: %v", path, err)
		return
	}
	if known > 0 || !Contained(w.roots, path) {
		return
	}
	root := innermostRoot(w.roots, path)
	s, ok := w.findMoved(path, w.lost(), func(s storedSong) bool {
		// A music folder that is gone or empty may be unmounted; its songs
		// stay there (#270).
		from := innermostRoot(w.roots, s.path)
		return from == root || !emptyDir(from)
	})
	if ok && w.relocate(s, path) {
		w.relocateFolder(filepath.Dir(s.path), filepath.Dir(path))
	}
}

// relocateFolder moves the other songs of a renamed folder along, before the
// first one is read: the album of a song can depend on its folder (#271).
func (w *watcher) relocateFolder(from, to string) {
	if from == to {
		return
	}
	lost := w.lost()
	for _, s := range lost.all() {
		p := filepath.Join(to, filepath.Base(s.path))
		if filepath.Dir(s.path) != from {
			continue
		}
		if m, ok := w.findMoved(p, lost, func(o storedSong) bool { return o.id == s.id }); ok {
			w.relocate(m, p)
		}
	}
}

// emptyDir reports whether dir has no entries or cannot be read.
func emptyDir(dir string) bool {
	f, err := os.Open(dir)
	if err != nil {
		return true
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	return err != nil
}

// innermostRoot is the deepest music folder that contains path.
func innermostRoot(roots []string, path string) string {
	best := ""
	for _, r := range rootsOf(roots, path) {
		if len(r) > len(best) {
			best = r
		}
	}
	return best
}

// watchScans is how many files the watcher reads at once. A bulk copy fires
// one debounced scan per file at the same moment; without a limit every one
// would read its tags and cover at once (#252).
var watchScans = make(chan struct{}, 2)

func (w *watcher) read(path string) {
	// File may have vanished between event and debounce fire.
	if _, err := os.Stat(path); err != nil || w.progress.rules.excluded(w.roots, path) {
		return
	}
	watchScans <- struct{}{}
	defer func() { <-watchScans }()
	w.follow(path)
	// process contains parser panics (#219); a file it could not read is
	// recorded and not retried until it changes.
	w.moving.RLock()
	res, id, err := w.process(path)
	w.moving.RUnlock()
	if err != nil {
		logging.Warnf("watch process %s: %v", path, err)
		return
	}
	switch res {
	case resultInserted:
		logging.Infof("watch: added %s", path)
	case resultUpdated:
		logging.Infof("watch: updated %s", path)
	default:
		return
	}
	// A new song can join two albums as well.
	w.settled.schedule("", w.settle)
	w.progress.songChanged(id)
	w.progress.changed()
}

// addRecursive watches root and every directory below it. It returns how many
// directories could not be watched, for example at the inotify watch limit.
// Those directories stay out of sync until the next restart, so the count is
// surfaced in getScanStatus rather than only written to the log. Excluded
// folders are not watched, except for one with a marker file, to notice when the
// marker goes.
func addRecursive(w *fsnotify.Watcher, roots []string, rules Rules, root string) int {
	failures := 0
	_ = filepath.WalkDir(root, func(path string, dirEntry os.DirEntry, err error) error {
		if err != nil {
			// Don't abort the whole walk on a single unreadable dir.
			logging.Warnf("watch walk %s: %v", path, err)
			failures++
			return nil
		}
		if !dirEntry.IsDir() {
			return nil
		}
		out := rules.excluded(roots, path)
		if out && !marked(path) {
			return filepath.SkipDir
		}
		if err := w.Add(path); err != nil {
			logging.Warnf("watch add %s: %v", path, err)
			failures++
		}
		if out {
			return filepath.SkipDir
		}
		return nil
	})
	return failures
}

// DeletePath removes the song at path from the library and prunes its album
// and artist if they no longer have any songs. It returns the removed song's
// id, or "" when no song has that path.
func DeletePath(pool *sql.DB, path string) (string, error) {
	tx, err := pool.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	songID, err := deleteSong(tx, path)
	if err != nil || songID == "" {
		return "", err
	}
	if err := markModified(tx); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	logging.Infof("removed %s from the library", path)
	return songID, nil
}

// deleteSong is DeletePath inside tx.
func deleteSong(tx *sql.Tx, path string) (string, error) {
	var songID, albumID string
	var group sql.NullString
	err := tx.QueryRow(
		"SELECT id, album_id, album_group FROM songs WHERE path = ?", path,
	).Scan(&songID, &albumID, &group)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	artists, err := queryIDs(tx, `SELECT artist_id FROM song_artists WHERE song_id = ?1 UNION SELECT artist_id FROM songs WHERE id = ?1
		UNION SELECT artist_id FROM album_artists WHERE album_id = ?2 UNION SELECT artist_id FROM albums WHERE id = ?2`, songID, albumID)
	if err != nil {
		return "", err
	}
	for _, q := range []string{
		"DELETE FROM songs WHERE id = ?",
		"DELETE FROM playlist_songs WHERE song_id = ?",
		"DELETE FROM starred WHERE id = ?",
	} {
		if _, err := tx.Exec(q, songID); err != nil {
			return "", err
		}
	}
	// What is left may be another album: of a compilation, one artist's songs.
	albums := []string{albumID}
	if group.Valid {
		moves, err := regroup(tx, group.String, "", albumID)
		if err != nil {
			return "", err
		}
		for _, m := range moves {
			albums = append(albums, m.from)
		}
	}
	for _, id := range albums {
		if err := pruneAlbum(tx, id); err != nil {
			return "", err
		}
	}
	for _, id := range artists {
		if err := pruneArtist(tx, id); err != nil {
			return "", err
		}
	}
	return songID, nil
}

func pruneAlbum(tx *sql.Tx, albumID string) error {
	return prune(tx, "albums", "NOT EXISTS (SELECT 1 FROM songs WHERE album_id = ?1)", albumID)
}

func pruneArtist(tx *sql.Tx, artistID string) error {
	return prune(tx, "artists", `NOT EXISTS (SELECT 1 FROM songs WHERE artist_id = ?1) AND NOT EXISTS (SELECT 1 FROM albums WHERE artist_id = ?1)
		AND NOT EXISTS (SELECT 1 FROM song_artists WHERE artist_id = ?1) AND NOT EXISTS (SELECT 1 FROM album_artists WHERE artist_id = ?1)`, artistID)
}

// prune deletes the row id of table and its stars when unused holds.
func prune(tx *sql.Tx, table, unused, id string) error {
	res, err := tx.Exec("DELETE FROM "+table+" WHERE id = ?1 AND "+unused, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	_, err = tx.Exec("DELETE FROM starred WHERE id = ?", id)
	return err
}

type debouncer struct {
	mu      sync.Mutex
	pending map[string]*time.Timer
	delay   time.Duration
}

func newDebouncer(delay time.Duration) *debouncer {
	return &debouncer{pending: map[string]*time.Timer{}, delay: delay}
}

func (d *debouncer) schedule(key string, fn func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if t, ok := d.pending[key]; ok {
		t.Stop()
	}
	d.pending[key] = time.AfterFunc(d.delay, func() {
		d.mu.Lock()
		delete(d.pending, key)
		d.mu.Unlock()
		fn()
	})
}

func (d *debouncer) cancel(key string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if t, ok := d.pending[key]; ok {
		t.Stop()
		delete(d.pending, key)
	}
}

func (d *debouncer) stopAll() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for k, t := range d.pending {
		t.Stop()
		delete(d.pending, k)
	}
}

// songPathsUnder returns the stored path of every song below root.
func songPathsUnder(pool *sql.DB, root string) ([]string, error) {
	rows, err := pool.Query(`SELECT path FROM songs WHERE path LIKE ? ESCAPE '\'`, likePrefix(root))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, rows.Err()
}
