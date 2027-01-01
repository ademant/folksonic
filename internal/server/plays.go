package server

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tsirysndr/tinysonic/internal/models"
)

// A scrobble time more than playFutureSkew ahead is stored as now; one older
// than playMaxAge as now − playMaxAge (#185). Plays queued offline keep their
// time for a year; a future time cannot push a song to the top of the
// recent lists.
const (
	playFutureSkew = 5 * time.Minute
	playMaxAge     = 365 * 24 * time.Hour
)

// clampPlayTime bounds a client's play time, in Unix ms, around nowMs.
func clampPlayTime(t, nowMs int64) int64 {
	switch {
	case t > nowMs+playFutureSkew.Milliseconds():
		return nowMs
	case t < nowMs-playMaxAge.Milliseconds():
		return nowMs - playMaxAge.Milliseconds()
	}
	return t
}

// playStat is one user's count for one song.
type playStat struct {
	Count  int64
	LastMs int64
	// Rating is the caller's star rating (1 to 5, #140), 0 when unrated.
	Rating int64
	// Skips is the caller's client-reported skip count (#250), 0 when none.
	Skips int64
	// BPM is the caller's own tapped tempo, 0 when there is none.
	BPM int64
	// Deviation is the spread of the taps behind BPM, null for older values.
	Deviation sql.NullFloat64
	// Pattern is the bar shape of those taps (#228), nil when none is stored.
	Pattern *userBpmPattern
}

// playStats maps a song ID to the caller's count. A song without plays is
// absent, and a nil map reads as no plays at all.
type playStats map[string]playStat

// playsFor loads the caller's play counts for songs in one query.
func (s *State) playsFor(ctx context.Context, userID int64, songs []models.Song) (playStats, error) {
	ids := make([]any, 0, len(songs))
	for _, sg := range songs {
		ids = append(ids, sg.ID)
	}
	return repoPlayCounts(ctx, s.Pool, userID, ids)
}

