package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	mrand "math/rand/v2"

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
	// radioMaxCount is the most songs one call returns.
	radioMaxCount = 50
)

type radioKind string

const (
	radioRandom       radioKind = "random"
	radioStarred      radioKind = "starred"
	radioLessPlayed   radioKind = "lessPlayed"
	radioSimilarTempo radioKind = "similarTempo"
	radioTag          radioKind = "tag"
)

// radioSession is one open radio. seen holds the songs already handed out; a
// song is not repeated until the pool has no unseen song left.
type radioSession struct {
	mu sync.Mutex // held for a whole getRadioSongs call

	id     string
	userID int64
	kind   radioKind
	// seedBPM and seedID are set for similarTempo.
	seedID  string
	seedBPM float64
	// tagName and tagValue are set for tag.
	tagName, tagValue string
	fromYear, toYear  *int64
	genre             string
	seen              map[string]struct{}
	used              time.Time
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

// StartRadio opens a radio. type is random, starred, lessPlayed,
// similarTempo (id: the seed song) or tag (tag: a song_tags name, value: its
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
	case radioSimilarTempo:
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
		writeError(w, 10, "type must be random, starred, lessPlayed, similarTempo or tag")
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
// order, weighted by the caller's recent skips (#250), and none repeats until
// the pool has no unseen song left; then the pool starts again.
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

// radioNext picks up to count unseen songs for sess and records them as seen.
// An empty unseen pool starts the pool again once.
func (s *State) radioNext(ctx context.Context, sess *radioSession, count int, now time.Time) ([]models.Song, error) {
	candidates, err := s.radioCandidates(ctx, sess, now)
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 && len(sess.seen) > 0 {
		sess.seen = map[string]struct{}{}
		if candidates, err = s.radioCandidates(ctx, sess, now); err != nil {
			return nil, err
		}
	}
	picked, err := s.radioPick(ctx, sess.userID, candidates, count, now)
	if err != nil {
		return nil, err
	}
	for _, sg := range picked {
		sess.seen[sg.ID] = struct{}{}
	}
	return picked, nil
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
			" OR s.artist_id IN (SELECT id FROM starred WHERE user_id = ?))")
		args = append(args, sess.userID, sess.userID, sess.userID)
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
		where = append(where, "s.genre = ? COLLATE NOCASE")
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

// radioPick takes count songs of candidates by weight: a song's chance grows
// with its weight from skipWeight, so often-skipped songs are drawn seldom. It
// uses the exponential race: each song gets E/w with E exponential, and the
// smallest keys win.
func (s *State) radioPick(ctx context.Context, userID int64, candidates []models.Song, count int, now time.Time) ([]models.Song, error) {
	if len(candidates) <= count {
		return candidates, nil
	}
	ids := make([]any, 0, len(candidates))
	for _, sg := range candidates {
		ids = append(ids, sg.ID)
	}
	plays, err := s.playsFor(ctx, userID, candidates)
	if err != nil {
		return nil, err
	}
	skips, err := repoWindowSkipTotals(ctx, s.Pool, userID, ids, now.Add(-skipWindow).UnixMilli())
	if err != nil {
		return nil, err
	}
	type keyed struct {
		song models.Song
		key  float64
	}
	keys := make([]keyed, 0, len(candidates))
	for _, sg := range candidates {
		w := skipWeight(skips[sg.ID], plays[sg.ID].Count)
		u := mrand.Float64()
		if u == 0 {
			u = math.SmallestNonzeroFloat64
		}
		keys = append(keys, keyed{song: sg, key: -math.Log(u) / w})
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].key < keys[j].key })
	out := make([]models.Song, 0, count)
	for _, k := range keys[:count] {
		out = append(out, k.song)
	}
	return out, nil
}

// repoWindowSkipTotals counts the skips of ids for one user since sinceMs.
func repoWindowSkipTotals(ctx context.Context, db *sql.DB, userID int64, ids []any, sinceMs int64) (map[string]int64, error) {
	out := map[string]int64{}
	if len(ids) == 0 {
		return out, nil
	}
	args := append([]any{userID, sinceMs}, ids...)
	rows, err := db.QueryContext(ctx,
		"SELECT song_id, COUNT(*) FROM skip_events "+
			"WHERE user_id = ? AND skipped_ms >= ? AND song_id IN ("+placeholders(len(ids))+") GROUP BY song_id", args...)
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
