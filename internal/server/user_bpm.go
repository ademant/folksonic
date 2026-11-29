package server

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"

	"github.com/tsirysndr/tinysonic/internal/logging"
)

// Personal BPM. A value tapped by the listener is kept for the caller only,
// apart from songs.bpm, which belongs to tags and analysis. Songs carry it as
// userBpm for the caller only.

const (
	minUserBpm = 20
	maxUserBpm = 300
)

// SetUserBpm stores the caller's BPM of a song. A BPM of 0 removes it.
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
	if err := repoSetUserBpm(ctx, s.Pool, caller.ID, id, bpm); err != nil {
		logging.Errorf("setUserBpm %s: %v", id, err)
		writeError(w, 0, "database error")
		return
	}
	writeOK(w, J{})
}

// repoSetUserBpm stores a BPM from 20 to 300, or removes the caller's BPM for 0.
func repoSetUserBpm(ctx context.Context, db *sql.DB, userID int64, songID string, bpm int) error {
	if bpm == 0 {
		_, err := db.ExecContext(ctx, "DELETE FROM user_bpms WHERE user_id = ? AND song_id = ?", userID, songID)
		return err
	}
	_, err := db.ExecContext(ctx,
		"INSERT INTO user_bpms (user_id, song_id, bpm) VALUES (?, ?, ?) "+
			"ON CONFLICT(user_id, song_id) DO UPDATE SET bpm = excluded.bpm",
		userID, songID, bpm)
	return err
}