// repoPlayCounts reads the counts of ids for one user.
func repoPlayCounts(ctx context.Context, db *sql.DB, userID int64, ids []any) (playStats, error) {
	out := playStats{}
	if len(ids) == 0 {
		return out, nil
	}
	args := append([]any{userID}, ids...)
	rows, err := db.QueryContext(ctx,
		"SELECT song_id, play_count, last_played_ms FROM play_counts "+
			"WHERE user_id = ? AND song_id IN ("+placeholders(len(ids))+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var p playStat
		if err := rows.Scan(&id, &p.Count, &p.LastMs); err != nil {
			return nil, err
		}
		out[id] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// A song may be rated without any plays, so ratings get their own query.
	rated, err := db.QueryContext(ctx,
		"SELECT song_id, rating FROM user_ratings "+
			"WHERE user_id = ? AND song_id IN ("+placeholders(len(ids))+")", args...)
	if err != nil {
		return nil, err
	}
	defer rated.Close()
	for rated.Next() {
		var id string
		var rating int64
		if err := rated.Scan(&id, &rating); err != nil {
			return nil, err
		}
		p := out[id]
		p.Rating = rating
		out[id] = p
	}
	if err := rated.Err(); err != nil {
		return nil, err
	}
	// Skips are reported by the client and are not plays, so they get their own
	// query; a song can have skips and no plays.
	skips, err := repoSkipTotals(ctx, db, userID, ids)
	if err != nil {
		return nil, err
	}
	for id, n := range skips {
		p := out[id]
		p.Skips = n
		out[id] = p
	}
	// A song can have a personal BPM without plays or a rating, so it gets its
	// own query too.
	bpms, err := db.QueryContext(ctx,
		"SELECT song_id, bpm, deviation, beats_per_bar, steps_per_beat, tapped, positions, position_deviations FROM user_bpms "+
			"WHERE user_id = ? AND song_id IN ("+placeholders(len(ids))+")", args...)
	if err != nil {
		return nil, err
	}
	defer bpms.Close()
	for bpms.Next() {
		var id string
		var bpm int64
		var deviation sql.NullFloat64
		var beats, steps sql.NullInt64
		var tapped, positions, deviations sql.NullString
		if err := bpms.Scan(&id, &bpm, &deviation, &beats, &steps, &tapped, &positions, &deviations); err != nil {
			return nil, err
		}
		p := out[id]
		p.BPM = bpm
		p.Deviation = deviation
		p.Pattern = decodeUserBpmPattern(beats, steps, tapped, positions, deviations)
		out[id] = p
	}
	return out, bpms.Err()
}

// play is one play of a scrobble request.
type play struct {
	songID string
	// sentMs is the time as the client sent it, the key that recognises a
	// repeated submission; playedMs is the same time within bounds (#185).
	sentMs, playedMs int64
	client           string
	// listenedMs and source are optional details, null when not given (#279).
	listenedMs sql.NullInt64
	source     sql.NullString
}

// repoRecordPlays counts plays for userID in one transaction, so an error
// leaves none of them counted (#280). Each play gets a row in the history. A
// play whose row already exists is a retry and is not counted again; one whose
// song has just left the library is not counted either.
func repoRecordPlays(ctx context.Context, db *sql.DB, userID int64, plays []play) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, p := range plays {
		res, err := tx.ExecContext(ctx,
			"INSERT INTO play_history (user_id, song_id, sent_ms, played_ms, client, title, artist, album, genre, duration_ms, listened_ms, source) "+
				"SELECT ?, id, ?, ?, ?, title, artist, album, genre, duration_ms, ?, ? FROM songs WHERE id = ? "+
				"ON CONFLICT(user_id, song_id, sent_ms) DO NOTHING",
			userID, p.sentMs, p.playedMs, p.client, p.listenedMs, p.source, p.songID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO play_counts (user_id, song_id, play_count, last_played_ms) VALUES (?, ?, 1, ?) "+
				"ON CONFLICT(user_id, song_id) DO UPDATE SET "+
				"play_count = play_count + 1, last_played_ms = MAX(last_played_ms, excluded.last_played_ms)",
			userID, p.songID, p.playedMs); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// repoWindowPlayTotals counts the plays of ids for one user since sinceMs.
func repoWindowPlayTotals(ctx context.Context, db *sql.DB, userID int64, ids []any, sinceMs int64) (map[string]int64, error) {
	return repoCountBySong(ctx, db, "play_history", "played_ms", userID, ids, sinceMs)
}

// repoCountBySong counts one user's rows per song in table since sinceMs.
// table and timeCol are fixed names from this package, never input.
func repoCountBySong(ctx context.Context, db *sql.DB, table, timeCol string, userID int64, ids []any, sinceMs int64) (map[string]int64, error) {
	out := map[string]int64{}
	if len(ids) == 0 {
		return out, nil
	}
	args := append([]any{userID, sinceMs}, ids...)
	rows, err := db.QueryContext(ctx,
		"SELECT song_id, COUNT(*) FROM "+table+
			" WHERE user_id = ? AND "+timeCol+" >= ? AND song_id IN ("+placeholders(len(ids))+") GROUP BY song_id", args...)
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

// playSources are the values of tinysonicSource: where a play was started.
var playSources = []string{"radio", "playlist", "album", "artist", "search", "random", "other"}

// maxListenedMs bounds a reported listening time. It may exceed the song's
// length, for example after jumping back.
const maxListenedMs = 24 * 60 * 60 * 1000

// playListened reads the i-th tinysonicListened value in ms. Anything that is
// no positive number means unknown, and never makes the scrobble fail.
func playListened(values []string, i int) sql.NullInt64 {
	if i >= len(values) {
		return sql.NullInt64{}
	}
	n, err := strconv.ParseInt(values[i], 10, 64)
	if err != nil || n <= 0 {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: min(n, maxListenedMs), Valid: true}
}

// playSource reads the source of the i-th play: a single tinysonicSource
// applies to all of them. An unknown value is stored as unknown.
func playSource(values []string, i int) sql.NullString {
	if len(values) == 1 {
		i = 0
	}
	if i >= len(values) || !slices.Contains(playSources, values[i]) {
		return sql.NullString{}
	}
	return sql.NullString{String: values[i], Valid: true}
}

// maxClientName bounds the client name stored with a play, in characters.
const maxClientName = 64

func playClient(r *http.Request) string {
	c := []rune(strings.ToValidUTF8(queryFirst(r, "c"), ""))
	return string(c[:min(len(c), maxClientName)])
}
