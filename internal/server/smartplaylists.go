package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tsirysndr/tinysonic/internal/logging"
	"github.com/tsirysndr/tinysonic/internal/models"
)

// Smart playlists (#293) have rules instead of songs and are filled when they are
// read. Everything personal in the rules (stars, ratings, plays, skips) is the
// owner's.

const (
	maxSmartRules  = 50
	maxSmartSongs  = 5000
	defSmartSongs  = 500
	maxSmartText   = 200
	maxSmartDays   = 36500
	maxPlaylistLen = 200 // of a name
)

// smartRules is the JSON of a smart playlist.
type smartRules struct {
	Match      string      `json:"match"` // all or any
	Rules      []smartRule `json:"rules"`
	Order      string      `json:"order"`
	Descending bool        `json:"descending"`
	Limit      int64       `json:"limit"`
}

type smartRule struct {
	Field string `json:"field"`
	// Tag is the name from song_tags, for the field tag.
	Tag   string          `json:"tag,omitempty"`
	Op    string          `json:"op"`
	Value json.RawMessage `json:"value"`
}

// errBadRules is the part of an error message for rules that are not valid.
var errBadRules = errors.New("invalid rules")

func badRules(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errBadRules, fmt.Sprintf(format, args...))
}

// The SQL of each field, with s for the song and ?1 for the owner. Only this text
// and the operators below reach the query; values are always bound.
type smartField struct {
	kind string // text, number, flag or days
	// text: a query for a row that has the value @; number: the value, NULL when
	// the song has none; flag: the condition; days: a condition for something
	// that happened since @.
	sql string
	// has is a condition for days: without it neither operator matches.
	has string
}

var smartFields = map[string]smartField{
	"title":  {kind: "text", sql: "s.title @"},
	"artist": {kind: "text", sql: "(s.artist @ OR EXISTS (SELECT 1 FROM song_artists l JOIN artists ar ON ar.id = l.artist_id WHERE l.song_id = s.id AND ar.name @))"},
	"album":  {kind: "text", sql: "s.album @"},
	"genre":  {kind: "text", sql: "EXISTS (SELECT 1 FROM song_genres g WHERE g.song_id = s.id AND g.genre @)"},
	// # is the JSON path of the tag.
	"tag":         {kind: "text", sql: "EXISTS (SELECT 1 FROM json_each(s.tags, #) v WHERE v.value @)"},
	"year":        {kind: "number", sql: "s.year"},
	"bpm":         {kind: "number", sql: "s.bpm"},
	"duration":    {kind: "number", sql: "s.duration_ms / 1000"},
	"rating":      {kind: "number", sql: "(SELECT rating FROM user_ratings WHERE user_id = ?1 AND song_id = s.id)"},
	"playCount":   {kind: "number", sql: "COALESCE((SELECT play_count FROM play_counts WHERE user_id = ?1 AND song_id = s.id), 0)"},
	"starred":     {kind: "flag", sql: "EXISTS (SELECT 1 FROM starred WHERE user_id = ?1 AND id = s.id)"},
	"lastPlayed":  {kind: "days", sql: "EXISTS (SELECT 1 FROM play_counts WHERE user_id = ?1 AND song_id = s.id AND last_played_ms >= @)"},
	"lastSkipped": {kind: "days", sql: "EXISTS (SELECT 1 FROM skip_events WHERE user_id = ?1 AND song_id = s.id AND skipped_ms >= @)"},
	"added":       {kind: "days", sql: "unixepoch(s.created_at) * 1000 >= @", has: "s.created_at IS NOT NULL"},
}

// smartOrders are the sort keys; random has none.
var smartOrders = map[string]string{
	"random":     "",
	"title":      "s.title COLLATE NOCASE",
	"year":       "s.year",
	"bpm":        "s.bpm",
	"added":      "s.created_at",
	"playCount":  smartFields["playCount"].sql,
	"lastPlayed": "(SELECT last_played_ms FROM play_counts WHERE user_id = ?1 AND song_id = s.id)",
}

