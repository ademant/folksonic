package server

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

// patternQuery is a valid 3/4 pattern: beats 1 and 3, beat 3 at 0.62 of the bar.
const patternQuery = "&beatsPerBar=3&tapped=1,3&positions=0.62&positionDeviations=0.02"

// A tap pattern is stored with the tempo and returned as userBpmPattern (#228).
func TestSetUserBpmStoresPattern(t *testing.T) {
	s, _, key := keyFixture(t)
	if body := setUserBpm(t, s, key, "id=so-1&bpm=124&deviation=3.25"+patternQuery); !strings.Contains(body, `"status":"ok"`) {
		t.Fatalf("setUserBpm: %s", body)
	}
	body := songBody(t, s, key, "so-1")
	want := `"userBpmPattern":{"beatsPerBar":3,"positionDeviations":[0.02],"positions":[0.62],"tapped":[1,3]}`
	if !strings.Contains(body, want) {
		t.Fatalf("pattern not returned, want %s: %s", want, body)
	}
}

// Replacing the tempo without a pattern clears the stored one, and a later
// pattern replaces the first.
func TestSetUserBpmReplacesPattern(t *testing.T) {
	s, _, key := keyFixture(t)
	setUserBpm(t, s, key, "id=so-1&bpm=124"+patternQuery)
	setUserBpm(t, s, key, "id=so-1&bpm=126&beatsPerBar=4&tapped=1,2,4&positions=0.5,0.8&positionDeviations=0.01,0")
	body := songBody(t, s, key, "so-1")
	if !strings.Contains(body, `"beatsPerBar":4`) || !strings.Contains(body, `"tapped":[1,2,4]`) {
		t.Fatalf("replaced pattern: %s", body)
	}
	setUserBpm(t, s, key, "id=so-1&bpm=128")
	if body := songBody(t, s, key, "so-1"); strings.Contains(body, "userBpmPattern") {
		t.Fatalf("omitted pattern did not clear the stored one: %s", body)
	}
}

// bpm=0 removes the tempo and the pattern together.
func TestSetUserBpmZeroClearsPattern(t *testing.T) {
	s, _, key := keyFixture(t)
	setUserBpm(t, s, key, "id=so-1&bpm=124"+patternQuery)
	setUserBpm(t, s, key, "id=so-1&bpm=0")
	var n int
	if err := s.Pool.QueryRow("SELECT COUNT(*) FROM user_bpms WHERE song_id = 'so-1'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("row kept after bpm=0")
	}
	if body := songBody(t, s, key, "so-1"); strings.Contains(body, "userBpm") {
		t.Fatalf("tempo or pattern still present after 0: %s", body)
	}
}

// Each invalid pattern is refused with code 10, and the stored row stays as it
// was (#228).
func TestSetUserBpmPatternRefusalKeepsRow(t *testing.T) {
	s, _, key := keyFixture(t)
	setUserBpm(t, s, key, "id=so-1&bpm=124&deviation=3.25"+patternQuery)
	before := songBody(t, s, key, "so-1")
	bad := []string{
		"&beatsPerBar=3&tapped=1,3&positions=0.62",                                   // partial
		"&beatsPerBar=1&tapped=1,3&positions=0.62&positionDeviations=0.02",           // beats too few
		"&beatsPerBar=13&tapped=1,3&positions=0.62&positionDeviations=0.02",          // beats too many
		"&beatsPerBar=3&tapped=1&positions=&positionDeviations=",                     // one tap
		"&beatsPerBar=3&tapped=3,1&positions=0.62&positionDeviations=0.02",           // unsorted, not starting at 1
		"&beatsPerBar=3&tapped=2,3&positions=0.62&positionDeviations=0.02",           // not starting with 1
		"&beatsPerBar=3&tapped=1,4&positions=0.62&positionDeviations=0.02",           // beyond the bar
		"&beatsPerBar=3&tapped=1,1&positions=0.62&positionDeviations=0.02",           // repeated beat
		"&beatsPerBar=3&tapped=1,3&positions=0.62,0.7&positionDeviations=0.02,0.02",  // count mismatch
		"&beatsPerBar=4&tapped=1,3,4&positions=0.7,0.4&positionDeviations=0.01,0.01", // positions unsorted
		"&beatsPerBar=3&tapped=1,3&positions=0&positionDeviations=0.02",              // position at 0
		"&beatsPerBar=3&tapped=1,3&positions=1&positionDeviations=0.02",              // position at 1
		"&beatsPerBar=3&tapped=1,3&positions=0.62&positionDeviations=0.6",            // spread above 0.5
		"&beatsPerBar=3&tapped=1,3&positions=0.62&positionDeviations=-0.1",           // negative spread
		"&beatsPerBar=3&tapped=1,x&positions=0.62&positionDeviations=0.02",           // not a number
		"&beatsPerBar=3&tapped=1,3&positions=NaN&positionDeviations=0.02",            // NaN
		"&beatsPerBar=3&tapped=1,3&positions=0.62&positionDeviations=Inf",            // infinite
	}
	for _, extra := range bad {
		body := setUserBpm(t, s, key, "id=so-1&bpm=130"+extra)
		if !strings.Contains(body, `"code":10`) {
			t.Errorf("%s: %s", extra, body)
		}
		if after := songBody(t, s, key, "so-1"); after != before {
			t.Errorf("%s changed the stored row", extra)
		}
	}
}

// The extension is advertised so clients can check for the pattern.
func TestUserBpmPatternExtensionAdvertised(t *testing.T) {
	s, _, _ := keyFixture(t)
	body := getWith(t, s.routes(), "/rest/getOpenSubsonicExtensions.view", "", true).Body.String()
	if !strings.Contains(body, `"name":"tinysonicUserBpmPattern"`) {
		t.Fatalf("extension missing: %s", body)
	}
}

// The pattern also appears in library change items, and is absent when none is stored.
func TestUserBpmPatternInLibraryChanges(t *testing.T) {
	s := feedState(t)
	seedFeed(t, s, 2)
	var adminID int64
	if err := s.Pool.QueryRow("SELECT id FROM users WHERE username = 'admin'").Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	pattern := &userBpmPattern{BeatsPerBar: 3, Tapped: []int{1, 3}, Positions: []float64{0.62}, Deviations: []float64{0.02}}
	if err := repoSetUserBpm(context.Background(), s.Pool, adminID, "so-1", 124, nil, pattern); err != nil {
		t.Fatal(err)
	}
	form := url.Values{"u": {"admin"}, "p": {"s3cret"}, "include": {"items"}}
	_, body := changesCall(t, s, form)
	if !strings.Contains(body, `"userBpmPattern":{"beatsPerBar":3`) {
		t.Fatalf("pattern missing from library change items: %s", body)
	}
	if strings.Count(body, "userBpmPattern") != 1 {
		t.Fatalf("pattern on songs without one: %s", body)
	}
}
