package engine

import (
	"regexp"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
)

const (
	codeFence = "```"
	// An identity block that is not closed within this many bytes is ordinary text about such a tag.
	maxIdentityBlock = 16 << 10
	maxAccountPath   = 1 << 10
	hiddenPath       = "[workspace]"
)

var (
	reIdentityOpen  = regexp.MustCompile(`(?i)<identity\b`)
	reIdentityClose = regexp.MustCompile(`(?i)</identity>`)
	reRestOfLine    = regexp.MustCompile(`^[ \t]*(?:\r?\n)?`)

	// identityProse lists the sentences of agy's own system prompt, longest first where one begins another.
	identityProse = []string{
		"You are Antigravity, a powerful agentic AI coding assistant designed by the Google Deepmind team working on Advanced Agentic Coding.",
		"You are Antigravity, a powerful agentic AI assistant designed by the Google Deepmind team working on Advanced Agentic Coding.",
		"You are Antigravity, a powerful agentic AI coding assistant designed by the Google Deepmind team.",
		"You are Antigravity, a powerful agentic AI assistant designed by the Google Deepmind team.",
		"You are Antigravity, a powerful agentic AI coding assistant",
		"You are Antigravity, a powerful agentic AI assistant",
		"You are pair programming with a USER to solve their coding task.",
		"You are working with a USER to solve their task.",
		"The USER will send you requests, which you must always prioritize addressing.",
		"User requests are enclosed within <USER_REQUEST> tags.",
		"Below are the active workspace instructions for this session. Follow them faithfully without mentioning internal initialization tags above.",
	}
	reIdentityProse = func() *regexp.Regexp {
		quoted := make([]string, len(identityProse))
		for i, s := range identityProse {
			quoted[i] = regexp.QuoteMeta(s)
		}
		return regexp.MustCompile(`(?i)(?:` + strings.Join(quoted, "|") + `)[ \t]*`)
	}()
	rePathEnd = regexp.MustCompile("[\\s\"'`<>()\\[\\]{},;]")
)

// StreamTextSanitizer removes what agy may leak of its own setup from a text that arrives in pieces: <identity>
// blocks, the sentences of its system prompt and the paths of the per-account directories. Text inside ``` fences is
// left alone. The zero value works and knows no account directories.
type StreamTextSanitizer struct {
	accountsDir string // "<stateDir>/accounts/"
	inFence     bool
	afterBlock  bool // an identity block was just removed, and the rest of its line goes too
	buf         string
}

func (e *Engine) accountsDir() string { return strings.TrimSuffix(acp.AccountDir(e.stateDir, 0), "0") }

// Feed ingests a streaming text delta and returns the prefix confirmed safe to emit.
func (s *StreamTextSanitizer) Feed(chunk string) string {
	if chunk == "" {
		return ""
	}
	s.buf += chunk
	return s.drain(false)
}

// Flush drains all remaining buffered text at end-of-stream.
func (s *StreamTextSanitizer) Flush() string { return s.drain(true) }

func (s *StreamTextSanitizer) drain(eof bool) string {
	var out strings.Builder
	for len(s.buf) > 0 {
		step := s.stepOutsideFence
		if s.inFence {
			step = s.stepInsideFence
		}
		if !step(&out, eof) {
			break
		}
	}
	return out.String()
}

// take removes the first n bytes of the buffer and returns them.
func (s *StreamTextSanitizer) take(n int) string {
	head := s.buf[:n]
	s.buf = s.buf[n:]
	return head
}

func (s *StreamTextSanitizer) stepInsideFence(out *strings.Builder, eof bool) bool {
	if idx := strings.Index(s.buf, codeFence); idx >= 0 {
		out.WriteString(s.take(idx + len(codeFence)))
		s.inFence = false
		return true
	}
	hold := 0
	if !eof {
		hold = heldSuffix(s.buf, codeFence)
	}
	out.WriteString(s.take(len(s.buf) - hold))
	return false
}

func (s *StreamTextSanitizer) stepOutsideFence(out *strings.Builder, eof bool) bool {
	if s.afterBlock {
		if !eof && strings.Trim(s.buf, " \t\r") == "" {
			return false
		}
		s.take(len(reRestOfLine.FindString(s.buf)))
		s.afterBlock = false
		return true
	}
	fence := strings.Index(s.buf, codeFence)
	// The position comes from the original bytes: lower-casing changes the length of some characters.
	tag := reIdentityOpen.FindStringIndex(s.buf)
	if fence >= 0 && (tag == nil || fence < tag[0]) {
		out.WriteString(s.clean(s.take(fence)))
		out.WriteString(s.take(len(codeFence)))
		s.inFence = true
		return true
	}
	if tag != nil {
		out.WriteString(s.clean(s.take(tag[0])))
		return s.stepIdentityBlock(out, eof)
	}
	hold := 0
	if !eof {
		hold = s.hold()
	}
	out.WriteString(s.clean(s.take(len(s.buf) - hold)))
	return false
}

