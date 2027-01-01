package scanner

import (
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/tsirysndr/tinysonic/internal/logging"
	"github.com/tsirysndr/tinysonic/internal/lyrics"
)

// Files beside a song belong to it: the folder's cover image (#264) and the
// song's .lrc lyrics (#272). A song records the names, sizes and modification
// times of those it was read with. When they differ, the song is read again,
// although its own file did not change.

// coverCandidates are the names of folder covers, the preferred ones first.
// Case does not matter.
var coverCandidates = []string{
	"cover.jpg", "cover.jpeg", "cover.png",
	"folder.jpg", "folder.jpeg", "folder.png",
	"front.jpg", "front.png",
	"album.jpg", "album.png",
}

func isSidecar(path string) bool {
	name := strings.ToLower(filepath.Base(path))
	return filepath.Ext(name) == ".lrc" || slices.Contains(coverCandidates, name)
}

// folderFiles are the sidecar files in one folder.
type folderFiles struct {
	covers     []string // names, the preferred ones first
	coverStamp string
	lrc        []string // names, sorted
}

// readFolder lists dir. An unreadable folder has no sidecar files.
func readFolder(dir string) folderFiles {
	var f folderFiles
	entries, err := os.ReadDir(dir) // sorted by name
	if err != nil {
		logging.Debugf("scan: covers and lyrics in %s: %v", dir, err)
		return f
	}
	rank := map[string]int{}
	for _, e := range entries {
		name := e.Name()
		if !isSidecar(name) {
			continue
		}
		if i := slices.Index(coverCandidates, strings.ToLower(name)); i >= 0 {
			f.covers = append(f.covers, name)
			rank[name] = i
		} else {
			f.lrc = append(f.lrc, name)
		}
	}
	sort.SliceStable(f.covers, func(i, j int) bool { return rank[f.covers[i]] < rank[f.covers[j]] })
	for _, name := range f.covers {
		f.coverStamp += stampOf(filepath.Join(dir, name))
	}
	return f
}

// lyricsOf is the name of the lyrics file of the song at path, empty without one.
func (f folderFiles) lyricsOf(path string) string {
	want := fileStem(path) + ".lrc"
	if slices.Contains(f.lrc, want) {
		return want
	}
	for _, name := range f.lrc {
		if strings.EqualFold(name, want) {
			return name
		}
	}
	return ""
}

// stamp identifies the sidecar files the song at path is read with.
func (f folderFiles) stamp(path string) string {
	if name := f.lyricsOf(path); name != "" {
		return f.coverStamp + stampOf(filepath.Join(filepath.Dir(path), name))
	}
	return f.coverStamp
}

// stampOf is empty for anything but a regular file, so a FIFO is never opened
// (#198). A link to a regular file is fine.
func stampOf(path string) string {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	return fmt.Sprintf("%s|%d|%d\n", filepath.Base(path), st.Size(), st.ModTime().UnixNano())
}

// folder lists the sidecar files of dir, once per folder during a scan.
func (ix *indexer) folder(dir string) folderFiles {
	if ix.folders == nil {
		return readFolder(dir)
	}
	f, ok := ix.folders[dir]
	if !ok {
		f = readFolder(dir)
		ix.folders[dir] = f
	}
	return f
}

// findDirCover copies a cover image from the song's folder. It is opened
// through the music folder's os.Root, so a cover.jpg linking outside it is
// ignored (#177). failed reports that there is one which could not be stored.
func findDirCover(roots []string, audioPath, coversDir string) (name string, failed bool) {
	dir := filepath.Dir(audioPath)
	for _, cand := range readFolder(dir).covers {
		p := filepath.Join(dir, cand)
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() || st.Size() > maxCoverBytes {
			continue
		}
		filename, err := copyCover(roots, p, coversDir)
		if err == nil {
			return filename, false
		}
		if !errors.Is(err, errNotImage) && !errors.Is(err, ErrOutsideMusic) {
			logging.Warnf("scan: cover %s: %v", p, err)
			failed = true
		}
	}
	return "", failed
}

