package sim

import (
	"math/rand/v2"
	"strings"
	"unicode"
)

// Variant is a synthetic perturbation of a text, for recall checks.
type Variant struct {
	Kind string
	Text string
}

// ReplaceRunes replaces n random letters or numbers of text with runes
// drawn from pool (the edit an evader makes to dodge an exact match).
func ReplaceRunes(text string, n int, pool []rune, rng *rand.Rand) string {
	rs := []rune(text)
	var idx []int
	for i, r := range rs {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 || len(pool) == 0 {
		return text
	}
	for range n {
		rs[idx[rng.IntN(len(idx))]] = pool[rng.IntN(len(pool))]
	}
	return string(rs)
}

// AddAffix wraps text with a prefix and a suffix.
func AddAffix(text, prefix, suffix string) string { return prefix + text + suffix }

// EmbedIn puts text inside filler at the relative position at (0 = start,
// 1 = end), on a rune boundary.
func EmbedIn(text, filler string, at float64) string {
	fr := []rune(filler)
	i := int(at * float64(len(fr)))
	i = min(max(i, 0), len(fr))
	return string(fr[:i]) + text + string(fr[i:])
}

// fullWidth maps printable ASCII to its full-width form.
func fullWidth(r rune) rune {
	if r > 0x20 && r < 0x7f {
		return r - 0x21 + 0xFF01
	}
	if r == ' ' {
		return 0x3000
	}
	return r
}

var homoglyphs = map[rune]rune{
	'a': 'а', 'e': 'е', 'o': 'о', 'p': 'р', 'c': 'с', 'x': 'х', 'y': 'у',
	'i': 'і', 'A': 'Α', 'B': 'В', 'E': 'Ε', 'H': 'Н', 'K': 'Κ', 'M': 'М',
	'O': 'О', 'P': 'Р', 'T': 'Т', 'X': 'Χ',
}

// Disguise replaces a fraction of the runes of text by full-width forms
// and Cyrillic/Greek homoglyphs, and inserts zero-width spaces.
func Disguise(text string, frac float64, rng *rand.Rand) string {
	var b strings.Builder
	for _, r := range text {
		if rng.Float64() < frac {
			if h, ok := homoglyphs[r]; ok && rng.IntN(2) == 0 {
				r = h
			} else {
				r = fullWidth(r)
			}
		}
		b.WriteRune(r)
		if rng.Float64() < frac/2 {
			b.WriteRune(0x200B)
		}
	}
	return b.String()
}

// Variants returns the standard perturbation set of a text: a few edited
// runes, a prefix and suffix, embedding in a long filler (start, middle,
// end), and disguise.
func Variants(text, filler string, pool []rune, rng *rand.Rand) []Variant {
	n := len([]rune(text))
	affix := string(randomRunes(pool, n/10, rng))
	return []Variant{
		{"replace_1pct", ReplaceRunes(text, max(n/100, 1), pool, rng)},
		{"replace_3", ReplaceRunes(text, 3, pool, rng)},
		{"affix_10pct", AddAffix(text, affix, affix)},
		{"embed_start", EmbedIn(text, filler, 0)},
		{"embed_middle", EmbedIn(text, filler, 0.5)},
		{"embed_end", EmbedIn(text, filler, 1)},
		{"disguise", Disguise(text, 0.3, rng)},
		{"punctuation", strings.Join(strings.Fields(strings.NewReplacer("，", ", ", "。", ". ").Replace(text)), "  ")},
	}
}

func randomRunes(pool []rune, n int, rng *rand.Rand) []rune {
	out := make([]rune, n)
	for i := range out {
		out[i] = pool[rng.IntN(len(pool))]
	}
	return out
}
