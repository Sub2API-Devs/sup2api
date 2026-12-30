package acp

import "strings"

// sanitizeJSONStringEscapes repairs the escapes models get wrong inside JSON strings: raw control characters and
// invalid backslash sequences.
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
