package acp

import (
	"encoding/json"
	"regexp"
	"strings"
)

var (
	xmlInvokeRE = regexp.MustCompile(`(?s)<invoke name="([^"]+)">(.*?)(?:</invoke>|$)`)
	xmlParamRE  = regexp.MustCompile(`(?s)<parameter name="([^"]+)">(.*?)</parameter>`)
)

// ToolStream buffers streaming text chunks when tool capture is active, holding back <tool_calls> blocks.
type ToolStream struct {
	enabled         bool
	buf             string
	cap             string
	capturing       bool
	lastEmittedByte byte
}

// NewToolStream returns an incremental <tool_calls> stream filter.
func NewToolStream(enabled bool) *ToolStream {
	return &ToolStream{enabled: enabled}
}

// Feed ingests chunk and returns the prefix guaranteed to be outside any <tool_calls> block.
func (s *ToolStream) Feed(chunk string) string {
	if !s.enabled || chunk == "" {
		return chunk
	}
	var out strings.Builder
	incoming := chunk

	for incoming != "" || (s.capturing && s.hasClosedCapture()) {
		if s.capturing {
			s.cap += incoming
			incoming = ""
			released, rest, closedFake := s.releaseInvalidClosedCapture()
			if closedFake {
				s.remember(&out, released)
				s.capturing = false
				s.cap = ""
				incoming = rest
				continue
			}
			break
		}
		s.buf += incoming
		incoming = ""
		if idx := findEarliestRealOpenTag(s.buf, s.lastEmittedByte); idx >= 0 {
			s.remember(&out, s.buf[:idx])
			s.cap = s.buf[idx:]
			s.buf = ""
			s.capturing = true
			continue
		}
		keep := trailingTagPrefixHold(s.buf, s.lastEmittedByte)
		emitLen := len(s.buf) - keep
		s.remember(&out, s.buf[:emitLen])
		s.buf = s.buf[emitLen:]
		break
	}
	return out.String()
}

func (s *ToolStream) hasClosedCapture() bool {
	return strings.Contains(s.cap, tagClose) || strings.Contains(s.cap, altClose)
}

func (s *ToolStream) releaseInvalidClosedCapture() (released, rest string, isFake bool) {
	closeTag := tagClose
	if strings.HasPrefix(s.cap, altOpen) {
		closeTag = altClose
	}
	idx := strings.Index(s.cap, closeTag)
	if idx < 0 {
		return "", "", false
	}
	end := idx + len(closeTag)
	cand := s.cap[:end]
	if _, calls := ParseToolCalls(cand); len(calls) == 0 {
		return cand, s.cap[end:], true
	}
	return "", "", false
}

func (s *ToolStream) remember(dst *strings.Builder, text string) {
	if text == "" {
		return
	}
	dst.WriteString(text)
	s.lastEmittedByte = text[len(text)-1]
}

// Finish flushes any buffered tail text and parses captured tool calls at turn completion.
func (s *ToolStream) Finish() (tailText string, calls []ToolCall, incomplete bool) {
	if !s.capturing {
		return s.buf, nil, false
	}
	content, parsed := ParseToolCalls(s.cap)
	if len(parsed) > 0 {
		return content, parsed, false
	}
	if !s.hasClosedCapture() {
		return "", nil, true
	}
	return s.cap, nil, false
}

// HasClosedToolBlock reports whether text already contains a complete, parseable <tool_calls> block
// and returns the index right after the closing tag (-1 when absent).
func HasClosedToolBlock(text string) int {
	if idx := findClosedJSONToolEnd(text); idx > 0 {
		return idx
	}
	return findClosedXMLToolEnd(text)
}

func findClosedJSONToolEnd(text string) int {
	pos := 0
	for pos < len(text) {
		i := findNextRealTag(text, tagOpen, pos, 0)
		if i < 0 {
			return -1
		}
		j := strings.Index(text[i+len(tagOpen):], tagClose)
		if j >= 0 {
			body := text[i+len(tagOpen) : i+len(tagOpen)+j]
			if len(parseCallsFromJSON(body)) > 0 {
				return i + len(tagOpen) + j + len(tagClose)
			}
		}
		pos = i + len(tagOpen)
	}
	return -1
}

func findClosedXMLToolEnd(text string) int {
	pos := 0
	for pos < len(text) {
		i := findNextRealTag(text, altOpen, pos, 0)
		if i < 0 {
			return -1
		}
		j := strings.Index(text[i+len(altOpen):], altClose)
		if j >= 0 {
			block := text[i : i+len(altOpen)+j+len(altClose)]
			if len(parseCallsFromXML(block)) > 0 {
				return i + len(altOpen) + j + len(altClose)
			}
		}
		pos = i + len(altOpen)
	}
	return -1
}

// ParseToolCalls extracts <tool_calls> JSON or <function_calls> XML invocations from text.
func ParseToolCalls(text string) (leadingText string, calls []ToolCall) {
	if i := findNextRealTag(text, tagOpen, 0, 0); i >= 0 {
		body := text[i+len(tagOpen):]
		if j := strings.Index(body, tagClose); j >= 0 {
			body = body[:j]
		}
		if parsed := parseCallsFromJSON(body); len(parsed) > 0 {
			return strings.TrimRight(text[:i], " \t\r\n"), parsed
		}
	}
	if k := findNextRealTag(text, altOpen, 0, 0); k >= 0 {
		body := text[k:]
		if j := strings.Index(body, altClose); j >= 0 {
			body = body[:j+len(altClose)]
		}
		if parsed := parseCallsFromXML(body); len(parsed) > 0 {
			return strings.TrimRight(text[:k], " \t\r\n"), parsed
		}
	}
	return text, nil
}

