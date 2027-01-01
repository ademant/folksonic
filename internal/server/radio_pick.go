package server

import (
	"context"
	"database/sql"
	"math"
	mrand "math/rand/v2"
	"sort"
	"strings"
	"time"

	"github.com/tsirysndr/tinysonic/internal/models"
)

// Choosing the next radio songs. Every song has a weight: how often the caller
// skipped it lately (#250), and for lessPlayed how seldom it was played (#290).
// The draw is random by weight, and songs that do not fit what came before are
// passed over (#291).

const (
	// radioAlbumWindow and radioAlbumMax: at most so many songs of one album
	// in so many songs in a row.
	radioAlbumWindow = 10
	radioAlbumMax    = 2
	// radioHoldBack is how long a song the caller played or skipped is held
	// back, in every radio.
	radioHoldBack = time.Hour
	// radioRecencyHalf is the time since the last play at which a song has
	// regained half of the weight lessPlayed takes from it.
	radioRecencyHalf = 30 * 24 * time.Hour
)

// radioRule is one preference of the choice. They are given up one after the
// other, in this order, when no song fits.
type radioRule int

const (
	ruleAlbumLimit radioRule = iota
	ruleSameArtist
	ruleJustPlayed
	ruleSameAlbum
	radioRules // the number of rules
)

// radioPicked is a song handed out, as far as the rules need it.
type radioPicked struct{ id, albumID, artist string }

// radioArtist is the artist name to compare neighbours by, empty for names that
// stand for no one artist.
func radioArtist(name string) string {
	switch name = strings.ToLower(strings.TrimSpace(name)); name {
	case "various artists", "various", "unknown artist":
		return ""
	}
	return name
}

// radioNext picks up to count songs for sess and records them. When the unseen
// songs run out, the pool starts again within the same batch. A pool smaller
// than count is returned once.
func (s *State) radioNext(ctx context.Context, sess *radioSession, count int, now time.Time) ([]models.Song, error) {
	candidates, err := s.radioCandidates(ctx, sess, now)
	if err != nil {
		return nil, err
	}
	startedBefore := len(sess.seen) > 0
	picked, err := s.radioPick(ctx, sess, candidates, count, now)
	if err != nil {
		return nil, err
	}
	markSeen(sess, picked)
	if len(picked) == count || !startedBefore {
		return picked, nil
	}
	// The new round leaves out what this batch already has. Afterwards only
	// its own songs count as seen.
	sess.seen = map[string]struct{}{}
	markSeen(sess, picked)
	if candidates, err = s.radioCandidates(ctx, sess, now); err != nil {
		return nil, err
	}
	more, err := s.radioPick(ctx, sess, candidates, count-len(picked), now)
	if err != nil {
		return nil, err
	}
	sess.seen = map[string]struct{}{}
	markSeen(sess, more)
	return append(picked, more...), nil
}

func markSeen(sess *radioSession, songs []models.Song) {
	for _, sg := range songs {
		sess.seen[sg.ID] = struct{}{}
	}
}

// radioPick takes up to count songs of candidates and adds them to the
// session's recent songs. The order is random by weight, by the exponential
// race: each song gets E/w with E exponential, and the smallest keys come
// first. Of that order, each place takes the first song that fits the rules.
func (s *State) radioPick(ctx context.Context, sess *radioSession, candidates []models.Song, count int, now time.Time) ([]models.Song, error) {
	if len(candidates) == 0 || count <= 0 {
		return nil, nil
	}
	ids := make([]any, 0, len(candidates))
	for _, sg := range candidates {
		ids = append(ids, sg.ID)
	}
	weights, err := s.radioWeights(ctx, sess, ids, now)
	if err != nil {
		return nil, err
	}
	type keyed struct {
		song models.Song
		key  float64
	}
	keys := make([]keyed, 0, len(candidates))
	for _, sg := range candidates {
		u := mrand.Float64()
		if u == 0 {
			u = math.SmallestNonzeroFloat64
		}
		keys = append(keys, keyed{song: sg, key: -math.Log(u) / weights.of[sg.ID]})
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].key < keys[j].key })

	held := weights.justPlayed
	// The last songs of the previous round do not open the next one. In a small
	// pool only half of it is held back, or nothing would be left to choose.
	for _, p := range sess.recent[max(0, len(sess.recent)-len(candidates)/2):] {
		held[p.id] = true
	}
	out := make([]models.Song, 0, min(count, len(keys)))
	for len(out) < count && len(keys) > 0 {
		i := 0
	search:
		for dropped := radioRule(0); dropped <= radioRules; dropped++ {
			for i = range keys {
				if sess.fits(keys[i].song, held, dropped) {
					break search
				}
			}
		}
		sg := keys[i].song
		keys = append(keys[:i], keys[i+1:]...)
		out = append(out, sg)
		sess.recent = append(sess.recent, radioPicked{sg.ID, sg.AlbumID, radioArtist(sg.Artist)})
		if n := len(sess.recent) - (radioAlbumWindow - 1); n > 0 {
			sess.recent = sess.recent[n:]
		}
	}
	return out, nil
}

