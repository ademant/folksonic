package server

import (
	"context"
	"database/sql"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/tsirysndr/tinysonic/internal/logging"
)

// Personal BPM. A value tapped by the listener is kept for the caller only,
// apart from songs.bpm, which belongs to tags and analysis. Songs carry it as
// userBpm for the caller only.

const (
	minUserBpm          = 20
	maxUserBpm          = 300
	maxUserBpmDeviation = 300.0
	minPatternBeats     = 2
	maxPatternBeats     = 12
	maxPatternDeviation = 0.5
	// maxPatternTapped is the most tapped steps in one pattern (#230).
	maxPatternTapped = 24
)

// userBpmPattern is the bar shape of the taps behind a personal BPM (#228):
// the beats in the bar, the steps the listener tapped, and where each tapped
// step after the first falls in the bar as a fraction of it, with its spread.
// Positions and Deviations have one value per tapped step after the first.
// StepsPerBeat is 1 (whole beats, version 1) or 2 (half beats, version 2, #230);
// a zero value means 1. Tapped counts steps, so with 2 step 2b-1 is beat b and
// step 2b is the offbeat after it.
type userBpmPattern struct {
	BeatsPerBar  int
	StepsPerBeat int
	Tapped       []int
	Positions    []float64
	Deviations   []float64
}

// steps is the steps per beat, 1 when unset.
func (p *userBpmPattern) steps() int {
	if p.StepsPerBeat == 0 {
		return 1
	}
	return p.StepsPerBeat
}

// SetUserBpm stores the caller's BPM, the spread of the taps behind it and
// their bar pattern. A BPM of 0 removes all of them. An omitted deviation or
// pattern clears the stored one, so each value describes the BPM beside it.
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
	pattern, msg := requestUserBpmPattern(r)
	if msg != "" {
		writeError(w, 10, msg)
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
	if err := repoSetUserBpm(ctx, s.Pool, caller.ID, id, bpm, deviation, pattern); err != nil {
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

// requestUserBpmPattern reads the four pattern parameters and the optional
// stepsPerBeat (#230). None of them means no pattern. Some of them without the
// others, or values that do not form a consistent pattern, return the error
// message and nothing is stored (#228).
func requestUserBpmPattern(r *http.Request) (*userBpmPattern, string) {
	query := r.URL.Query()
	names := []string{"beatsPerBar", "tapped", "positions", "positionDeviations"}
	present := 0
	for _, name := range names {
		if query.Has(name) {
			present++
		}
	}
	if present == 0 {
		if query.Has("stepsPerBeat") {
			return nil, "Invalid parameter: stepsPerBeat must be sent with beatsPerBar, tapped, positions and positionDeviations"
		}
		return nil, ""
	}
	if present != len(names) {
		return nil, "Invalid parameter: beatsPerBar, tapped, positions and positionDeviations must be sent together"
	}
	steps := 1
	if query.Has("stepsPerBeat") {
		n, err := strconv.Atoi(query.Get("stepsPerBeat"))
		if err != nil || (n != 1 && n != 2) {
			return nil, "Invalid parameter: stepsPerBeat must be 1 or 2"
		}
		steps = n
	}
	beats, err := strconv.Atoi(query.Get("beatsPerBar"))
	if err != nil || beats < minPatternBeats || beats > maxPatternBeats {
		return nil, "Invalid parameter: beatsPerBar must be a whole number from 2 to 12"
	}
	tapped, ok := parseIntList(query.Get("tapped"))
	if !ok {
		return nil, "Invalid parameter: tapped must be comma-separated whole numbers"
	}
	positions, ok := parseFloatList(query.Get("positions"))
	if !ok {
		return nil, "Invalid parameter: positions must be comma-separated numbers"
	}
	deviations, ok := parseFloatList(query.Get("positionDeviations"))
	if !ok {
		return nil, "Invalid parameter: positionDeviations must be comma-separated numbers"
	}
	p := &userBpmPattern{BeatsPerBar: beats, StepsPerBeat: steps, Tapped: tapped, Positions: positions, Deviations: deviations}
	if msg := p.check(); msg != "" {
		return nil, "Invalid parameter: " + msg
	}
	return p, ""
}

// check returns the first rule the pattern breaks, or "" when it is valid.
func (p *userBpmPattern) check() string {
	if s := p.steps(); s != 1 && s != 2 {
		return "stepsPerBeat must be 1 or 2"
	}
	if len(p.Tapped) < 2 {
		return "tapped needs at least two steps"
	}
	if len(p.Tapped) > maxPatternTapped {
		return "tapped allows at most 24 steps"
	}
	if p.Tapped[0] != 1 {
		return "tapped must start with 1"
	}
	for i, beat := range p.Tapped {
		if beat > p.BeatsPerBar*p.steps() {
			return "tapped steps must not be more than beatsPerBar times stepsPerBeat"
		}
		if i > 0 && beat <= p.Tapped[i-1] {
			return "tapped must be ascending"
		}
	}
	if len(p.Positions) != len(p.Tapped)-1 {
		return "positions needs one value per tapped beat after the first"
	}
	for i, position := range p.Positions {
		if position <= 0 || position >= 1 {
			return "positions must be strictly between 0 and 1"
		}
		if i > 0 && position <= p.Positions[i-1] {
			return "positions must be ascending"
		}
	}
	if len(p.Deviations) != len(p.Positions) {
		return "positionDeviations needs one value per position"
	}
	for _, d := range p.Deviations {
		if d < 0 || d > maxPatternDeviation {
			return "positionDeviations must be from 0 to 0.5"
		}
	}
	return ""
}

// parseIntList reads a non-empty comma-separated list of whole numbers.
func parseIntList(s string) ([]int, bool) {
	parts := strings.Split(s, ",")
	out := make([]int, 0, len(parts))
	for _, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// parseFloatList reads a non-empty comma-separated list of finite numbers.
func parseFloatList(s string) ([]float64, bool) {
	parts := strings.Split(s, ",")
	out := make([]float64, 0, len(parts))
	for _, part := range parts {
		v, err := strconv.ParseFloat(part, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, false
		}
		out = append(out, v)
	}
	return out, true
}

// joinInts and joinFloats are the stored form of a pattern's lists.
func joinInts(values []int) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = strconv.Itoa(v)
	}
	return strings.Join(parts, ",")
}

func joinFloats(values []float64) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = strconv.FormatFloat(v, 'f', -1, 64)
	}
	return strings.Join(parts, ",")
}

