package moderation

import (
	"strings"
	"testing"
)

// A text beyond the limit becomes segments that each fit a chunk with their
// label, cut between words where a space is near; the cuts depend on neither
// the whitespace of the request nor the text after them.
func TestBuildRequestCutsLongText(t *testing.T) {
	words := strings.Repeat("some words of 混合 text ", 200)
	for name, tc := range map[string]struct {
		role, text string
		maxChars   int
		join       string
	}{
		"words":           {RoleUser, words, 300, " "},
		"words, labelled": {RoleSystem, words, 300, " "},
		"no space":        {RoleUser, strings.Repeat("字母ab", 400) + "z", 300, ""},
		"tiny":            {RoleTool, "abcdef", 3, ""}, // the label alone is longer: one rune each
		"tiny, spaced":    {RoleUser, "a b c d e", 4, " "},
	} {
		t.Run(name, func(t *testing.T) {
			var plain []string
			for _, part := range splitNormalizedText(normalizeText([]string{tc.text}, 0), max(tc.maxChars-len(segLabel(tc.role)), 1)) {
				if part == "" || strings.TrimSpace(part) != part {
					t.Fatalf("part %q", part)
				}
				plain = append(plain, part)
			}
			if got, want := strings.Join(plain, tc.join), normalizeText([]string{tc.text}, 0); got != want {
				t.Fatalf("the parts make %.200q", got)
			}
			r := buildRequest([]piece{{role: tc.role, text: tc.text}}, tc.maxChars)
			if len(r.segs) == 0 {
				t.Fatal("no segments")
			}
			for _, s := range r.segs {
				if s.text != segLabel(tc.role)+s.plain || s.runes != len([]rune(s.text)) || (name != "tiny" && s.runes > tc.maxChars) {
					t.Fatalf("segment of %d runes %q", s.runes, s.text)
				}
			}
		})
	}

	long := []piece{{role: RoleUser, text: numberedLines("user", 1000)}}
	base := buildRequest(long, 300)
	spaced := buildRequest([]piece{{role: RoleUser, text: "\n " + strings.ReplaceAll(long[0].text, " ", " \t ")}}, 300)
	if len(base.segs) < 4 || base.hash != spaced.hash {
		t.Fatalf("%d segments; other whitespace gives other segments", len(base.segs))
	}
	more := buildRequest([]piece{{role: RoleUser, text: long[0].text + "and an end"}}, 300)
	for i := range base.segs[:len(base.segs)-1] {
		if more.segs[i].key != base.segs[i].key {
			t.Fatalf("segment %d changed with the text added at the end", i)
		}
	}
	// No limit given: the default one. A text at the limit stays whole.
	at := []piece{{role: RoleUser, text: strings.Repeat("a", DefaultSettings().InputMaxChars)}}
	if r := buildRequest(at, 0); len(r.segs) != 1 {
		t.Fatalf("%d segments at the limit", len(r.segs))
	}
	at[0].text += "b"
	if r := buildRequest(at, 0); len(r.segs) != 2 {
		t.Fatalf("%d segments beyond the limit", len(r.segs))
	}
}

func segLabel(role string) string {
	if role == RoleUser {
		return ""
	}
	return "[" + role + "] "
}
