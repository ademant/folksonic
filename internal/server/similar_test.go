package server

import (
	"database/sql"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/tsirysndr/tinysonic/internal/analysis"
	"github.com/tsirysndr/tinysonic/internal/models"
)

// tune adds a song with the given values; "" leaves one out.
func tune(t *testing.T, s *State, id, artist string, bpm float64, values ...string) {
	t.Helper()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{"INSERT OR IGNORE INTO artists (id, name, name_lower) VALUES (?, ?, ?)", []any{"ar-" + artist, artist, strings.ToLower(artist)}},
		{"INSERT OR IGNORE INTO albums (id, title, artist, artist_id) VALUES (?, 'Al', ?, ?)", []any{"al-" + artist, artist, "ar-" + artist}},
		{`INSERT INTO songs (id, path, title, artist, artist_id, album, album_id, suffix, content_type, bpm)
			VALUES (?1, ?1, ?1, ?2, ?3, 'Al', ?4, 'mp3', 'audio/mpeg', NULLIF(?5, 0))`, []any{"so-" + id, artist, "ar-" + artist, "al-" + artist, bpm}},
	} {
		if _, err := s.Pool.Exec(q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < len(values); i += 2 {
		if _, err := s.Pool.Exec("INSERT INTO song_values (song_id, name, value, changed_ms) VALUES (?, ?, ?, 1)", "so-"+id, values[i], values[i+1]); err != nil {
			t.Fatal(err)
		}
	}
}

func rhythmOf(pulses int, bars float64) string {
	return fmt.Sprintf(`{"pulseSec":0.5,"barPulses":%d,"barsPerMin":%g}`, pulses, bars)
}

// nearest is the exact order from a seed, without variation.
func nearest(t *testing.T, s *State, id string) string {
	t.Helper()
	ix, err := s.loadSounds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(strings.Join(matchIDs(ix.near(ix.byID["so-"+id], 0)), " "), "so-", "")
}

func TestSoundDistance(t *testing.T) {
	s := newTestState(t)
	key := func(k string) string {
		tonic, mode, _ := strings.Cut(k, " ")
		return fmt.Sprintf(`{"tonic":%q,"mode":%q}`, tonic, mode)
	}
	loud := func(l float64) string { return fmt.Sprintf(`{"integratedLufs":%g}`, l) }
	tune(t, s, "waltz", "A", 180, "rhythm", rhythmOf(3, 60), "key", key("C major"), "loudness", loud(-14))
	tune(t, s, "same", "B", 180, "rhythm", rhythmOf(3, 60), "key", key("C major"), "loudness", loud(-14))
	tune(t, s, "relative", "C", 180, "rhythm", rhythmOf(3, 60), "key", key("A minor"), "loudness", loud(-14))
	tune(t, s, "farkey", "D", 180, "rhythm", rhythmOf(3, 60), "key", key("F# major"), "loudness", loud(-14))
	tune(t, s, "half", "E", 90, "rhythm", rhythmOf(3, 30), "key", key("C major"), "loudness", loud(-14))
	tune(t, s, "slow", "F", 110, "rhythm", rhythmOf(3, 36), "key", key("F# major"), "loudness", loud(-30))
	tune(t, s, "polka", "G", 180, "rhythm", rhythmOf(4, 60), "key", key("C major"), "loudness", loud(-14))
	tune(t, s, "nothing", "H", 0)
	tune(t, s, "broken", "I", 180, "rhythm", "no json", "key", `{"tonic":"H"}`)
	got := strings.Fields(nearest(t, s, "waltz"))
	if slices.Contains(got, "nothing") {
		t.Error("a song without any value is called similar")
	}
	place := func(id string) int { return slices.Index(got, id) }
	for _, o := range [][2]string{{"same", "relative"}, {"relative", "farkey"}, {"same", "half"}, {"half", "slow"}, {"slow", "polka"}, {"same", "broken"}, {"broken", "polka"}} {
		if place(o[0]) < 0 || place(o[1]) < 0 || place(o[0]) >= place(o[1]) {
			t.Errorf("%s is not before %s: %v", o[0], o[1], got)
		}
	}
	// A meter from tags decides where both have one.
	if _, err := s.Pool.Exec("UPDATE songs SET meter = CASE id WHEN 'so-same' THEN '4/4' ELSE '3/4' END WHERE id IN ('so-same', 'so-polka', 'so-waltz')"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(nearest(t, s, "waltz")); got[0] != "polka" || got[len(got)-1] != "same" {
		t.Errorf("with meter tags: %v", got)
	}
}

// The unit of a value does not matter, and one that never varies is no problem.
func TestSoundScales(t *testing.T) {
	order := func(unit float64) string {
		s := newTestState(t)
		for i, v := range []float64{3, 9, 4, 8, 2.5, 20} {
			tune(t, s, fmt.Sprint(i), fmt.Sprint(i), float64(100+i*i), "spectral", fmt.Sprintf(`{"complexity":%g,"entropy":5}`, v*unit))
		}
		return nearest(t, s, "0")
	}
	if a, b := order(1), order(1000); a != b || len(strings.Fields(a)) != 5 {
		t.Errorf("order changes with the unit: %q and %q", a, b)
	}
}

func TestSimilarSongsSpreadArtists(t *testing.T) {
	s := newTestState(t)
	tune(t, s, "seed", "Seed", 120)
	for i := range 20 {
		tune(t, s, fmt.Sprintf("one%02d", i), "One", 120)
	}
	answer := func(endpoint, key, count string) []string {
		return ids(call(t, s, "GET", endpoint, url.Values{"id": {"so-seed"}, "count": {count}}, nil).data[key].(map[string]any)["song"])
	}
	if got := answer("getSimilarSongs2", "similarSongs2", "10"); len(got) != 10 {
		t.Errorf("a single artist fills %d of 10", len(got))
	}
	for i := range 20 {
		tune(t, s, fmt.Sprintf("other%02d", i), fmt.Sprintf("Other %d", i), 122)
	}
	n := 0
	got := answer("getSimilarSongs", "similarSongs", "10")
	for _, id := range got {
		if strings.HasPrefix(id, "so-one") {
			n++
		}
	}
	if n != 2 || len(got) != 10 {
		t.Errorf("%d songs of one artist among %v, want 2", n, got)
	}
}

func TestSimilarWithoutAnalysis(t *testing.T) {
	s := pagingFixture(t)
	got := ids(call(t, s, "GET", "getSimilarSongs", url.Values{"id": {"so-1"}}, nil).data["similarSongs"].(map[string]any)["song"])
	if strings.Join(got, ",") != "so-2,so-3" {
		t.Errorf("want the album, then the artist: %v", got)
	}
}

func TestSonicSimilarity(t *testing.T) {
	s := newTestState(t)
	for i := range 9 { // evenly spaced tempos
		tune(t, s, fmt.Sprint(i), "A", 100*math.Pow(2, float64(i)/16))
	}
	tune(t, s, "silent", "B", 0)
	get := func(endpoint string, q url.Values) (ids []string, sim []float64) {
		t.Helper()
		for _, m := range call(t, s, "GET", endpoint, q, nil).data["sonicMatch"].([]any) {
			o := m.(map[string]any)
			ids = append(ids, strings.TrimPrefix(o["entry"].(map[string]any)["id"].(string), "so-"))
			sim = append(sim, o["similarity"].(float64))
		}
		return ids, sim
	}
	list, sim := get("getSonicSimilarTracks", url.Values{"id": {"so-0"}, "count": {"3"}})
	if strings.Join(list, "") != "123" || !slices.IsSortedFunc(sim, func(a, b float64) int { return int(math.Copysign(1, b-a)) }) || sim[0] >= 1 || sim[2] <= 0 {
		t.Errorf("similar tracks: %v %v", list, sim)
	}
	list, sim = get("findSonicPath", url.Values{"startSongId": {"so-0"}, "endSongId": {"so-8"}, "count": {"5"}})
	if strings.Join(list, "") != "02468" || sim[0] != 1 {
		t.Errorf("path: %v %v", list, sim)
	}
	if list, _ = get("findSonicPath", url.Values{"startSongId": {"so-0"}, "endSongId": {"so-silent"}}); strings.Join(list, " ") != "0 silent" {
		t.Errorf("path to a song without values: %v", list)
	}
	if list, _ = get("getSonicSimilarTracks", url.Values{"id": {"so-silent"}}); len(list) != 0 {
		t.Errorf("similar to nothing: %v", list)
	}
	for endpoint, code := range map[string]int{"getSonicSimilarTracks?id=so-x": 70, "getSonicSimilarTracks": 10, "findSonicPath?startSongId=so-0": 10, "findSonicPath?startSongId=so-0&endSongId=so-x": 70} {
		name, query, _ := strings.Cut(endpoint, "?")
		q, _ := url.ParseQuery(query)
		if got := radioErrorCode(t, s, name, q); got != code {
			t.Errorf("%s: code %v, want %v", endpoint, got, code)
		}
	}
	// A similar radio plays the nearest songs, never the seed.
	id := radioStart(t, s, url.Values{"type": {"similar"}, "id": {"so-0"}})
	songs := ids(call(t, s, "GET", "getRadioSongs", url.Values{"id": {id}, "count": {"8"}}, nil).data["radioSongs"].(map[string]any)["song"])
	if len(songs) != 8 || slices.Contains(songs, "so-0") || slices.Contains(songs, "so-silent") {
		t.Errorf("radio: %v", songs)
	}
}

func nstr(v string) sql.NullString   { return sql.NullString{String: v, Valid: true} }
func nflt(v float64) sql.NullFloat64 { return sql.NullFloat64{Float64: v, Valid: true} }

func TestFifths(t *testing.T) {
	for i, k := range []string{"C major", "G major", "D major", "A major", "E major", "B major", "F# major", "Db major", "Ab major", "Eb major", "Bb major", "F major"} {
		p, _ := analysis.ParseKey(k)
		if got := fifths(*p); got != i {
			t.Errorf("%s is %d, want %d", k, got, i)
		}
	}
	for minor, want := range map[string]int{"A minor": 0, "E minor": 1, "D minor": 11, "G# minor": 5, "Cb": -1} {
		p, ok := analysis.ParseKey(minor)
		if ok && fifths(*p) != want {
			t.Errorf("%s is %d, want %d", minor, fifths(*p), want)
		}
	}
}

// A measured loudness stands in for a missing gain tag only (#285).
func TestMeasuredGain(t *testing.T) {
	loud := nstr(`{"integratedLufs":-9.4,"truePeakDbtp":-6.0206}`)
	for name, c := range map[string]struct {
		song models.Song
		want string
	}{
		"measured":        {models.Song{Loudness: loud}, "map[trackGain:-8.6 trackPeak:0.5]"},
		"tag wins":        {models.Song{Loudness: loud, TrackGain: nflt(-3)}, "map[trackGain:-3]"},
		"peak tag stays":  {models.Song{Loudness: loud, TrackPeak: nflt(0.9)}, "map[trackGain:-8.6 trackPeak:0.9]"},
		"silence":         {models.Song{Loudness: nstr(`{"integratedLufs":null,"truePeakDbtp":-90}`)}, "map[]"},
		"opus with gain":  {models.Song{Loudness: loud, BaseGain: nflt(-2)}, "map[baseGain:-2 trackGain:-8.6 trackPeak:0.5]"},
		"does not parse":  {models.Song{Loudness: nstr("x")}, "map[]"},
		"nothing at all":  {models.Song{}, "map[]"},
		"album gain only": {models.Song{Loudness: loud, AlbumGain: nflt(-5)}, "map[albumGain:-5 trackGain:-8.6 trackPeak:0.5]"},
	} {
		if got := fmt.Sprint(map[string]any(replayGain(c.song))); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}
