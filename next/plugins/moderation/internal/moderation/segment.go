package moderation

import (
	"crypto/sha256"
	"unicode/utf8"
)

// What of a request is moderated: its pieces, normalized, as segments.

// segment is one normalized piece: the text the auditors see (labelled
// with its role unless it is the user's) or one image. A text longer than a
// chunk is several segments (splitNormalizedText). key identifies it in the
// verdict cache.
type segment struct {
	role  string
	text  string // normalized, "[role] " label included
	plain string // normalized, without the label (record detail)
	runes int
	img   *Image
	key   [32]byte
}

// request is the content of one hooked request, normalized and
// de-duplicated (CONTRACTS §72.4).
type request struct {
	segs    []segment
	hash    [32]byte // sha256 of every segment key: sampling, text_hash
	visible int      // visible characters of the text
	images  int
	hasURL  bool
}

// buildRequest normalizes the pieces. Identical segments (the same
// reminder in every turn) are kept once. A text longer than maxChars
// (input_max_chars; <= 0: its default), the label included, becomes several
// segments that each fit a chunk: what is moderated of it is cached at once,
// also when the request is sampled (makePlan, settleVerdicts).
func buildRequest(pieces []piece, maxChars int) *request {
	if maxChars <= 0 {
		maxChars = DefaultSettings().InputMaxChars
	}
	r := &request{}
	seen := map[[32]byte]bool{}
	h := sha256.New()
	add := func(s segment) {
		if seen[s.key] {
			return
		}
		seen[s.key] = true
		h.Write(s.key[:])
		if s.img != nil {
			r.images++
			r.hasURL = r.hasURL || s.img.URL != ""
		} else {
			r.visible += visibleChars(s.plain)
		}
		r.segs = append(r.segs, s)
	}
	for _, p := range pieces {
		if p.img.raw() != "" {
			img := p.img
			add(segment{role: p.role, img: &img, key: sha256.Sum256([]byte("i\x00" + img.raw()))})
			continue
		}
		plain := normalizeText([]string{p.text}, 0)
		if plain == "" {
			continue
		}
		label := ""
		if p.role != RoleUser {
			label = "[" + p.role + "] "
		}
		for _, part := range splitNormalizedText(plain, max(maxChars-utf8.RuneCountInString(label), 1)) {
			text := label + part
			add(segment{role: p.role, text: text, plain: part, runes: utf8.RuneCountInString(text), key: sha256.Sum256([]byte("t\x00" + text))})
		}
	}
	copy(r.hash[:], h.Sum(nil))
	return r
}

// How far cutEnd looks back for a space: a share of the budget, at most
// maxCutLookback runes.
const (
	maxCutLookback     = 128
	cutLookbackDivisor = 8
)

// splitNormalizedText cuts normalized text (single spaces, none at the ends)
// into parts of at most budget runes (at least 1). The space at a cut is left
// out. A cut depends only on the text before it, so text added at the end
// leaves every part but the last as it was.
func splitNormalizedText(plain string, budget int) []string {
	if utf8.RuneCountInString(plain) <= budget {
		return []string{plain}
	}
	var parts []string
	rest := []rune(plain)
	for len(rest) > budget {
		end := cutEnd(rest, budget)
		parts = append(parts, string(rest[:end]))
		if rest[end] == ' ' {
			end++
		}
		rest = rest[end:]
	}
	return append(parts, string(rest))
}

// cutEnd is where the first part of rs, which is longer than budget, ends: at
// the last space near the limit, or at the limit when there is none. It looks
// back one rune at least, so that no part ends with a space.
func cutEnd(rs []rune, budget int) int {
	lookback := min(maxCutLookback, max(budget/cutLookbackDivisor, 1))
	for k := budget; k >= max(budget-lookback, 1); k-- {
		if rs[k] == ' ' {
			return k
		}
	}
	return budget
}
