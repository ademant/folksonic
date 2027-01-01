package server

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestFTS5Match(t *testing.T) {
	tests := map[string]string{
		"":                    "",
		"   ":                 "",
		"radiohead":           `"radiohead"*`,
		"pink floyd":          `"pink"* "floyd"*`,
		`"quoted" AND OR NOT`: `"quoted"* "AND"* "OR"* "NOT"*`,
		`a*b:c(d)`:            `"a"* "b"* "c"* "d"*`,
		"AC/DC":               `"AC"* "DC"*`,
		"Don't Stop":          `"Don"* "t"* "Stop"*`,
		"Jean-Luc":            `"Jean"* "Luc"*`,
		"foo_bar":             `"foo"* "bar"*`,
		`x" OR title:"y`:      `"x"* "OR"* "title"* "y"*`,
		"e\u0301te\u0301":     "\"e\u0301te\u0301\"*",
		"\u0301":              "",
		"?! ...":              "",
	}
	for in, want := range tests {
		if got := fts5Match(in); got != want {
			t.Errorf("fts5Match(%q) = %q, want %q", in, got, want)
		}
	}
}

// Names with punctuation are found as they are written (#261).
func TestSearchFindsPunctuatedNames(t *testing.T) {
	s := pagingFixture(t)
	names := []string{"AC/DC", "Don't Stop", "P!nk", "Mc.Donald", "L’amour", "Jean-Luc", "R.E.M."}
	for i, n := range names {
		if _, err := s.Pool.Exec("INSERT INTO artists (id, name, name_lower) VALUES (?, ?, ?)", fmt.Sprintf("ar-p%d", i), n, strings.ToLower(n)); err != nil {
			t.Fatal(err)
		}
	}
	// A scan adds songs after their artist, which refreshes its search row.
	if _, err := s.Pool.Exec("UPDATE artists SET updated_ms = 1"); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{
		"AC/DC": "AC/DC", "ac dc": "AC/DC", "Don't Stop": "Don't Stop", "don’t": "Don't Stop", "P!nk": "P!nk",
		"Mc.Donald": "Mc.Donald", "L’amour": "L’amour", "L'amour": "L’amour", "jean-luc": "Jean-Luc", "R.E.M.": "R.E.M.",
	} {
		found, err := repoSearchArtists(context.Background(), s.Pool, query, 10, 0, nil)
		if err != nil {
			t.Fatalf("%q: %v", query, err)
		}
		if len(found) != 1 || found[0].Name != want {
			t.Errorf("%q found %v, want %s", query, found, want)
		}
	}
	for query, want := range map[string]int{"?!": 0, "": 10} {
		res := call(t, s, "GET", "search3", url.Values{"query": {query}, "artistCount": {"50"}}, nil).data["searchResult3"].(map[string]any)
		if got, _ := res["artist"].([]any); len(got) != want {
			t.Errorf("query %q: %d artists, want %d", query, len(got), want)
		}
	}
}
