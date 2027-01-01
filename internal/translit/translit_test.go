package translit

import "testing"

func TestLatin(t *testing.T) {
	for in, want := range map[string]string{
		"":                 "",
		"Motörhead":        "", // the index ignores accents
		"AC/DC":            "",
		"Кино":             "kino",
		"Strauß":           "Strauss",
		"Kjærlighet":       "Kjaerlighet",
		"Søren Łódź":       "Soren lódź",
		"Земфира":          "zemfira",
		"Чайковский":       "chaykovskiy",
		"Чаи\u0306ковскии": "chaykovskii",
		"Ёлка Объект":      "elka obekt",
		"Ζορμπάς":          "zormpas",
		"Μουσική ου\u0301": "mousiki ou",
		"東京":               "",
	} {
		if got := Latin(in); got != want {
			t.Errorf("Latin(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Index("Кино", "AC/DC", "Strauß"); got != "kino Strauss" {
		t.Errorf("Index: %q", got)
	}
}
