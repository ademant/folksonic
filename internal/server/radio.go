package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tsirysndr/tinysonic/internal/models"
)

// Radio sessions (#246): endless song sessions without repeats. startRadio
// opens a session for one caller and one pool, getRadioSongs hands out the next
// songs. The session is kept in memory; an unknown or expired id gets error 70,
// and the client starts a new radio. Advertised as tinysonicRadio.

const (
	// radioIdle is how long a session lives without a getRadioSongs call.
	radioIdle = 6 * time.Hour
	// radioPerUser caps the open sessions of one caller; the oldest goes first.
	radioPerUser = 4
	// radioMaxSessions caps all open sessions of the server.
	radioMaxSessions = 200
	// radioSample is how many candidates one call weighs. The weights apply
	// inside this sample, so a call reads at most this many rows.
	radioSample = 1000
	// radioSimilarPool is how many songs a similar radio plays before it starts
	// again.
	radioSimilarPool = 200
	// radioMaxCount is the most songs one call returns.
	radioMaxCount = 50
)

type radioKind string

const (
	radioRandom       radioKind = "random"
	radioStarred      radioKind = "starred"
	radioLessPlayed   radioKind = "lessPlayed"
	radioSimilarTempo radioKind = "similarTempo"
	radioSimilar      radioKind = "similar"
	radioTag          radioKind = "tag"
)

// radioSession is one open radio. seen holds the songs already handed out; a
// song is not repeated until the pool has no unseen song left.
type radioSession struct {
	mu sync.Mutex // held for a whole getRadioSongs call

	id     string
	userID int64
	kind   radioKind
	// seedID is set for similar and similarTempo, seedBPM for the latter.
	seedID  string
	seedBPM float64
	// pool holds the songs of a similar radio, nearest first.
	pool []string
	// tagName and tagValue are set for tag.
	tagName, tagValue string
	fromYear, toYear  *int64
	genre             string
	seen              map[string]struct{}
	// recent are the last songs handed out, oldest first, for the rules that
	// spread albums and artists (#291).
	recent []radioPicked
	used   time.Time
}

// radioStore holds the open sessions. The zero value is ready.
type radioStore struct {
	mu       sync.Mutex
	sessions map[string]*radioSession
}

// add stores sess, first dropping idle sessions and the caller's oldest ones
// beyond radioPerUser, and the oldest of all beyond radioMaxSessions.
func (st *radioStore) add(sess *radioSession, now time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.sessions == nil {
		st.sessions = map[string]*radioSession{}
	}
	for id, old := range st.sessions {
		if now.Sub(old.used) > radioIdle {
			delete(st.sessions, id)
		}
	}
	for {
		var mine []*radioSession
		for _, old := range st.sessions {
			if old.userID == sess.userID {
				mine = append(mine, old)
			}
		}
		if len(mine) < radioPerUser {
			break
		}
		st.removeOldest(mine)
	}
	for len(st.sessions) >= radioMaxSessions {
		all := make([]*radioSession, 0, len(st.sessions))
		for _, old := range st.sessions {
			all = append(all, old)
		}
		st.removeOldest(all)
	}
	st.sessions[sess.id] = sess
}

// removeOldest deletes the session used longest ago from list. The caller holds st.mu.
func (st *radioStore) removeOldest(list []*radioSession) {
	var oldest *radioSession
	for _, old := range list {
		if oldest == nil || old.used.Before(oldest.used) {
			oldest = old
		}
	}
	delete(st.sessions, oldest.id)
}

// get returns the caller's session with id and marks it used. Nil means
// unknown, expired, or another user's.
func (st *radioStore) get(id string, userID int64, now time.Time) *radioSession {
	st.mu.Lock()
	defer st.mu.Unlock()
	sess, ok := st.sessions[id]
	if !ok {
		return nil
	}
	if now.Sub(sess.used) > radioIdle {
		delete(st.sessions, id)
		return nil
	}
	if sess.userID != userID {
		return nil
	}
	sess.used = now
	return sess
}