// copyCover stores a folder cover. It is opened through OpenContained (#177). Its
// name tells it from an embedded one, which the album prefers.
func copyCover(roots []string, src, coversDir string) (string, error) {
	in, err := OpenContained(roots, src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	if st, err := in.Stat(); err != nil || !st.Mode().IsRegular() {
		return "", errNotImage
	}
	data, err := io.ReadAll(io.LimitReader(in, maxCoverBytes+1))
	if err != nil {
		return "", err
	}
	return storeCover(coversDir, data, ".folder.")
}

// coverPrefix starts the names of stored covers. Until #271 they were named for
// their album, al-….
const coverPrefix = "co-"

var storedCover = regexp.MustCompile(`^(?:al|co)-[0-9a-f]{32}\.`)

// removeUnusedCovers removes the covers in coversDir that no song or album shows
// any more, and their resized copies. Files with other names are left alone.
func removeUnusedCovers(pool *sql.DB, coversDir string, progress *Progress) error {
	progress.covers.Lock()
	defer progress.covers.Unlock()
	rows, err := pool.Query("SELECT cover_art FROM songs WHERE cover_art IS NOT NULL UNION SELECT cover_art FROM albums WHERE cover_art IS NOT NULL")
	if err != nil {
		return err
	}
	defer rows.Close()
	used := map[string]bool{} // without the extension, as resized copies have another
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		used[strings.TrimSuffix(name, filepath.Ext(name))] = true
		used[name] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	n := 0
	for _, dir := range []string{coversDir, filepath.Join(coversDir, "sized")} {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for _, e := range entries {
			name := e.Name()
			if !storedCover.MatchString(name) || !e.Type().IsRegular() || used[name] {
				continue
			}
			if dir != coversDir {
				// <cover>.<step>.<size>.<mtime>.<ext>
				base := name
				for range 4 {
					base = strings.TrimSuffix(base, filepath.Ext(base))
				}
				if used[base] {
					continue
				}
			}
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				return err
			}
			n++
		}
	}
	if n > 0 {
		logging.Infof("removed %d covers that are no longer used", n)
	}
	return nil
}

// fileLyrics reads the .lrc file of the song at path, with the limits of covers
// and tags (#177, #198).
func fileLyrics(roots []string, path string) sql.NullString {
	dir := filepath.Dir(path)
	name := readFolder(dir).lyricsOf(path)
	p := filepath.Join(dir, name)
	if name == "" || stampOf(p) == "" {
		return sql.NullString{}
	}
	f, err := OpenContained(roots, p)
	if err != nil {
		logging.Warnf("scan: lyrics %s: %v", p, err)
		return sql.NullString{}
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxLyricsBytes+1))
	if err != nil || len(b) > maxLyricsBytes {
		logging.Warnf("scan: lyrics %s are ignored: unreadable or over %d bytes", p, maxLyricsBytes)
		return sql.NullString{}
	}
	return lyricsValue(decodeText(b))
}

// decodeText reads UTF-8, UTF-16 with a byte order mark, and takes anything else
// as Latin-1.
func decodeText(b []byte) string {
	var order binary.ByteOrder
	switch {
	case len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE:
		order = binary.LittleEndian
	case len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF:
		order = binary.BigEndian
	case utf8.Valid(b):
		return strings.TrimPrefix(string(b), "\ufeff")
	default:
		r := make([]rune, len(b))
		for i, c := range b {
			r[i] = rune(c)
		}
		return string(r)
	}
	var u []uint16
	for i := 2; i+1 < len(b); i += 2 {
		u = append(u, order.Uint16(b[i:]))
	}
	return string(utf16.Decode(u))
}

// chooseLyrics prefers timed lyrics, and of equal kinds those in the tag.
func chooseLyrics(tag, file sql.NullString) sql.NullString {
	if !tag.Valid || !file.Valid {
		if tag.Valid {
			return tag
		}
		return file
	}
	_, tagTimed := lyrics.Parse(tag.String)
	_, fileTimed := lyrics.Parse(file.String)
	if fileTimed && !tagTimed {
		return file
	}
	return tag
}
