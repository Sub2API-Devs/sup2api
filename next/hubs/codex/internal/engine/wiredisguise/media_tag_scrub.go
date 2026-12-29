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
