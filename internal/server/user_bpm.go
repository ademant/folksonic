package server

import (
	"context"
	"database/sql"
	"math"
	"net/http"
	"strconv"

	"github.com/tsirysndr/tinysonic/internal/logging"
)

// Personal BPM. A value tapped by the listener is kept for the caller only,
// apart from songs.bpm, which belongs to tags and analysis. Songs carry it as
// userBpm for the caller only.

const (
	minUserBpm          = 20
	maxUserBpm          = 300
	maxUserBpmDeviation = 300.0
)

// SetUserBpm stores the caller's BPM and the spread of the taps behind it. A
// BPM of 0 removes both. An omitted deviation clears an older one, so the
// spread always describes the BPM stored beside it.
func (s *State) SetUserBpm(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.requireCaller(w, r)
	if !ok {
		return
	}
	id := queryFirst(r, "id")
	if id == "" {
		writeError(w, 10, "Required parameter is missing: id")
		return
	}
	bpm, err := strconv.Atoi(queryFirst(r, "bpm"))
	if err != nil || (bpm != 0 && (bpm < minUserBpm || bpm > maxUserBpm)) {
		writeError(w, 10, "Invalid parameter: bpm must be 0 or a whole number from 20 to 300")
		return
	}
	deviation, ok := requestUserBpmDeviation(r)
	if !ok {
		writeError(w, 10, "Invalid parameter: deviation must be a number from 0 to 300")
		return
	}
	ctx := r.Context()
	song, err := repoFindSong(ctx, s.Pool, id)
	if err != nil {
		logging.Errorf("setUserBpm lookup %s: %v", id, err)
		writeError(w, 0, "database error")
		return
	}
	if song == nil {
		writeError(w, 70, "Song not found")
		return
	}
	if err := repoSetUserBpm(ctx, s.Pool, caller.ID, id, bpm, deviation); err != nil {
		logging.Errorf("setUserBpm %s: %v", id, err)
		writeError(w, 0, "database error")
		return
	}
	writeOK(w, J{})
}

// requestUserBpmDeviation reads the optional tap spread. An absent parameter is
// different from an explicit zero: the first clears, the second is a real,
// perfectly steady set of taps.
func requestUserBpmDeviation(r *http.Request) (*float64, bool) {
	query := r.URL.Query()
	if !query.Has("deviation") {
		return nil, true
	}
	value, err := strconv.ParseFloat(query.Get("deviation"), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > maxUserBpmDeviation {
		return nil, false
	}
	return &value, true
}

// repoSetUserBpm stores a BPM from 20 to 300 with its optional tap spread, or
// removes both when the BPM is 0.
func repoSetUserBpm(ctx context.Context, db *sql.DB, userID int64, songID string, bpm int, deviation *float64) error {
	if bpm == 0 {
		_, err := db.ExecContext(ctx, "DELETE FROM user_bpms WHERE user_id = ? AND song_id = ?", userID, songID)
		return err
	}
	var spread sql.NullFloat64
	if deviation != nil {
		spread = sql.NullFloat64{Float64: *deviation, Valid: true}
	}
	_, err := db.ExecContext(ctx,
		"INSERT INTO user_bpms (user_id, song_id, bpm, deviation) VALUES (?, ?, ?, ?) "+
			"ON CONFLICT(user_id, song_id) DO UPDATE SET bpm = excluded.bpm, deviation = excluded.deviation",
		userID, songID, bpm, spread)
	return err
}