func newRadioID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // crypto/rand does not fail on supported platforms
	return hex.EncodeToString(b)
}

// StartRadio opens a radio. type is random, starred, lessPlayed, similar or
// similarTempo (both with id: the seed song) or tag (tag: a song_tags name, value: its
// value). fromYear, toYear and genre narrow the pool for every type.
func (s *State) StartRadio(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.requireCaller(w, r)
	if !ok {
		return
	}
	sess := &radioSession{
		id:     newRadioID(),
		userID: caller.ID,
		kind:   radioKind(queryFirst(r, "type")),
		seen:   map[string]struct{}{},
		used:   time.Now(),
	}
	switch sess.kind {
	case radioRandom, radioStarred, radioLessPlayed:
	case radioSimilarTempo, radioSimilar:
		id := queryFirst(r, "id")
		if id == "" {
			writeError(w, 10, "Required parameter is missing: id")
			return
		}
		seed, err := repoFindSong(r.Context(), s.Pool, id)
		if err != nil {
			s.dbFailed(w, "StartRadio", err)
			return
		}
		if seed == nil {
			writeError(w, 70, "Song not found")
			return
		}
		if sess.kind == radioSimilar {
			// The pool is fixed here, so that the radio does not drift.
			pool, err := s.similarTo(r.Context(), seed, radioSimilarPool)
			if err != nil {
				s.dbFailed(w, "StartRadio", err)
				return
			}
			for _, p := range pool {
				sess.pool = append(sess.pool, p.ID)
			}
			sess.seedID = id
			break
		}
		if !seed.BPM.Valid {
			writeError(w, 10, "The seed song has no tempo")
			return
		}
		sess.seedID, sess.seedBPM = id, seed.BPM.Float64
	case radioTag:
		name, value := queryFirst(r, "tag"), queryFirst(r, "value")
		if !s.configuredSongTag(name) {
			writeError(w, 10, "tag must be a name listed in song_tags")
			return
		}
		if value == "" {
			writeError(w, 10, "Required parameter is missing: value")
			return
		}
		sess.tagName, sess.tagValue = name, value
	default:
		writeError(w, 10, "type must be random, starred, lessPlayed, similar, similarTempo or tag")
		return
	}
	sess.fromYear = intParamPtr(r, "fromYear")
	sess.toYear = intParamPtr(r, "toYear")
	sess.genre = queryFirst(r, "genre")
	s.radios.add(sess, sess.used)
	writeOK(w, J{"radio": J{"id": sess.id, "type": string(sess.kind)}})
}

// configuredSongTag reports whether name is in song_tags, ignoring case.
func (s *State) configuredSongTag(name string) bool {
	for _, t := range s.SongTags {
		if strings.EqualFold(t, name) {
			return true
		}
	}
	return false
}

// GetRadioSongs returns the next count songs of a radio. Songs come in random
// order, weighted by the caller's recent skips (#250) and spread over albums and
// artists (#291), and none repeats until the pool has no unseen song left; then
// the pool starts again.
func (s *State) GetRadioSongs(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.requireCaller(w, r)
	if !ok {
		return
	}
	id := queryFirst(r, "id")
	if id == "" {
		writeError(w, 10, "Required parameter is missing: id")
		return
	}
	count := 10
	if v := queryFirst(r, "count"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			count = n
		}
	}
	count = int(clamp(int64(count), 1, radioMaxCount))
	now := time.Now()
	sess := s.radios.get(id, caller.ID, now)
	if sess == nil {
		writeError(w, 70, "Radio not found or expired; start a new one")
		return
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	ctx := r.Context()
	picked, err := s.radioNext(ctx, sess, count, now)
	if err != nil {
		s.dbFailed(w, "GetRadioSongs", err)
		return
	}
	plays, err := s.playsFor(ctx, caller.ID, picked)
	if err != nil {
		s.dbFailed(w, "GetRadioSongs", err)
		return
	}
	writeOK(w, J{"radioSongs": J{"song": s.songsJSON(picked, plays)}})
}