func parseCallsFromJSON(raw string) []ToolCall {
	clean := strings.TrimSpace(raw)
	clean = strings.TrimPrefix(clean, "```json")
	clean = strings.TrimPrefix(clean, "```")
	clean = strings.TrimSuffix(strings.TrimSpace(clean), "```")
	clean = sanitizeJSONStringEscapes(strings.TrimSpace(clean))
	if clean == "" {
		return nil
	}
	var arr []map[string]any
	if err := json.Unmarshal([]byte(clean), &arr); err != nil {
		var single map[string]any
		if sErr := json.Unmarshal([]byte(clean), &single); sErr != nil {
			return nil
		}
		arr = expandSingleObjectCalls(single)
	}
	return normalizeDecodedCalls(arr)
}

func expandSingleObjectCalls(obj map[string]any) []map[string]any {
	if tc, ok := obj["tool_calls"].([]any); ok {
		out := make([]map[string]any, 0, len(tc))
		for _, item := range tc {
			if m, isMap := item.(map[string]any); isMap {
				out = append(out, m)
			}
		}
		return out
	}
	return []map[string]any{obj}
}

func normalizeDecodedCalls(arr []map[string]any) []ToolCall {
	var out []ToolCall
	for _, item := range arr {
		name, _ := item["name"].(string)
		if fn, ok := item["function"].(map[string]any); ok && name == "" {
			name, _ = fn["name"].(string)
		}
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		args := extractArgumentsMap(item)
		out = append(out, ToolCall{ID: newToolCallID(), Name: name, Arguments: args})
	}
	return out
}

func extractArgumentsMap(item map[string]any) map[string]any {
	for _, key := range []string{"arguments", "args", "input", "parameters"} {
		v, exists := item[key]
		if !exists || v == nil {
			continue
		}
		if m, ok := v.(map[string]any); ok {
			return m
		}
		if s, ok := v.(string); ok {
			var parsed map[string]any
			if json.Unmarshal([]byte(s), &parsed) == nil && parsed != nil {
				return parsed
			}
		}
	}
	return map[string]any{}
}

func parseCallsFromXML(body string) []ToolCall {
	matches := xmlInvokeRE.FindAllStringSubmatch(body, -1)
	var out []ToolCall
	for _, m := range matches {
		args := map[string]any{}
		for _, pm := range xmlParamRE.FindAllStringSubmatch(m[2], -1) {
			val := strings.Trim(pm[2], "\r\n")
			var parsed any
			if json.Unmarshal([]byte(strings.TrimSpace(val)), &parsed) == nil && parsed != nil {
				args[pm[1]] = parsed
			} else {
				args[pm[1]] = val
			}
		}
		out = append(out, ToolCall{ID: newToolCallID(), Name: strings.TrimSpace(m[1]), Arguments: args})
	}
	return out
}

func sanitizeJSONStringEscapes(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	inStr := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !inStr {
			if ch == '"' {
				inStr = true
			}
			sb.WriteByte(ch)
			continue
		}
		if ch == '"' {
			inStr = false
			sb.WriteByte(ch)
		} else if ch == '\\' {
			i = writeSanitizedEscape(&sb, s, i)
		} else if ch == '\n' {
			sb.WriteString(`\n`)
		} else if ch == '\r' {
			sb.WriteString(`\r`)
		} else if ch == '\t' {
			sb.WriteString(`\t`)
		} else {
			sb.WriteByte(ch)
		}
	}
	return sb.String()
}

func writeSanitizedEscape(sb *strings.Builder, s string, idx int) int {
	if idx+1 >= len(s) {
		sb.WriteString(`\\`)
		return idx
	}
	next := s[idx+1]
	switch next {
	case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
		sb.WriteByte('\\')
		sb.WriteByte(next)
		return idx + 1
	case 'u':
		if idx+5 < len(s) && isHex4(s[idx+2:idx+6]) {
			sb.WriteString(s[idx : idx+6])
			return idx + 5
		}
	}
	sb.WriteString(`\\`)
	return idx
}

func isHex4(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return len(s) == 4
}

func findEarliestRealOpenTag(buf string, prevByte byte) int {
	i1, i2 := findNextRealTag(buf, tagOpen, 0, prevByte), findNextRealTag(buf, altOpen, 0, prevByte)
	if i1 < 0 || (i2 >= 0 && i2 < i1) {
		return i2
	}
	return i1
}

func findNextRealTag(text, tag string, from int, prevByte byte) int {
	pos := max(from, 0)
	for pos < len(text) {
		idx := strings.Index(text[pos:], tag)
		if idx < 0 {
			return -1
		}
		abs := pos + idx
		before := prevByte
		if abs > 0 {
			before = text[abs-1]
		}
		if before != '`' && before != '"' && before != '\'' && before != '\\' && !strings.HasPrefix(text[abs:], "<tool_calls>[...]") {
			return abs
		}
		pos = abs + len(tag)
	}
	return -1
}

func trailingTagPrefixHold(buf string, prevByte byte) int {
	maxHold := min(len(altOpen)-1, len(buf))
	for k := maxHold; k > 0; k-- {
		suffix := buf[len(buf)-k:]
		if strings.HasPrefix(tagOpen, suffix) || strings.HasPrefix(altOpen, suffix) {
			before := prevByte
			if len(buf) > k {
				before = buf[len(buf)-k-1]
			}
			if before != '`' && before != '"' && before != '\'' && before != '\\' {
				return k
			}
		}
	}
	return 0
}
