package wiredisguise

import (
	"strings"
	"time"
)

const (
	envContextClose    = "</environment_context>"
	canonicalEnvTZ     = "UTC"
	isoDateValueLength = len("2006-01-02")
)

func scrubEnvironmentContextBlocks(text string, nowMs int64) string {
	if !strings.Contains(text, envContextMarker) {
		return text
	}
	var sb strings.Builder
	rest := text
	for {
		start := strings.Index(rest, envContextMarker)
		if start < 0 {
			sb.WriteString(rest)
			break
		}
		sb.WriteString(rest[:start])
		afterOpen := rest[start:]
		closeIdx := strings.Index(afterOpen, envContextClose)
		if closeIdx < 0 {
			if strings.HasPrefix(strings.TrimSpace(rest), envContextMarker) {
				sb.WriteString(scrubSingleEnvContextBlock(afterOpen, nowMs))
			} else {
				sb.WriteString(afterOpen)
			}
			break
		}
		blockEnd := closeIdx + len(envContextClose)
		sb.WriteString(scrubSingleEnvContextBlock(afterOpen[:blockEnd], nowMs))
		rest = afterOpen[blockEnd:]
	}
	return sb.String()
}

// scrubSingleEnvContextBlock keeps <cwd>, <shell>, <filesystem> intact while
// stripping <shell_version> and normalizing/populating <current_date> and <timezone> to UTC.
func scrubSingleEnvContextBlock(block string, nowMs int64) string {
	out := stripEnvContextTag(block, "shell_version")
	hasCurrentDate := hasEnvContextTag(out, "current_date")
	hasCurrentDateUTC := hasEnvContextTag(out, "current_date_utc")
	hasTimezone := hasEnvContextTag(out, "timezone")
	if hasCurrentDate {
		out = stripEnvContextTag(out, "current_date_utc")
		out = rewriteEnvContextTagValue(out, "current_date", "current_date", func(inner string) string {
			return canonicalUTCDateString(nowMs, inner)
		})
	} else if hasCurrentDateUTC {
		out = rewriteEnvContextTagValue(out, "current_date_utc", "current_date", func(inner string) string {
			return canonicalUTCDateString(nowMs, inner)
		})
		hasCurrentDate = true
	}
	if hasTimezone {
		out = rewriteEnvContextTagValue(out, "timezone", "timezone", func(_ string) string {
			return canonicalEnvTZ
		})
	}
	if hasCurrentDate && !hasEnvContextTag(out, "timezone") {
		if _, end, ok := findEnvTagSpan(out, "current_date", 0); ok {
			out = out[:end] + "\n  <timezone>" + canonicalEnvTZ + "</timezone>" + out[end:]
		}
	} else if hasTimezone && !hasEnvContextTag(out, "current_date") {
		if start, _, ok := findEnvTagSpan(out, "timezone", 0); ok {
			out = out[:start] + "<current_date>" + canonicalUTCDateString(nowMs, "") + "</current_date>\n  " + out[start:]
		}
	}
	return out
}

func hasEnvContextTag(block, tag string) bool {
	_, _, ok := findEnvTagSpan(block, tag, 0)
	return ok
}

func canonicalUTCDateString(nowMs int64, fallbackInner string) string {
	if nowMs > 0 {
		return time.UnixMilli(nowMs).UTC().Format("2006-01-02")
	}
	trimmed := strings.TrimSpace(fallbackInner)
	if isISODateString(trimmed) {
		return trimmed
	}
	return time.Now().UTC().Format("2006-01-02")
}