// radioCandidates reads up to radioSample unseen songs of the session's pool,
// in the order that suits its kind.
func (s *State) radioCandidates(ctx context.Context, sess *radioSession, now time.Time) ([]models.Song, error) {
	from := "songs s"
	var args []any
	where := []string{"1=1"}
	order := "RANDOM()"
	// orderArgs are the placeholders of ORDER BY; they follow every WHERE argument.
	var orderArgs []any
	switch sess.kind {
	case radioStarred:
		where = append(where, "(s.id IN (SELECT id FROM starred WHERE user_id = ?)"+
			" OR s.album_id IN (SELECT id FROM starred WHERE user_id = ?)"+
			" OR s.id IN (SELECT l.song_id FROM song_artists l JOIN starred st ON st.id = l.artist_id WHERE st.user_id = ?)"+
			" OR s.album_id IN (SELECT l.album_id FROM album_artists l JOIN starred st ON st.id = l.artist_id WHERE st.user_id = ?))")
		args = append(args, sess.userID, sess.userID, sess.userID, sess.userID)
	case radioLessPlayed:
		from = "songs s LEFT JOIN play_counts pc ON pc.song_id = s.id AND pc.user_id = ?"
		args = append(args, sess.userID)
		order = "COALESCE(pc.play_count, 0) ASC, COALESCE(pc.last_played_ms, 0) ASC, RANDOM()"
	case radioSimilarTempo:
		lo, hi := sess.seedBPM*(1-similarTempoWindow), sess.seedBPM*(1+similarTempoWindow)
		where = append(where, "s.bpm IS NOT NULL AND s.id <> ? AND s.bpm BETWEEN ? AND ?")
		args = append(args, sess.seedID, lo, hi)
		order = "ABS(s.bpm - ?) ASC, RANDOM()"
		orderArgs = append(orderArgs, sess.seedBPM)
	case radioSimilar:
		b, err := json.Marshal(sess.pool)
		if err != nil {
			return nil, err
		}
		from = "json_each(?) pool JOIN songs s ON s.id = pool.value"
		args = append(args, string(b))
		order = "pool.key"
	case radioTag:
		where = append(where, "EXISTS (SELECT 1 FROM json_each(s.tags) k"+
			" JOIN json_each(s.tags, '$.\"' || k.key || '\"') v"+
			" WHERE UPPER(k.key) = UPPER(?) AND LOWER(v.value) = LOWER(?))")
		args = append(args, sess.tagName, sess.tagValue)
	}
	if sess.fromYear != nil {
		where = append(where, "s.year >= ?")
		args = append(args, *sess.fromYear)
	}
	if sess.toYear != nil {
		where = append(where, "s.year <= ?")
		args = append(args, *sess.toYear)
	}
	if sess.genre != "" {
		where = append(where, "s.id IN (SELECT song_id FROM song_genres WHERE genre = ?)")
		args = append(args, sess.genre)
	}
	if len(sess.seen) > 0 {
		seen := make([]string, 0, len(sess.seen))
		for id := range sess.seen {
			seen = append(seen, id)
		}
		sort.Strings(seen)
		b, err := json.Marshal(seen)
		if err != nil {
			return nil, err
		}
		where = append(where, "s.id NOT IN (SELECT value FROM json_each(?))")
		args = append(args, string(b))
	}
	args = append(append(args, orderArgs...), radioSample)
	q := "SELECT " + songCols + " FROM " + from + " WHERE " + strings.Join(where, " AND ") +
		" ORDER BY " + order + " LIMIT ?"
	return queryManySongs(ctx, s.Pool, q, args...)
}

// repoWindowSkipTotals counts the skips of ids for one user since sinceMs.
func repoWindowSkipTotals(ctx context.Context, db *sql.DB, userID int64, ids []any, sinceMs int64) (map[string]int64, error) {
	return repoCountBySong(ctx, db, "skip_events", "skipped_ms", userID, ids, sinceMs)
}
