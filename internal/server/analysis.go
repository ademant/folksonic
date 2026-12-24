package server

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/tsirysndr/tinysonic/internal/logging"
)

// analysisRetryAfter is the Retry-After (seconds) of a 202 response.
const analysisRetryAfter = 30

// APIAnalysis serves the stored analysis of one song: GET /api/analysis?id=.
// It only reads the database; analysis itself runs in background jobs.
//
// Every feature is null when unknown. 404: no such song. 202 with
// Retry-After: automatic analysis is on and some assigned features have no
// result yet; the body has what is known and lists the rest in "pending".
func (s *State) APIAnalysis(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		writeAPIError(w, http.StatusBadRequest, "id is required")
		return
	}
	ctx := r.Context()
	var path string
	var size, mtimeSec int64
	var fileSize, fileMtimeMs sql.NullInt64
	var bpm, bpmConf sql.NullFloat64
	err := s.Pool.QueryRowContext(ctx,
		"SELECT path, filesize, mtime, file_size, file_mtime_ms, bpm, bpm_confidence FROM songs WHERE id = ?", id).
		Scan(&path, &size, &mtimeSec, &fileSize, &fileMtimeMs, &bpm, &bpmConf)
	if errors.Is(err, sql.ErrNoRows) {
		writeAPIError(w, http.StatusNotFound, "song not found")
		return
	}
	if err != nil {
		writeAPIErrorCode(w, http.StatusInternalServerError, codeDatabaseError, "database error")
		return
	}

	out := J{"id": id}
	for _, f := range []string{"waveform", "beats", "bpm", "key", "loudness", "silence", "fingerprint", "onsets", "rhythm", "spectral"} {
		out[f] = nil
	}
	// fileVersion names the file the values belong to. It changes when the
	// file does; the path is hashed, not exposed.
	mtimeMs := mtimeSec * 1000
	if fileSize.Valid && fileMtimeMs.Valid {
		size, mtimeMs = fileSize.Int64, fileMtimeMs.Int64
	}
	sum := sha256.Sum256([]byte(path + "\x00" + strconv.FormatInt(size, 10) + "\x00" + strconv.FormatInt(mtimeMs, 10)))
	out["fileVersion"] = "sha256:" + hex.EncodeToString(sum[:])
	if bpm.Valid {
		out["bpm"] = J{"value": bpm.Float64, "confidence": nfToAny(bpmConf)}
	}

	rows, err := s.Pool.QueryContext(ctx, "SELECT name, value FROM song_values WHERE song_id = ?", id)
	if err != nil {
		writeAPIErrorCode(w, http.StatusInternalServerError, codeDatabaseError, "database error")
		return
	}
	defer rows.Close()
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			writeAPIErrorCode(w, http.StatusInternalServerError, codeDatabaseError, "database error")
			return
		}
		if _, known := out[name]; known && name != "bpm" && json.Valid([]byte(value)) {
			out[name] = json.RawMessage(value)
		}
	}
	if err := rows.Err(); err != nil {
		writeAPIErrorCode(w, http.StatusInternalServerError, codeDatabaseError, "database error")
		return
	}

	p := s.plan()
	if p.Auto {
		pending, err := p.PendingFeatures(ctx, s.Pool, id)
		if err != nil {
			logging.Errorf("analysis %s: pending features: %v", id, err)
		}
		if len(pending) > 0 {
			out["pending"] = pending
			w.Header().Set("Retry-After", strconv.Itoa(analysisRetryAfter))
			writeJSON(w, http.StatusAccepted, out)
			return
		}
	}
	writeAnalysisOK(w, r, out)
}

// writeAnalysisOK answers 200 with an ETag of the body and Cache-Control
// private, no-cache, so a client revalidates and gets 304 when the stored
// analysis is unchanged (#233). The answer depends on the caller's session,
// so it is never kept by a shared cache.
func writeAnalysisOK(w http.ResponseWriter, r *http.Request, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		writeAPIErrorCode(w, http.StatusInternalServerError, codeDatabaseError, "database error")
		return
	}
	body = append(body, '\n')
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, no-cache")
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// etagMatches reports whether an If-None-Match header names etag (weak or
// strong form) or "*".
func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		p := strings.TrimPrefix(strings.TrimSpace(part), "W/")
		if p == etag || p == "*" {
			return true
		}
	}
	return false
}

func nfToAny(f sql.NullFloat64) any {
	if f.Valid {
		return f.Float64
	}
	return nil
}