// parseSmartRules reads and checks rules, sent by a client or stored. tags are the
// configured song_tags.
func parseSmartRules(data []byte, tags []string) (smartRules, error) {
	var sr smartRules
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sr); err != nil {
		return sr, badRules("%v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return sr, badRules("more than one JSON value")
	}
	if sr.Match == "" {
		sr.Match = "all"
	}
	if sr.Order == "" {
		sr.Order = "title"
	}
	if sr.Limit == 0 {
		sr.Limit = defSmartSongs
	}
	if sr.Match != "all" && sr.Match != "any" {
		return sr, badRules(`match must be "all" or "any"`)
	}
	if _, ok := smartOrders[sr.Order]; !ok {
		return sr, badRules("unknown order %q", sr.Order)
	}
	if sr.Limit < 1 || sr.Limit > maxSmartSongs {
		return sr, badRules("limit must be between 1 and %d", maxSmartSongs)
	}
	if len(sr.Rules) < 1 || len(sr.Rules) > maxSmartRules {
		return sr, badRules("there must be 1 to %d rules", maxSmartRules)
	}
	for i := range sr.Rules {
		rule := &sr.Rules[i]
		rule.Tag = strings.ToUpper(rule.Tag)
		if rule.Field == "tag" && !slices.Contains(tags, rule.Tag) {
			return sr, badRules("rule %d: %q is not one of the configured song_tags", i+1, rule.Tag)
		}
		if rule.Field != "tag" && rule.Tag != "" {
			return sr, badRules("rule %d: only the field tag takes a tag", i+1)
		}
		if _, err := rule.condition(time.Now(), func(any) string { return "?" }); err != nil {
			return sr, badRules("rule %d: %v", i+1, err)
		}
	}
	return sr, nil
}

// condition is the SQL of a rule. bind adds a parameter and returns its place.
func (rule smartRule) condition(now time.Time, bind func(any) string) (string, error) {
	f, ok := smartFields[rule.Field]
	if !ok {
		return "", fmt.Errorf("unknown field %q", rule.Field)
	}
	badOp := fmt.Errorf("%s has no condition %q", rule.Field, rule.Op)
	number := func(lo, hi float64) (float64, error) {
		var v *float64
		if json.Unmarshal(rule.Value, &v) != nil || v == nil || *v < lo || *v > hi {
			return 0, fmt.Errorf("%s needs a number from %.0f to %.0f", rule.Field, lo, hi)
		}
		return *v, nil
	}
	switch f.kind {
	case "text":
		var v string
		if json.Unmarshal(rule.Value, &v) != nil || v == "" || len(v) > maxSmartText {
			return "", fmt.Errorf("%s needs a text of 1 to %d bytes", rule.Field, maxSmartText)
		}
		var cmp string
		switch rule.Op {
		case "is", "isNot":
			cmp = "= " + bind(v) + " COLLATE NOCASE"
		case "contains":
			if rule.Field == "tag" {
				return "", badOp
			}
			cmp = "LIKE " + bind("%"+strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(v)+"%") + ` ESCAPE '\'`
		default:
			return "", badOp
		}
		q := strings.ReplaceAll(f.sql, "@", cmp)
		if rule.Field == "tag" {
			name, err := json.Marshal(rule.Tag)
			if err != nil {
				return "", err
			}
			q = strings.ReplaceAll(q, "#", bind("$."+string(name)))
		}
		if rule.Op == "isNot" {
			q = "NOT " + q
		}
		return "(" + q + ")", nil
	case "number":
		v, err := number(0, math.MaxInt32)
		if err != nil {
			return "", err
		}
		op, ok := map[string]string{"is": "=", "atLeast": ">=", "atMost": "<="}[rule.Op]
		if !ok {
			return "", badOp
		}
		col := f.sql
		if rule.Field == "bpm" && rule.Op == "is" {
			col = "ROUND(" + col + ")" // as clients show it
		}
		return "COALESCE(" + col + " " + op + " " + bind(v) + ", 0)", nil
	case "flag":
		var v *bool
		if json.Unmarshal(rule.Value, &v) != nil || v == nil {
			return "", fmt.Errorf("%s needs true or false", rule.Field)
		}
		if rule.Op != "is" {
			return "", badOp
		}
		if !*v {
			return "NOT " + f.sql, nil
		}
		return f.sql, nil
	default: // days
		v, err := number(1, maxSmartDays)
		if err != nil {
			return "", err
		}
		q := "(" + strings.ReplaceAll(f.sql, "@", bind(now.Add(-time.Duration(v*24*float64(time.Hour))).UnixMilli())) + ")"
		switch rule.Op {
		case "within":
		case "notWithin":
			q = "NOT " + q
		default:
			return "", badOp
		}
		if f.has != "" {
			q = "(" + f.has + " AND " + q + ")"
		}
		return q, nil
	}
}