// decodeUserBpmPattern rebuilds a stored pattern. It returns nil when none is
// stored or the stored text does not parse, so a bad row shows no pattern
// rather than a broken one. A NULL steps value is 1, as before version 2.
func decodeUserBpmPattern(beats sql.NullInt64, steps sql.NullInt64, tapped, positions, deviations sql.NullString) *userBpmPattern {
	if !beats.Valid || !tapped.Valid || !positions.Valid || !deviations.Valid {
		return nil
	}
	t, ok1 := parseIntList(tapped.String)
	pos, ok2 := parseFloatList(positions.String)
	dev, ok3 := parseFloatList(deviations.String)
	if !ok1 || !ok2 || !ok3 {
		return nil
	}
	p := &userBpmPattern{BeatsPerBar: int(beats.Int64), StepsPerBeat: 1, Tapped: t, Positions: pos, Deviations: dev}
	if steps.Valid {
		p.StepsPerBeat = int(steps.Int64)
	}
	if p.check() != "" {
		return nil
	}
	return p
}

// json is the pattern as a song carries it in userBpmPattern. stepsPerBeat
// appears only for half beats, so version 1 answers are unchanged (#230).
func (p *userBpmPattern) json() J {
	out := J{
		"beatsPerBar":        p.BeatsPerBar,
		"tapped":             p.Tapped,
		"positions":          p.Positions,
		"positionDeviations": p.Deviations,
	}
	if p.steps() == 2 {
		out["stepsPerBeat"] = 2
	}
	return out
}

// repoSetUserBpm stores a BPM from 20 to 300 with its optional tap spread and
// bar pattern, or removes them all when the BPM is 0. The pattern is written
// whole: a nil pattern clears the stored one.
func repoSetUserBpm(ctx context.Context, db *sql.DB, userID int64, songID string, bpm int, deviation *float64, pattern *userBpmPattern) error {
	if bpm == 0 {
		_, err := db.ExecContext(ctx, "DELETE FROM user_bpms WHERE user_id = ? AND song_id = ?", userID, songID)
		return err
	}
	var spread sql.NullFloat64
	if deviation != nil {
		spread = sql.NullFloat64{Float64: *deviation, Valid: true}
	}
	var beats, steps sql.NullInt64
	var tapped, positions, deviations sql.NullString
	if pattern != nil {
		beats = sql.NullInt64{Int64: int64(pattern.BeatsPerBar), Valid: true}
		steps = sql.NullInt64{Int64: int64(pattern.steps()), Valid: true}
		tapped = sql.NullString{String: joinInts(pattern.Tapped), Valid: true}
		positions = sql.NullString{String: joinFloats(pattern.Positions), Valid: true}
		deviations = sql.NullString{String: joinFloats(pattern.Deviations), Valid: true}
	}
	_, err := db.ExecContext(ctx,
		"INSERT INTO user_bpms (user_id, song_id, bpm, deviation, beats_per_bar, steps_per_beat, tapped, positions, position_deviations) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) "+
			"ON CONFLICT(user_id, song_id) DO UPDATE SET bpm = excluded.bpm, deviation = excluded.deviation, "+
			"beats_per_bar = excluded.beats_per_bar, steps_per_beat = excluded.steps_per_beat, tapped = excluded.tapped, "+
			"positions = excluded.positions, position_deviations = excluded.position_deviations",
		userID, songID, bpm, spread, beats, steps, tapped, positions, deviations)
	return err
}
