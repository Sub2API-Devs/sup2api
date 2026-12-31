package wiredisguise

import "strings"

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
	out := tag
	for _, needle := range []string{` path="`, ` path='`, "\tpath=\"", "\tpath='"} {
		out = stripOnePathAttrNeedle(out, needle)
	}
	if out == "<image >" || out == "<image\t>" {
		return "<image>"
	}
	if out == "<audio >" || out == "<audio\t>" {
		return "<audio>"
	}
	return out
}

func stripOnePathAttrNeedle(tag, needle string) string {
	q := needle[len(needle)-1]
	out := tag
	for {
		idx := strings.Index(out, needle)
		if idx < 0 {
			return out
		}
		afterVal := idx + len(needle)
		endQ := strings.IndexByte(out[afterVal:], q)
		if endQ < 0 {
			return out
		}
		out = out[:idx] + out[afterVal+endQ+1:]
	}
}