// fits reports whether sg may follow the session's recent songs, with the rules
// before dropped given up.
func (sess *radioSession) fits(sg models.Song, held map[string]bool, dropped radioRule) bool {
	if dropped <= ruleJustPlayed && held[sg.ID] {
		return false
	}
	if len(sess.recent) == 0 {
		return true
	}
	last := sess.recent[len(sess.recent)-1]
	if dropped <= ruleSameAlbum && sg.AlbumID == last.albumID {
		return false
	}
	if artist := radioArtist(sg.Artist); dropped <= ruleSameArtist && artist != "" && artist == last.artist {
		return false
	}
	if dropped <= ruleAlbumLimit {
		n := 0
		for _, p := range sess.recent {
			if p.albumID == sg.AlbumID {
				n++
			}
		}
		return n < radioAlbumMax
	}
	return true
}

// radioWeighing is what the caller's listening says about the candidates.
type radioWeighing struct {
	of         map[string]float64
	justPlayed map[string]bool
}

// radioWeights weighs the songs ids for the session's caller.
func (s *State) radioWeights(ctx context.Context, sess *radioSession, ids []any, now time.Time) (radioWeighing, error) {
	w := radioWeighing{of: make(map[string]float64, len(ids)), justPlayed: map[string]bool{}}
	since, lately := now.Add(-skipWindow).UnixMilli(), now.Add(-radioHoldBack).UnixMilli()
	recentPlays, err := repoWindowPlayTotals(ctx, s.Pool, sess.userID, ids, since)
	if err != nil {
		return w, err
	}
	skips, err := repoWindowSkipTotals(ctx, s.Pool, sess.userID, ids, since)
	if err != nil {
		return w, err
	}
	skippedLately, err := repoWindowSkipTotals(ctx, s.Pool, sess.userID, ids, lately)
	if err != nil {
		return w, err
	}
	plays, err := repoPlayTotals(ctx, s.Pool, sess.userID, ids)
	if err != nil {
		return w, err
	}
	least := int64(math.MaxInt64)
	for _, id := range ids {
		least = min(least, plays[id.(string)].Count)
	}
	for _, v := range ids {
		id := v.(string)
		p := plays[id]
		w.of[id] = skipWeight(skips[id], recentPlays[id])
		if sess.kind == radioLessPlayed {
			w.of[id] *= lessPlayedWeight(p.Count-least, p.Count > 0, now.Sub(time.UnixMilli(p.LastMs)))
		}
		if skippedLately[id] > 0 || p.Count > 0 && p.LastMs >= lately {
			w.justPlayed[id] = true
		}
	}
	return w, nil
}

// lessPlayedWeight makes a song played more often than the least played one of
// the pool clearly rarer. It compares with that song and not with zero, so the
// preference does not fade once every song has been played often. Among songs
// with equal counts, one played longer ago weighs more.
func lessPlayedWeight(more int64, played bool, since time.Duration) float64 {
	w := 1 / float64((1+more)*(1+more))
	if played {
		age := max(0, since.Hours())
		w *= 0.25 + 0.75*age/(age+radioRecencyHalf.Hours())
	}
	return w
}

// repoPlayTotals reads only the play count and last play of ids for one user.
func repoPlayTotals(ctx context.Context, db *sql.DB, userID int64, ids []any) (playStats, error) {
	out := playStats{}
	rows, err := db.QueryContext(ctx,
		"SELECT song_id, play_count, last_played_ms FROM play_counts "+
			"WHERE user_id = ? AND song_id IN ("+placeholders(len(ids))+")", append([]any{userID}, ids...)...)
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
	return out, rows.Err()
}
