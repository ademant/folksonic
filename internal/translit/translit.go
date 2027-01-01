// Package translit spells words of other scripts with the letters of a Latin
// keyboard, for the search (#266): Кино as Kino, Strauß as Strauss. Accents on
// Latin letters are left to the search index, which ignores them.
package translit

import (
	"strings"
	"unicode"
)

// letters holds the lower-case letters that are spelled differently. Cyrillic
// follows the common English spelling (BGN/PCGN), with ё as е, since both are
// used for the same name.
var letters = map[rune]string{
	// Latin letters that are no base letter with an accent
	'ß': "ss", 'æ': "ae", 'œ': "oe", 'ø': "o", 'ł': "l", 'đ': "d", 'ð': "d", 'þ': "th", 'ħ': "h", 'ı': "i", 'ŋ': "n", 'ŧ': "t",
	'ǽ': "ae", 'ǿ': "o", 'ĸ': "k", 'ŀ': "l", 'ſ': "s", 'ə': "e", 'ƒ': "f",
	// Cyrillic
	'а': "a", 'б': "b", 'в': "v", 'г': "g", 'д': "d", 'е': "e", 'ё': "e", 'ж': "zh", 'з': "z", 'и': "i", 'й': "y", 'к': "k",
	'л': "l", 'м': "m", 'н': "n", 'о': "o", 'п': "p", 'р': "r", 'с': "s", 'т': "t", 'у': "u", 'ф': "f", 'х': "kh", 'ц': "ts",
	'ч': "ch", 'ш': "sh", 'щ': "shch", 'ъ': "", 'ы': "y", 'ь': "", 'э': "e", 'ю': "yu", 'я': "ya",
	'є': "ye", 'і': "i", 'ї': "yi", 'ґ': "g", 'ў': "u", // Ukrainian, Belarusian
	'ђ': "dj", 'ј': "j", 'љ': "lj", 'њ': "nj", 'ћ': "c", 'џ': "dz", 'ѓ': "gj", 'ќ': "kj", 'ѕ': "dz", 'ѐ': "e", 'ѝ': "i", // Serbian, Macedonian
	// Greek
	'α': "a", 'β': "v", 'γ': "g", 'δ': "d", 'ε': "e", 'ζ': "z", 'η': "i", 'θ': "th", 'ι': "i", 'κ': "k", 'λ': "l", 'μ': "m",
	'ν': "n", 'ξ': "x", 'ο': "o", 'π': "p", 'ρ': "r", 'σ': "s", 'ς': "s", 'τ': "t", 'υ': "y", 'φ': "f", 'χ': "ch", 'ψ': "ps", 'ω': "o",
	'ά': "a", 'έ': "e", 'ή': "i", 'ί': "i", 'ό': "o", 'ύ': "y", 'ώ': "o", 'ϊ': "i", 'ϋ': "y", 'ΐ': "i", 'ΰ': "y",
}

// Latin spells s with Latin letters. It returns "" when nothing in s is spelled
// differently.
func Latin(s string) string {
	var b strings.Builder
	changed := false
	var prev rune // the letter before, if it was replaced
	for _, r := range s {
		low := unicode.ToLower(r)
		to, ok := letters[low]
		switch {
		case ok:
			if prev == 'ο' && (low == 'υ' || low == 'ύ') {
				to = "u" // ου is one sound
			}
			b.WriteString(to)
			changed, prev = true, low
			continue
		case prev != 0 && unicode.Is(unicode.Mn, r):
			// An accent written as its own character belongs to the letter that
			// was replaced. Only й is another letter than и.
			if prev == 'и' && r == '\u0306' {
				s := b.String()
				b.Reset()
				b.WriteString(s[:len(s)-1] + "y")
			}
			continue
		}
		b.WriteRune(r)
		prev = 0
	}
	if !changed {
		return ""
	}
	return b.String()
}

// Index is the text to index beside the given fields of one item: the Latin
// spelling of those that have another one.
func Index(fields ...string) string {
	var out []string
	for _, f := range fields {
		if l := Latin(f); l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, " ")
}
