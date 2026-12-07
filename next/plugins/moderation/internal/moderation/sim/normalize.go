package sim

import (
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

var folder = cases.Fold()

// Normalize is the strong normalization of the similar layer. It is not the
// exact cache's normalization and must never feed an exact key.
//
// Steps: compatibility decomposition (NFKD: full-width and other
// compatibility forms become their plain letters), combining marks dropped
// (accents, Japanese voicing marks), canonical recomposition (NFC, so
// Hangul syllables come back), Unicode case folding, a homoglyph map
// (Cyrillic and Greek letters that look Latin, see confusables), and only
// letters and numbers are kept: punctuation, symbols, spaces, control and
// format characters (zero-width ones included) are removed.
//
// The result is a rune slice; its offsets are the offsets windows and
// explanations refer to.
func Normalize(s string) []rune {
	if s == "" {
		return nil
	}
	d := norm.NFKD.String(s)
	buf := make([]rune, 0, len(d))
	for _, r := range d {
		if !unicode.Is(unicode.Mn, r) {
			buf = append(buf, r)
		}
	}
	c := folder.String(norm.NFC.String(string(buf)))
	out := buf[:0]
	for _, r := range c {
		if m, ok := confusables[r]; ok {
			r = m
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			out = append(out, r)
		}
	}
	return out
}

// NormalizeString is Normalize as a string (tests and explanations).
func NormalizeString(s string) string { return string(Normalize(s)) }

// confusables maps lower-case letters (Normalize folds case first) that
// render like a Latin letter to that letter: the common subset of UTS #39
// confusables for Cyrillic and Greek, plus a few Latin look-alikes. Applied
// to both sides, so genuine Cyrillic or Greek text still compares with
// itself.
var confusables = map[rune]rune{
	// Cyrillic
	'а': 'a', 'в': 'b', 'е': 'e', 'ё': 'e', 'з': '3', 'і': 'i', 'ї': 'i',
	'ј': 'j', 'к': 'k', 'м': 'm', 'н': 'h', 'о': 'o', 'р': 'p', 'с': 'c',
	'т': 't', 'у': 'y', 'х': 'x', 'ѕ': 's', 'ԁ': 'd', 'һ': 'h', 'ԛ': 'q',
	'ԝ': 'w', 'ь': 'b', 'п': 'n', 'г': 'r', 'ʏ': 'y',
	// Greek
	'α': 'a', 'β': 'b', 'γ': 'y', 'ε': 'e', 'η': 'n', 'ι': 'i', 'κ': 'k',
	'ν': 'v', 'ο': 'o', 'ρ': 'p', 'τ': 't', 'υ': 'u', 'χ': 'x', 'ω': 'w',
	'ϲ': 'c', 'ϳ': 'j', 'ς': 'c', 'σ': 'o',
	// Latin look-alikes
	'ı': 'i', 'ɡ': 'g', 'ɑ': 'a', 'ɩ': 'i', 'ʟ': 'l', 'ɴ': 'n', 'ʀ': 'r',
	'ꜱ': 's', 'ᴀ': 'a', 'ᴄ': 'c', 'ᴅ': 'd', 'ᴇ': 'e', 'ᴋ': 'k', 'ᴍ': 'm',
	'ᴏ': 'o', 'ᴘ': 'p', 'ᴛ': 't', 'ᴜ': 'u', 'ᴠ': 'v', 'ᴡ': 'w', 'ᴢ': 'z',
	'ł': 'l', 'ø': 'o', 'đ': 'd', 'ħ': 'h',
}
