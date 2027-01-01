package server

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"

	"github.com/tsirysndr/tinysonic/internal/analysis"
	"github.com/tsirysndr/tinysonic/internal/models"
)

// Similar songs are found by comparing the stored analysis values (#273). Each
// value is first put on a common scale, so that the weights mean what they say.

// soundWeights weigh the parts of the distance. Rhythm counts most, since this is
// a library for dancing.
var soundWeights = [soundParts]float64{
	partBars: 3, partTempo: 2, partKey: 1, partLoudness: 0.5, partComplexity: 0.5, partEntropy: 0.5, partGenre: 0.5,
}

const (
	partBars       = iota // bars per minute, as a logarithm
	partTempo             // BPM, as a logarithm
	partLoudness          // LUFS
	partComplexity        // spectral
	partEntropy           // spectral
	partKey
	partGenre
	soundParts
	scaledParts = partKey // the parts before it are numbers, compared in standard deviations
)

const (
	// maxPart is the largest distance of one part; neutral is used where one
	// song lacks the value, about what two random songs differ by, so that a
	// missing value neither helps nor hurts.
	maxPart, neutral = 3.0, 1.0
	// otherBar is added when the bars have another number of pulses. It is larger
	// than all parts together can be: a waltz song comes after every polka for a
	// polka.
	otherBar = maxPart + 1
	// octave is the extra distance of half and double the tempo.
	octave = 1.0
	// similarJitter varies the order of close matches between two requests.
	similarJitter = 0.05
	// similarPerArtist is how many songs of an artist an answer has, if others
	// can fill it.
	similarPerArtist = 2
)

// sound is what is known of one song. Unknown numbers are NaN.
type sound struct {
	id, artistID string
	// various: the artist is a stand-in for many.
	various bool
	num     [scaledParts]float64
	meter   string // the tag, such as 3/4
	pulses  int    // per bar, measured; 0 when unknown
	fifth   int    // place of the key on the circle of fifths, -1 when unknown
	minor   bool
	genres  []string
}

// known reports whether the analysis or a tag says anything about the sound.
func (s *sound) known() bool {
	return s.fifth >= 0 || s.meter != "" || s.pulses > 0 || slices.ContainsFunc(s.num[:], func(f float64) bool { return !math.IsNaN(f) })
}

// soundIndex holds all songs and how much each number varies among them.
type soundIndex struct {
	songs []sound
	byID  map[string]*sound
	dev   [scaledParts]float64 // standard deviation, 0 when all are equal
}