// selectSongs returns the IDs of the songs that the rules of the playlist id pick
// for owner, in order, and their total length. A random order stays the same for a
// day, so that a list does not change while it is played.
func (sr smartRules) selectSongs(ctx context.Context, db sqlExec, owner int64, id string, now time.Time) (ids []string, durationMs int64, err error) {
	args := []any{owner}
	bind := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("?%d", len(args))
	}
	conds := make([]string, 0, len(sr.Rules))
	for _, rule := range sr.Rules {
		c, err := rule.condition(now, bind)
		if err != nil {
			return nil, 0, err
		}
		conds = append(conds, c)
	}
	join := " AND "
	if sr.Match == "any" {
		join = " OR "
	}
	// ?1 is bound even if no rule is personal.
	q := "SELECT s.id, s.duration_ms FROM songs s WHERE ?1 IS NOT NULL AND (" + strings.Join(conds, join) + ")"
	if key := smartOrders[sr.Order]; key != "" {
		dir := ""
		if sr.Descending {
			dir = " DESC"
		}
		q += " ORDER BY " + key + dir + " NULLS LAST, s.id LIMIT " + bind(sr.Limit)
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	length := map[string]int64{}
	for rows.Next() {
		var id string
		var ms int64
		if err := rows.Scan(&id, &ms); err != nil {
			return nil, 0, err
		}
		ids, length[id] = append(ids, id), ms
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if sr.Order == "random" {
		ids = shuffledIDs(ids, id+"\x00"+now.Format(time.DateOnly), sr.Limit, 0)
	}
	for _, id := range ids {
		durationMs += length[id]
	}
	return ids, durationMs, nil
}

// repoSmartRules returns the stored rules of a playlist, or nil when it is a list
// of songs.
func repoSmartRules(ctx context.Context, db sqlExec, id string) ([]byte, error) {
	var rules []byte
	err := db.QueryRowContext(ctx, "SELECT rules FROM smart_playlists WHERE playlist_id = ?", id).Scan(&rules)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rules, err
}

// smartSongIDs evaluates the stored rules of a playlist.
func (s *State) smartSongIDs(ctx context.Context, owner int64, id string, rules []byte) ([]string, int64, error) {
	sr, err := parseSmartRules(rules, s.SongTags)
	if err != nil {
		return nil, 0, fmt.Errorf("playlist %s: %w", id, err)
	}
	return sr.selectSongs(ctx, s.Pool, owner, id, time.Now())
}

// playlistSongs reads the songs of a playlist, whatever its kind.
func (s *State) playlistSongs(ctx context.Context, owner int64, id string) (songs []models.Song, smart bool, err error) {
	rules, err := repoSmartRules(ctx, s.Pool, id)
	if err != nil {
		return nil, false, err
	}
	if rules == nil {
		songs, err = repoPlaylistSongs(ctx, s.Pool, id)
		return songs, false, err
	}
	ids, _, err := s.smartSongIDs(ctx, owner, id, rules)
	if err != nil {
		return nil, true, err
	}
	songs, err = s.repoSongsInOrder(ctx, ids)
	return songs, true, err
}

// smartTotals evaluates the smart ones of playlists, for the list of playlists.
func (s *State) smartTotals(ctx context.Context, owner int64, playlists []models.Playlist) (map[string]playlistTotals, error) {
	out := map[string]playlistTotals{}
	rows, err := s.Pool.QueryContext(ctx, "SELECT sp.playlist_id, sp.rules FROM smart_playlists sp JOIN playlists p ON p.id = sp.playlist_id WHERE p.owner_id = ?", owner)
	if err != nil {
		return nil, err
	}
	stored := map[string][]byte{}
	for rows.Next() {
		var id string
		var rules []byte
		if err = rows.Scan(&id, &rules); err != nil {
			break
		}
		stored[id] = rules
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for _, p := range playlists {
		rules, ok := stored[p.ID]
		if !ok {
			continue
		}
		ids, ms, err := s.smartSongIDs(ctx, owner, p.ID, rules)
		if errors.Is(err, errBadRules) {
			// One broken playlist must not hide the others. Opening it says why.
			logging.Warnf("smart playlist: %v", err)
		} else if err != nil {
			return nil, err
		}
		out[p.ID] = playlistTotals{songs: int64(len(ids)), durationMs: ms}
	}
	return out, nil
}

// playlistReadFailed answers for a playlist whose songs cannot be read.
func (s *State) playlistReadFailed(w http.ResponseWriter, what string, err error) {
	if errors.Is(err, errBadRules) {
		logging.Warnf("%s: %v", what, err)
		writeError(w, 0, "The rules of this smart playlist cannot be read any more: "+err.Error())
		return
	}
	s.dbFailed(w, what, err)
}

// errSmartReadonly refuses songs for a smart playlist.
var errSmartReadonly = errors.New("this is a smart playlist: its songs follow from its rules")

// ── /api/smart-playlists ────────────────────────────────────────────────────

func smartJSON(pl *models.Playlist, sr smartRules) J {
	return J{"id": pl.ID, "name": pl.Name, "comment": nsToAny(pl.Comment), "created": pl.CreatedAt, "changed": pl.UpdatedAt, "rules": sr}
}

func (s *State) smartFailed(w http.ResponseWriter, what string, err error) {
	if errors.Is(err, errBadRules) {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	logging.Errorf("%s: %v", what, err)
	writeAPIErrorCode(w, http.StatusInternalServerError, codeDatabaseError, "database error")
}

// smartCounts evaluates rules for the answer.
func (s *State) smartCounts(ctx context.Context, owner int64, id string, sr smartRules, into J) (J, error) {
	ids, ms, err := sr.selectSongs(ctx, s.Pool, owner, id, time.Now())
	into["songCount"], into["duration"] = len(ids), ms/1000
	return into, err
}

// APISmartPlaylists lists the caller's smart playlists with their rules.
func (s *State) APISmartPlaylists(w http.ResponseWriter, r *http.Request) {
	u, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	playlists, err := repoAllPlaylists(r.Context(), s.Pool, u.ID)
	if err != nil {
		s.smartFailed(w, "smart playlists", err)
		return
	}
	out := []J{}
	for i := range playlists {
		rules, err := repoSmartRules(r.Context(), s.Pool, playlists[i].ID)
		if err != nil {
			s.smartFailed(w, "smart playlists", err)
			return
		}
		if rules == nil {
			continue
		}
		sr, err := parseSmartRules(rules, s.SongTags)
		j := smartJSON(&playlists[i], sr)
		if err != nil {
			j["rules"], j["error"] = json.RawMessage(rules), err.Error()
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, J{"playlists": out})
}

// APISmartPreview counts the songs of rules without storing them: {"rules": {…}}.
func (s *State) APISmartPreview(w http.ResponseWriter, r *http.Request) {
	u, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var body struct {
		Rules json.RawMessage `json:"rules"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	sr, err := parseSmartRules(body.Rules, s.SongTags)
	if err == nil {
		var out J
		if out, err = s.smartCounts(r.Context(), u.ID, "", sr, J{}); err == nil {
			writeJSON(w, http.StatusOK, out)
			return
		}
	}
	s.smartFailed(w, "smart playlist preview", err)
}

// APISmartCreate stores a new smart playlist: {"name": "…", "comment": "…", "rules": {…}}.
func (s *State) APISmartCreate(w http.ResponseWriter, r *http.Request) {
	s.saveSmart(w, r, "")
}

// APISmartGet returns one smart playlist of the caller.
func (s *State) APISmartGet(w http.ResponseWriter, r *http.Request) {
	u, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	pl, rules, err := s.findSmart(r.Context(), u.ID, id)
	if err != nil {
		s.smartFailed(w, "smart playlist", err)
		return
	}
	if rules == nil {
		writeAPIError(w, http.StatusNotFound, "no such smart playlist")
		return
	}
	sr, err := parseSmartRules(rules, s.SongTags)
	if err != nil {
		// The client can show and correct them.
		writeJSON(w, http.StatusOK, J{"id": pl.ID, "name": pl.Name, "comment": nsToAny(pl.Comment), "created": pl.CreatedAt,
			"changed": pl.UpdatedAt, "rules": json.RawMessage(rules), "error": err.Error()})
		return
	}
	out, err := s.smartCounts(r.Context(), u.ID, id, sr, smartJSON(pl, sr))
	if err != nil {
		s.smartFailed(w, "smart playlist", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// APISmartUpdate replaces the rules, and the name or comment when given.
func (s *State) APISmartUpdate(w http.ResponseWriter, r *http.Request) {
	s.saveSmart(w, r, r.PathValue("id"))
}

// findSmart returns a smart playlist of owner; rules is nil when there is none.
func (s *State) findSmart(ctx context.Context, owner int64, id string) (*models.Playlist, []byte, error) {
	pl, err := repoFindPlaylist(ctx, s.Pool, owner, id)
	if err != nil || pl == nil {
		return nil, nil, err
	}
	rules, err := repoSmartRules(ctx, s.Pool, id)
	return pl, rules, err
}

// saveSmart creates a smart playlist, or changes the one with the given ID.
func (s *State) saveSmart(w http.ResponseWriter, r *http.Request, id string) {
	u, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var body struct {
		Name    *string         `json:"name"`
		Comment *string         `json:"comment"`
		Rules   json.RawMessage `json:"rules"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Name == nil && id == "" || body.Name != nil && (strings.TrimSpace(*body.Name) == "" || len(*body.Name) > maxPlaylistLen) {
		writeAPIError(w, http.StatusBadRequest, fmt.Sprintf("name must have 1 to %d bytes", maxPlaylistLen))
		return
	}
	ctx, status := r.Context(), http.StatusOK
	sr, err := parseSmartRules(body.Rules, s.SongTags)
	if err != nil {
		s.smartFailed(w, "smart playlist", err)
		return
	}
	stored, err := json.Marshal(sr)
	if err != nil {
		s.smartFailed(w, "smart playlist", err)
		return
	}
	if id != "" {
		if _, rules, err := s.findSmart(ctx, u.ID, id); err != nil {
			s.smartFailed(w, "smart playlist", err)
			return
		} else if rules == nil {
			writeAPIError(w, http.StatusNotFound, "no such smart playlist")
			return
		}
	}
	now := nowISO8601()
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if id == "" {
			id, status = newPlaylistID(), http.StatusCreated
			if err := repoCreatePlaylist(ctx, tx, u.ID, id, *body.Name, now); err != nil {
				return err
			}
		} else if body.Name != nil {
			if err := repoRenamePlaylist(ctx, tx, u.ID, id, *body.Name, now); err != nil {
				return err
			}
		}
		if body.Comment != nil {
			if err := repoSetPlaylistComment(ctx, tx, u.ID, id, *body.Comment, now); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO smart_playlists (playlist_id, rules) VALUES (?, ?)
			ON CONFLICT(playlist_id) DO UPDATE SET rules = excluded.rules`, id, string(stored)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE playlists SET updated_at = ?, updated_ms = ? WHERE id = ?", now, time.Now().UnixMilli(), id)
		return err
	})
	if err != nil {
		s.smartFailed(w, "smart playlist", err)
		return
	}
	pl, err := repoFindPlaylist(ctx, s.Pool, u.ID, id)
	if err == nil && pl == nil {
		err = fmt.Errorf("playlist %s missing after commit", id)
	}
	if err != nil {
		s.smartFailed(w, "smart playlist", err)
		return
	}
	out, err := s.smartCounts(ctx, u.ID, id, sr, smartJSON(pl, sr))
	if err != nil {
		s.smartFailed(w, "smart playlist", err)
		return
	}
	writeJSON(w, status, out)
}