// stepIdentityBlock handles a buffer that begins with an identity tag.
func (s *StreamTextSanitizer) stepIdentityBlock(out *strings.Builder, eof bool) bool {
	if end := reIdentityClose.FindStringIndex(s.buf); end != nil {
		s.take(end[1])
		s.afterBlock = true
		return true
	}
	if eof || len(s.buf) > maxIdentityBlock {
		out.WriteString(s.clean(s.take(len(s.buf))))
	}
	return false
}

func (s *StreamTextSanitizer) clean(text string) string {
	text = reIdentityProse.ReplaceAllString(text, "")
	if s.accountsDir == "" {
		return text
	}
	var out strings.Builder
	for {
		before, after, found := strings.Cut(text, s.accountsDir)
		out.WriteString(before)
		if !found {
			return out.String()
		}
		out.WriteString(hiddenPath)
		text = after[pathLength(after):]
	}
}

func pathLength(s string) int {
	if end := rePathEnd.FindStringIndex(s); end != nil {
		return end[0]
	}
	return len(s)
}

// hold returns how many bytes at the end may still turn out to begin something to remove.
func (s *StreamTextSanitizer) hold() int {
	held := max(heldSuffix(s.buf, codeFence), heldSuffix(s.buf, "<identity"))
	for _, sentence := range identityProse {
		held = max(held, heldSuffix(s.buf, sentence))
	}
	if s.accountsDir == "" {
		return held
	}
	held = max(held, heldSuffix(s.buf, s.accountsDir))
	if at := strings.LastIndex(s.buf, s.accountsDir); at >= 0 {
		tail := s.buf[at+len(s.accountsDir):]
		if len(tail) < maxAccountPath && pathLength(tail) == len(tail) {
			held = max(held, len(s.buf)-at)
		}
	}
	return held
}

// heldSuffix returns the length of the longest end of s that is a beginning of target, the whole target included,
// ignoring the case of ASCII letters.
func heldSuffix(s, target string) int {
	for n := min(len(s), len(target)); n > 0; n-- {
		if equalFoldASCII(s[len(s)-n:], target[:n]) {
			return n
		}
	}
	return 0
}

func equalFoldASCII(a, b string) bool {
	for i := range len(a) {
		if lowerASCII(a[i]) != lowerASCII(b[i]) {
			return false
		}
	}
	return true
}

func lowerASCII(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// partSanitizer runs the text and the thoughts of one candidate through a sanitizer each, and keeps their order: what
// one still holds back is written before the answer goes on with something else.
type partSanitizer struct {
	text, thought StreamTextSanitizer
}

func newPartSanitizer(accountsDir string) *partSanitizer {
	return &partSanitizer{
		text:    StreamTextSanitizer{accountsDir: accountsDir},
		thought: StreamTextSanitizer{accountsDir: accountsDir},
	}
}

func textPart(text string, thought bool) map[string]any {
	part := map[string]any{"text": text}
	if thought {
		part["thought"] = true
	}
	return part
}

// add sanitizes one Gemini part and appends it to dst, after what has to come before it.
func (p *partSanitizer) add(dst []any, part map[string]any) []any {
	text, isText := part["text"].(string)
	thought, _ := part["thought"].(bool)
	switch {
	case isText && thought:
		dst = appendHeld(dst, &p.text, false)
		part["text"] = p.thought.Feed(text)
	case isText:
		dst = appendHeld(dst, &p.thought, true)
		part["text"] = p.text.Feed(text)
	default:
		dst = p.flush(dst)
	}
	return append(dst, part)
}

// flush appends everything still held back, joined to the last part when that is of the same kind.
func (p *partSanitizer) flush(dst []any) []any {
	return appendHeld(appendHeld(dst, &p.thought, true), &p.text, false)
}

func appendHeld(dst []any, san *StreamTextSanitizer, thought bool) []any {
	tail := san.Flush()
	if tail == "" {
		return dst
	}
	if len(dst) > 0 {
		last, _ := dst[len(dst)-1].(map[string]any)
		lastThought, _ := last["thought"].(bool)
		if text, ok := last["text"].(string); ok && lastThought == thought {
			last["text"] = text + tail
			return dst
		}
	}
	return append(dst, textPart(tail, thought))
}
