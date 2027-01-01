package server

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"time"
)

// Client-reported skips (#250). A skip is not a play: it changes no play count
// and no scrobble. The client decides what counts as a skip, and sends it only
// in playlist mode. Endless selection (#246) weights songs by their recent skip
// rate, see skipWeight.

// skipWindow is how far back skips count for endless selection. Older skips
// fade out.
const skipWindow = 90 * 24 * time.Hour

// skipWeightFloor is the least weight a song keeps, so a song is never blocked.
const skipWeightFloor = 0.1

// skipWeight is the selection weight of a song given its skips inside the
// window and its all-time plays. The rate is skips / (plays + skips). A song
// without skips keeps weight 1.
//
// Plays are stored as a total and a last time, not per play, so the plays in
// the window cannot be counted: the rate uses all-time plays.
func skipWeight(windowSkips, plays int64) float64 {
	if windowSkips <= 0 {
		return 1
	}
	rate := float64(windowSkips) / float64(plays+windowSkips)
	return max(1-rate, skipWeightFloor)
}

// repoRecordSkip stores one skip of songID for userID at skippedMs. A report
// whose time is already stored is a retry and changes nothing.
func repoRecordSkip(ctx context.Context, db *sql.DB, userID int64, songID string, skippedMs int64) error {
	_, err := repoInsertSkip(ctx, db, userID, songID, skippedMs)
	return err
}

// repoInsertSkip is repoRecordSkip, and reports whether a row was stored.
func repoInsertSkip(ctx context.Context, db *sql.DB, userID int64, songID string, skippedMs int64) (bool, error) {
	res, err := db.ExecContext(ctx,
		"INSERT INTO skip_events (user_id, song_id, skipped_ms) VALUES (?, ?, ?) "+
			"ON CONFLICT(user_id, song_id, skipped_ms) DO NOTHING",
		userID, songID, skippedMs)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// repoSkipTotals counts all skips of ids for one user.
func repoSkipTotals(ctx context.Context, db *sql.DB, userID int64, ids []any) (map[string]int64, error) {
	out := map[string]int64{}
	if len(ids) == 0 {
		return out, nil
	}
	args := append([]any{userID}, ids...)
	rows, err := db.QueryContext(ctx,
		"SELECT song_id, COUNT(*) FROM skip_events "+
			"WHERE user_id = ? AND song_id IN ("+placeholders(len(ids))+") GROUP BY song_id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// repoWindowSkips counts the skips of one song for one user since sinceMs.
func repoWindowSkips(ctx context.Context, db *sql.DB, userID int64, songID string, sinceMs int64) (int64, error) {
	var n int64
	err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM skip_events WHERE user_id = ? AND song_id = ? AND skipped_ms >= ?",
		userID, songID, sinceMs).Scan(&n)
	return n, err
}

// TinysonicSkip records that the caller skipped song id (#250). The optional
// time is the moment of the skip in ms since 1970, as scrobble takes it; a
// missing, zero or future time means now.
func (s *State) TinysonicSkip(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.requireCaller(w, r)
	if !ok {
		return
	}
	id := queryFirst(r, "id")
	if id == "" {
		writeError(w, 10, "Required parameter is missing: id")
		return
	}
	now := time.Now().UnixMilli()
	skippedMs := now
	// explicit is a time the client gave: a repeat of it is a retry. A missing
	// or future time means now, and two such skips in one millisecond are two
	// skips, not a retry (see below).
	explicit := false
	if t := queryFirst(r, "time"); t != "" {
		v, err := strconv.ParseInt(t, 10, 64)
		if err != nil {
			writeError(w, 10, "Invalid parameter: time")
			return
		}
		if v > 0 && v <= now {
			skippedMs = v
			explicit = true
		}
	}
	song, err := repoFindSong(r.Context(), s.Pool, id)
	if err != nil {
		s.dbFailed(w, "skip", err)
		return
	}
	if song == nil {
		writeError(w, 70, "Song not found")
		return
	}
	// An implicit time is bumped by a millisecond until it is free, so two
	// skips reported within one millisecond both count.
	for range 100 {
		inserted, err := repoInsertSkip(r.Context(), s.Pool, caller.ID, id, skippedMs)
		if err != nil {
			s.dbFailed(w, "skip", err)
			return
		}
		if inserted || explicit {
			break
		}
		skippedMs++
	}
	writeOK(w, J{})
}