// loadSounds reads the values of every song.
func (s *State) loadSounds(ctx context.Context) (*soundIndex, error) {
	rows, err := s.Pool.QueryContext(ctx, `SELECT s.id, s.artist_id, s.artist, COALESCE(s.bpm, 0), COALESCE(s.meter, ''),
		(SELECT value FROM song_values WHERE song_id = s.id AND name = 'rhythm'),
		(SELECT value FROM song_values WHERE song_id = s.id AND name = 'key'),
		(SELECT value FROM song_values WHERE song_id = s.id AND name = 'loudness'),
		(SELECT value FROM song_values WHERE song_id = s.id AND name = 'spectral'),
		(SELECT json_group_array(genre) FROM song_genres WHERE song_id = s.id)
		FROM songs s ORDER BY s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ix := &soundIndex{}
	for rows.Next() {
		v := sound{fifth: -1}
		var artist string
		var bpm float64
		var rhythm, key, loudness, spectral, genres []byte
		if err := rows.Scan(&v.id, &v.artistID, &artist, &bpm, &v.meter, &rhythm, &key, &loudness, &spectral, &genres); err != nil {
			return nil, err
		}
		v.various = strings.EqualFold(artist, "Various Artists") || strings.EqualFold(artist, "Unknown Artist")
		for i := range v.num {
			v.num[i] = math.NaN()
		}
		if bpm > 0 {
			v.num[partTempo] = math.Log2(bpm)
		}
		// A stored value that does not parse counts as unknown.
		var r analysis.Rhythm
		if json.Unmarshal(rhythm, &r) == nil {
			if r.BarsPerMin != nil && *r.BarsPerMin > 0 {
				v.num[partBars] = math.Log2(*r.BarsPerMin)
			}
			if r.BarPulses != nil {
				v.pulses = *r.BarPulses
			}
		}
		var k analysis.Key
		if json.Unmarshal(key, &k) == nil {
			v.fifth, v.minor = fifths(k), k.Mode == "minor"
		}
		var l analysis.Loudness
		if json.Unmarshal(loudness, &l) == nil && l.IntegratedLufs != nil {
			v.num[partLoudness] = *l.IntegratedLufs
		}
		var sp analysis.Spectral
		if json.Unmarshal(spectral, &sp) == nil {
			if sp.Complexity != nil {
				v.num[partComplexity] = *sp.Complexity
			}
			if sp.Entropy != nil {
				v.num[partEntropy] = *sp.Entropy
			}
		}
		_ = json.Unmarshal(genres, &v.genres)
		for i := range v.genres {
			v.genres[i] = strings.ToLower(v.genres[i])
		}
		ix.songs = append(ix.songs, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ix.scale()
	return ix, nil
}

func (ix *soundIndex) scale() {
	ix.byID = make(map[string]*sound, len(ix.songs))
	for i := range ix.songs {
		ix.byID[ix.songs[i].id] = &ix.songs[i]
	}
	for p := range ix.dev {
		var n, mean, sum float64
		for i := range ix.songs {
			if x := ix.songs[i].num[p]; !math.IsNaN(x) {
				n++
				d := x - mean
				mean += d / n
				sum += d * (x - mean)
			}
		}
		if n > 0 {
			ix.dev[p] = math.Sqrt(sum / n)
		}
		if ix.dev[p] < 1e-9*math.Max(1, math.Abs(mean)) {
			ix.dev[p] = 0 // all equal, apart from rounding
		}
	}
}

// fifths places a key on the circle of fifths, a minor key beside its relative
// major: C major and A minor are 0, G major and E minor 1. It is -1 for no key.
func fifths(k analysis.Key) int {
	if k.Tonic == "" {
		return -1
	}
	semitone, ok := map[byte]int{'C': 0, 'D': 2, 'E': 4, 'F': 5, 'G': 7, 'A': 9, 'B': 11}[k.Tonic[0]]
	if !ok {
		return -1
	}
	switch k.Tonic[1:] {
	case "#":
		semitone++
	case "b":
		semitone += 11
	}
	if k.Mode == "minor" {
		semitone += 3
	}
	return semitone * 7 % 12
}

// distance says how different b sounds from a: 0 for the same values. It is
// below maxPart, or above otherBar when the bars differ.
func (ix *soundIndex) distance(a, b *sound) float64 {
	var sum, weights float64
	add := func(part int, d float64) {
		sum += soundWeights[part] * min(d, maxPart)
		weights += soundWeights[part]
	}
	for p := range ix.dev {
		x, y := a.num[p], b.num[p]
		switch {
		case math.IsNaN(x): // the same for every b
		case math.IsNaN(y):
			add(p, neutral)
		case ix.dev[p] == 0:
			add(p, 0)
		default:
			d := math.Abs(x - y)
			scaled := d / ix.dev[p]
			if p == partTempo || p == partBars {
				// Half and double tempo are related.
				scaled = min(scaled, math.Abs(d-1)/ix.dev[p]+octave)
			}
			add(p, scaled)
		}
	}
	if a.fifth >= 0 {
		d := neutral
		if b.fifth >= 0 {
			steps := (a.fifth - b.fifth + 12) % 12
			d = float64(min(steps, 12-steps)) / 3
			if a.minor != b.minor {
				d += 0.2
			}
		}
		add(partKey, d)
	}
	if len(a.genres) > 0 {
		d := 2 * neutral
		if len(b.genres) == 0 {
			d = neutral
		} else if slices.ContainsFunc(a.genres, func(g string) bool { return slices.Contains(b.genres, g) }) {
			d = 0
		}
		add(partGenre, d)
	}
	out := 0.0
	if weights > 0 {
		out = sum / weights
	}
	if otherBars(a, b) {
		out += otherBar
	}
	return out
}

// otherBars reports that the songs are known to have different bars. Tags are
// compared with tags and measured values with each other: 6/8 has six eighths but
// two pulses.
func otherBars(a, b *sound) bool {
	if a.meter != "" && b.meter != "" {
		return a.meter != b.meter
	}
	return a.pulses > 0 && b.pulses > 0 && a.pulses != b.pulses
}

// match is a song and its distance from the seed.
type match struct {
	song *sound
	dist float64
}

// similarity turns a distance into 1 for the same and towards 0 for the most
// different.
func (m match) similarity() float64 { return math.Round(math.Exp(-m.dist)*1000) / 1000 }

// near ranks the other songs by their distance from seed, nearest first. Songs of
// which nothing is known are left out.
func (ix *soundIndex) near(seed *sound, jitter float64) []match {
	out := make([]match, 0, len(ix.songs))
	for i := range ix.songs {
		b := &ix.songs[i]
		if b.id == seed.id || !b.known() {
			continue
		}
		out = append(out, match{b, ix.distance(seed, b) + jitter*rand.Float64()})
	}
	slices.SortStableFunc(out, func(a, b match) int { return cmp.Compare(a.dist, b.dist) })
	return out
}

// spreadArtists takes count songs with at most similarPerArtist of an artist,
// then fills up with the best of the rest.
func spreadArtists(list []match, count int64) []match {
	var out, rest []match
	per := map[string]int{}
	for _, m := range list {
		if int64(len(out)) == count {
			return out
		}
		if per[m.song.artistID] >= similarPerArtist && !m.song.various {
			rest = append(rest, m)
			continue
		}
		per[m.song.artistID]++
		out = append(out, m)
	}
	return append(out, rest[:min(int64(len(rest)), count-int64(len(out)))]...)
}

func matchIDs(list []match) []string {
	out := make([]string, len(list))
	for i, m := range list {
		out[i] = m.song.id
	}
	return out
}

// repoSongsInOrder reads songs in the order of ids.
func (s *State) repoSongsInOrder(ctx context.Context, ids []string) ([]models.Song, error) {
	b, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	return queryManySongs(ctx, s.Pool, "SELECT "+songCols+" FROM json_each(?) j JOIN songs s ON s.id = j.value ORDER BY j.key", string(b))
}

// similarTo finds up to count songs like seed. Without anything known about its
// sound these are the other songs of its album, then of its artist.
func (s *State) similarTo(ctx context.Context, seed *models.Song, count int64) ([]models.Song, error) {
	ix, err := s.loadSounds(ctx)
	if err != nil {
		return nil, err
	}
	if v := ix.byID[seed.ID]; v != nil && v.known() {
		return s.repoSongsInOrder(ctx, matchIDs(spreadArtists(ix.near(v, similarJitter), count)))
	}
	return queryManySongs(ctx, s.Pool,
		"SELECT "+songCols+" FROM songs s WHERE s.id <> ?1 AND (s.album_id = ?2 OR s.artist_id = ?3) "+
			"ORDER BY s.album_id <> ?2, s.album COLLATE NOCASE, s.disc_number, s.track_number, s.id LIMIT ?4",
		seed.ID, seed.AlbumID, seed.ArtistID, count)
}

// GetSonicSimilarTracks answers the nearest songs with their similarity
// (sonicSimilarity). Unlike getSimilarSongs it neither varies nor spreads them, as
// the numbers are the answer.
func (s *State) GetSonicSimilarTracks(w http.ResponseWriter, r *http.Request) {
	count := clamp(intParam(r, "count", 10), 1, 500)
	s.sonicMatches(w, r, []string{"id"}, func(ix *soundIndex, seeds []*sound) []match {
		if !seeds[0].known() {
			return nil
		}
		list := ix.near(seeds[0], 0)
		return list[:min(count, int64(len(list)))]
	})
}

// FindSonicPath leads from one song to another: each step is a song that lies on
// the way, near both and as far along as its place in the path.
func (s *State) FindSonicPath(w http.ResponseWriter, r *http.Request) {
	count := clamp(intParam(r, "count", 25), 2, 500)
	s.sonicMatches(w, r, []string{"startSongId", "endSongId"}, func(ix *soundIndex, seeds []*sound) []match {
		return ix.path(seeds[0], seeds[1], count)
	})
}

// path has the start first and the end last, and the similarity to the start.
func (ix *soundIndex) path(from, to *sound, count int64) []match {
	out := []match{{from, 0}}
	if from.id == to.id {
		return out
	}
	type stop struct {
		match
		along, detour float64
	}
	var stops []stop
	if from.known() && to.known() {
		for _, m := range ix.near(from, 0) {
			if m.song.id == to.id {
				continue
			}
			rest := ix.distance(to, m.song)
			if sum := m.dist + rest; sum > 0 {
				stops = append(stops, stop{m, m.dist / sum, sum})
			}
		}
	}
	for i := int64(1); i < count-1 && len(stops) > 0; i++ {
		want := float64(i) / float64(count-1)
		best := 0
		cost := func(s stop) float64 { return s.detour + maxPart*math.Abs(s.along-want) }
		for j := range stops {
			if cost(stops[j]) < cost(stops[best]) {
				best = j
			}
		}
		out = append(out, stops[best].match)
		stops = slices.Delete(stops, best, best+1)
	}
	return append(out, match{to, ix.distance(from, to)})
}

// sonicMatches answers a list of matches found from the songs named by params.
func (s *State) sonicMatches(w http.ResponseWriter, r *http.Request, params []string, find func(*soundIndex, []*sound) []match) {
	caller, ok := s.requireCaller(w, r)
	if !ok {
		return
	}
	for _, p := range params {
		if queryFirst(r, p) == "" {
			writeError(w, 10, "Required parameter is missing: "+p)
			return
		}
	}
	ctx := r.Context()
	ix, err := s.loadSounds(ctx)
	if err != nil {
		s.dbFailed(w, "sonicMatch", err)
		return
	}
	var seeds []*sound
	for _, p := range params {
		seed := ix.byID[queryFirst(r, p)]
		if seed == nil {
			writeError(w, 70, "Song not found")
			return
		}
		seeds = append(seeds, seed)
	}
	matches := find(ix, seeds)
	songs, err := s.repoSongsInOrder(ctx, matchIDs(matches))
	if err != nil {
		s.dbFailed(w, "sonicMatch", err)
		return
	}
	plays, err := s.playsFor(ctx, caller.ID, songs)
	if err != nil {
		s.dbFailed(w, "sonicMatch", err)
		return
	}
	similarity := map[string]float64{}
	for _, m := range matches {
		similarity[m.song.id] = m.similarity()
	}
	out := make([]J, 0, len(songs))
	for _, sg := range songs { // a song removed meanwhile is not among them
		out = append(out, J{"entry": s.songToChild(sg, plays), "similarity": similarity[sg.ID]})
	}
	writeOK(w, J{"sonicMatch": out})
}
