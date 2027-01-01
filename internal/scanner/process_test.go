package scanner

import "database/sql"

// processFile reads one file as the watcher does, without looking for moves.
func processFile(pool *sql.DB, roots []string, path, coversDir string, songTags []string) (processResult, error) {
	res, _, err := newIndexer(pool, roots, coversDir, songTags, &Progress{}).process(path)
	return res, err
}