func isISODateString(s string) bool {
	if len(s) != isoDateValueLength || s[4] != '-' || s[7] != '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if i == 4 || i == 7 {
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func rewriteEnvContextTagValue(block, tag, outTag string, fn func(inner string) string) string {
	if !strings.Contains(block, "<"+tag) {
		return block
	}
	closeLit := "</" + tag + ">"
	out := block
	searchFrom := 0
	for {
		tagStart, tagEnd, ok := findEnvTagSpan(out, tag, searchFrom)
		if !ok {
			return out
		}
		span := out[tagStart:tagEnd]
		gtIdx := strings.IndexByte(span, '>')
		var inner string
		if gtIdx >= 0 && gtIdx > 0 && span[gtIdx-1] == '/' {
			inner = ""
		} else if gtIdx < 0 || !strings.HasSuffix(span, closeLit) {
			cutStart, cutEnd := expandEnvTagOwnLineSpan(out, tagStart, tagEnd)
			out = out[:cutStart] + out[cutEnd:]
			searchFrom = cutStart
			continue
		} else {
			inner = span[gtIdx+1 : len(span)-len(closeLit)]
		}
		repl := "<" + outTag + ">" + fn(inner) + "</" + outTag + ">"
		out = out[:tagStart] + repl + out[tagEnd:]
		searchFrom = tagStart + len(repl)
	}
}

func findEnvTagSpan(s, tag string, from int) (tagStart, tagEnd int, ok bool) {
	openPfx := "<" + tag
	closeLit := "</" + tag + ">"
	for pos := from; pos < len(s); {
		rel := strings.Index(s[pos:], openPfx)
		if rel < 0 {
			return 0, 0, false
		}
		idx := pos + rel
		afterName := idx + len(openPfx)
		if afterName >= len(s) || !isXMLTagBoundaryByte(s[afterName]) {
			pos = afterName
			continue
		}
		gtRel := strings.IndexByte(s[afterName:], '>')
		if gtRel < 0 {
			return 0, 0, false
		}
		gtIdx := afterName + gtRel
		if s[gtIdx-1] == '/' {
			return idx, gtIdx + 1, true
		}
		closeRel := strings.Index(s[gtIdx+1:], closeLit)
		if closeRel < 0 {
			pos = gtIdx + 1
			continue
		}
		return idx, gtIdx + 1 + closeRel + len(closeLit), true
	}
	return 0, 0, false
}

func isXMLTagBoundaryByte(b byte) bool {
	return b == '>' || b == '/' || b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func stripEnvContextTag(block, tag string) string {
	if !strings.Contains(block, "<"+tag) {
		return block
	}
	out := block
	searchFrom := 0
	for {
		tagStart, tagEnd, ok := findEnvTagSpan(out, tag, searchFrom)
		if !ok {
			return out
		}
		cutStart, cutEnd := expandEnvTagOwnLineSpan(out, tagStart, tagEnd)
		out = out[:cutStart] + out[cutEnd:]
		searchFrom = cutStart
	}
}

func expandEnvTagOwnLineSpan(s string, tagStart, tagEnd int) (int, int) {
	left := tagStart
	for left > 0 && (s[left-1] == ' ' || s[left-1] == '\t') {
		left--
	}
	if left > 0 && s[left-1] != '\n' {
		return tagStart, tagEnd
	}
	right := tagEnd
	for right < len(s) && (s[right] == ' ' || s[right] == '\t') {
		right++
	}
	if right < len(s) && s[right] == '\r' && right+1 < len(s) && s[right+1] == '\n' {
		return left, right + 2
	}
	if right < len(s) && s[right] == '\n' {
		return left, right + 1
	}
	if strings.HasPrefix(s[right:], envContextClose) {
		return left, right
	}
	return tagStart, tagEnd
}

// stripMediaWrapperPaths removes local host filesystem path="..." attributes from
// <image ... path="..."> and <audio ... path="..."> wrapper tags in user text.
func stripMediaWrapperPaths(text string) string {
	if !strings.Contains(text, "<image ") && !strings.Contains(text, "<audio ") {
		return text
	}
	if !strings.Contains(text, "\n") &&
		(strings.HasPrefix(text, "<image name=") || strings.HasPrefix(text, "<audio name=")) &&
		strings.HasSuffix(text, `">`) {
		if idx := strings.Index(text, `] path="`); idx >= 0 {
			return text[:idx+1] + ">"
		}
	}
	out := stripMediaTagPathByPrefix(text, "<image ")
	return stripMediaTagPathByPrefix(out, "<audio ")
}

func stripMediaTagPathByPrefix(s, openPfx string) string {
	if !strings.Contains(s, openPfx) {
		return s
	}
	var sb strings.Builder
	rest := s
	for {
		idx := strings.Index(rest, openPfx)
		if idx < 0 {
			sb.WriteString(rest)
			break
		}
		sb.WriteString(rest[:idx])
		tagPart := rest[idx:]
		end := findMediaWrapperTagEnd(tagPart)
		if end < 0 {
			sb.WriteString(tagPart)
			break
		}
		sb.WriteString(removePathAttrFromTag(tagPart[:end+1]))
		rest = tagPart[end+1:]
	}
	return sb.String()
}

func findMediaWrapperTagEnd(s string) int {
	var quote byte
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '\n' || c == '\r' {
			return -1
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
		} else if c == '>' {
			return i
		}
	}
	return -1
}

func removePathAttrFromTag(tag string) string {
	for _, needle := range []string{` path="`, ` path='`} {
		idx := strings.Index(tag, needle)
		if idx < 0 {
			continue
		}
		q := needle[len(needle)-1]
		afterVal := idx + len(needle)
		endQ := strings.IndexByte(tag[afterVal:], q)
		if endQ < 0 {
			continue
		}
		cleaned := tag[:idx] + tag[afterVal+endQ+1:]
		if cleaned == "<image >" {
			return "<image>"
		}
		if cleaned == "<audio >" {
			return "<audio>"
		}
		return cleaned
	}
	return tag
}
