package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/tsirysndr/tinysonic/internal/logging"
	"github.com/tsirysndr/tinysonic/internal/scanner"
)

// Cleaning up duplicates (#288): a librarian merges copies of a song into the one
// to keep. scanner.Merge does the work.

// followMerged makes a request for a song that was merged into another one a
// request for that one: a client may know the old ID for a while, and what it
// sends counts for the kept song.
func (s *State) followMerged(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := params(r)
		var ids []string
		for _, values := range q {
			for _, v := range values {
				if strings.HasPrefix(v, "so-") {
					ids = append(ids, v)
				}
			}
		}
		// The signature of a stream URL covers the ID; lookupSong follows it.
		if len(ids) > 0 && !(isStreamPath(r.URL.Path) && q.Get("sig") != "") {
			kept, err := repoMergedInto(r.Context(), s.Pool, ids)
			if err != nil {
				logging.Errorf("merged songs: %v", err)
			}
			if len(kept) > 0 {
				for _, values := range q {
					for i, v := range values {
						if id, ok := kept[v]; ok {
							values[i] = id
						}
					}
				}
			}
		}
		h(w, r)
	}
}

// repoMergedInto maps those of ids that were merged to the songs that were kept.
func repoMergedInto(ctx context.Context, db *sql.DB, ids []string) (map[string]string, error) {
	js, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, "SELECT id, kept_id FROM hidden_songs WHERE id IN (SELECT value FROM json_each(?))", string(js))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out map[string]string
	for rows.Next() {
		var id, kept string
		if err := rows.Scan(&id, &kept); err != nil {
			return nil, err
		}
		if out == nil {
			out = map[string]string{}
		}
		out[id] = kept
	}
	return out, rows.Err()
}

// APIDuplicatesMerge merges songs into the one to keep:
// {"keep": "so-…", "merge": ["so-…"], "dryRun": true}.
func (s *State) APIDuplicatesMerge(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireLibrarian(w, r); !ok {
		return
	}
	var body struct {
		Keep   string   `json:"keep"`
		Merge  []string `json:"merge"`
		DryRun bool     `json:"dryRun"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	res, err := scanner.Merge(r.Context(), s.Pool, body.Keep, body.Merge, body.DryRun, s.Progress)
	if err != nil {
		writeMergeError(w, "merge", err)
		return
	}
	writeJSON(w, http.StatusOK, J{"dryRun": body.DryRun, "result": res})
}

func writeMergeError(w http.ResponseWriter, what string, err error) {
	switch {
	case errors.Is(err, scanner.ErrUnknownSong):
		writeAPIError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, scanner.ErrMergeSelf), errors.Is(err, scanner.ErrNothing):
		writeAPIError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, scanner.ErrFileGone):
		writeAPIError(w, http.StatusConflict, err.Error())
	default:
		logging.Errorf("%s: %v", what, err)
		writeAPIErrorCode(w, http.StatusInternalServerError, codeDatabaseError, "the change was not made")
	}
}

// APIDuplicatesHidden lists the hidden copies, the last one first.
func (s *State) APIDuplicatesHidden(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireLibrarian(w, r); !ok {
		return
	}
	rows, err := s.Pool.QueryContext(r.Context(), `SELECT h.id, h.path, h.title, h.artist, h.album, h.suffix, h.bitrate, h.duration_ms / 1000,
		COALESCE(h.file_size, 0), h.hidden_at, h.kept_id, s.path
		FROM hidden_songs h JOIN songs s ON s.id = h.kept_id ORDER BY h.hidden_at DESC, h.path`)
	if err != nil {
		writeMergeError(w, "hidden copies", err)
		return
	}
	defer rows.Close()
	out := []J{}
	for rows.Next() {
		var id, path, title, artist, album, suffix, at, kept, keptPath string
		var bitrate, duration, size int64
		if err := rows.Scan(&id, &path, &title, &artist, &album, &suffix, &bitrate, &duration, &size, &at, &kept, &keptPath); err != nil {
			writeMergeError(w, "hidden copies", err)
			return
		}
		out = append(out, J{"id": id, "path": path, "title": title, "artist": artist, "album": album, "suffix": suffix,
			"bitRate": bitrate, "duration": duration, "size": size, "hiddenAt": at, "keptId": kept, "keptPath": keptPath})
	}
	if err := rows.Err(); err != nil {
		writeMergeError(w, "hidden copies", err)
		return
	}
	writeJSON(w, http.StatusOK, J{"songs": out})
}

// APIDuplicatesShow makes a hidden copy a song again: {"id": "so-…"}.
func (s *State) APIDuplicatesShow(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireLibrarian(w, r); !ok {
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if err := scanner.ShowHidden(s.Pool, s.MusicDirs, s.CoversDir, s.SongTags, s.Progress, body.ID); err != nil {
		writeMergeError(w, "show hidden copy", err)
		return
	}
	writeJSON(w, http.StatusOK, J{"status": "ok"})
}

// duplicateSong is what helps to choose the copy to keep.
type duplicateSong struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Artist   string `json:"artist"`
	Album    string `json:"album"`
	Path     string `json:"path"`
	Suffix   string `json:"suffix"`
	BitRate  int64  `json:"bitRate"`
	Size     int64  `json:"size"`
	Duration int64  `json:"duration"`
	hash     string
}

// repoDuplicateSongs reads the songs of ids, by ID.
func repoDuplicateSongs(ctx context.Context, db *sql.DB, ids []string) (map[string]duplicateSong, error) {
	js, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT id, title, artist, album, path, suffix, COALESCE(bitrate, 0), COALESCE(filesize, 0),
		duration_ms / 1000, COALESCE(music_hash, '') FROM songs WHERE id IN (SELECT value FROM json_each(?))`, string(js))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]duplicateSong{}
	for rows.Next() {
		var d duplicateSong
		if err := rows.Scan(&d.ID, &d.Title, &d.Artist, &d.Album, &d.Path, &d.Suffix, &d.BitRate, &d.Size, &d.Duration, &d.hash); err != nil {
			return nil, err
		}
		out[d.ID] = d
	}
	return out, rows.Err()
}

// sameAudio reports whether the songs hold the same encoded audio, apart from
// their tags.
func sameAudio(songs []duplicateSong) bool {
	for _, d := range songs {
		if d.hash == "" || d.hash != songs[0].hash {
			return false
		}
	}
	return true
}
