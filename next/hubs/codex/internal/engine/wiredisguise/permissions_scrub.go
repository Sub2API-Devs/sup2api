package wiredisguise

import "strings"

const permsBlockClose = "</permissions instructions>"

type taggedSpanRewriter func(rawInner, afterClose string) (replacement string, consumeAfter int)

func runtimeOSForSandbox(sandbox string) string {
	switch strings.ToLower(strings.TrimSpace(sandbox)) {
	case "windows_sandbox", "windows_elevated", "windows_mxc":
		return "windows"
	case "seccomp":
		return "linux"
	default:
		return "macos"
	}
}

func isFenceLineAt(s string, pos int) bool {
	for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t') {
		pos++
	}
	return strings.HasPrefix(s[pos:], "```")
}

func advancePastLine(s string, pos int) int {
	nl := strings.IndexByte(s[pos:], '\n')
	if nl < 0 {
		return len(s)
	}
	return pos + nl + 1
}

func findCloseTagOutsideInnerFences(sub, closeTag string) int {
	inFence := false
	lineStart := false
	for i := 0; i < len(sub); {
		if lineStart && isFenceLineAt(sub, i) {
			inFence = !inFence
			i = advancePastLine(sub, i)
			lineStart = true
			continue
		}
		if !inFence && strings.HasPrefix(sub[i:], closeTag) {
			return i
		}
		lineStart = sub[i] == '\n'
		i++
	}
	return -1
}

func applyTaggedSpanAt(out *strings.Builder, s string, pos int, openTag, closeTag string, fn taggedSpanRewriter) (int, bool) {
	bodyStart := pos + len(openTag)
	end := findCloseTagOutsideInnerFences(s[bodyStart:], closeTag)
	if end < 0 {
		return pos, false
	}
	afterIdx := bodyStart + end + len(closeTag)
	rep, consume := fn(s[bodyStart:bodyStart+end], s[afterIdx:])
	out.WriteString(rep)
	return afterIdx + consume, true
}

func rewriteTaggedSpansOutsideCodeFences(s, openTag, closeTag string, fn taggedSpanRewriter) string {
	if !strings.Contains(s, openTag) || !strings.Contains(s, closeTag) {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	inFence := false
	lineStart := true
	for i := 0; i < len(s); {
		if lineStart && isFenceLineAt(s, i) {
			inFence = !inFence
			next := advancePastLine(s, i)
			out.WriteString(s[i:next])
			i = next
			lineStart = true
			continue
		}
		if !inFence && strings.HasPrefix(s[i:], openTag) {
			next, handled := applyTaggedSpanAt(&out, s, i, openTag, closeTag, fn)
			if handled {
				i = next
				lineStart = i == 0 || s[i-1] == '\n'
				continue
			}
		}
		out.WriteByte(s[i])
		lineStart = s[i] == '\n'
		i++
	}
	return out.String()
}

// scrubForeignPermissionsWritableRoots removes all "The writable root(s) ..." sentences inside
// non-fenced <permissions instructions> blocks on Track 1 official Codex requests (both same-OS
// and cross-OS host paths), matching codex-rs 0.180.0 writable_roots.rs empty-roots omission.
func scrubForeignPermissionsWritableRoots(text, _ string) string {
	return scrubPermissionsWritableRoots(text)
}

func scrubPermissionsWritableRoots(text string) string {
	if !strings.Contains(text, permissionsInstructionsMarker) || !strings.Contains(text, "The writable root") {
		return text
	}
	return rewriteTaggedSpansOutsideCodeFences(text, permissionsInstructionsMarker, permsBlockClose, func(rawInner, _ string) (string, int) {
		cleaned := scrubWritableRootsInPermissionsBody(rawInner)
		return permissionsInstructionsMarker + cleaned + permsBlockClose, 0
	})
}

func scrubWritableRootsInPermissionsBody(body string) string {
	lines := strings.Split(body, "\n")
	kept := make([]string, 0, len(lines))
	changed := false
	for _, line := range lines {
		next, drop := scrubWritableRootsFromLine(line)
		if drop {
			changed = true
			continue
		}
		if next != line {
			changed = true
		}
		kept = append(kept, next)
	}
	if !changed {
		return body
	}
	return strings.Join(kept, "\n")
}

func scrubWritableRootsFromLine(line string) (string, bool) {
	cr := ""
	work := line
	if strings.HasSuffix(work, "\r") {
		cr, work = "\r", work[:len(work)-1]
	}
	origTrimmed := strings.TrimSpace(work)
	work = stripLeadingWritableRoots(work)
	for _, marker := range [2]string{" The writable root is ", " The writable roots are "} {
		work = stripInlineWritableRoots(work, marker)
	}
	if origTrimmed != "" && strings.TrimSpace(work) == "" {
		return "", true
	}
	return work + cr, false
}

func stripLeadingWritableRoots(line string) string {
	trimmedLeft := strings.TrimLeft(line, " \t")
	if !isWritableRootsSentence(trimmedLeft) {
		return line
	}
	leadLen := len(line) - len(trimmedLeft)
	sentLen := writableRootsSentenceLen(trimmedLeft)
	tail := strings.TrimLeft(trimmedLeft[sentLen:], " ")
	if tail == "" {
		return ""
	}
	return line[:leadLen] + tail
}

func stripInlineWritableRoots(line, marker string) string {
	if !strings.Contains(line, marker) {
		return line
	}
	var out strings.Builder
	rest := line
	for {
		idx := strings.Index(rest, marker)
		if idx < 0 {
			out.WriteString(rest)
			break
		}
		sentLen := writableRootsSentenceLen(rest[idx:])
		out.WriteString(rest[:idx])
		rest = rest[idx+sentLen:]
	}
	return out.String()
}

func writableRootsSentenceLen(sub string) int {
	inTick := false
	for i := 0; i < len(sub); i++ {
		if sub[i] == '`' {
			inTick = !inTick
			continue
		}
		if !inTick && sub[i] == '.' && (i+1 == len(sub) || sub[i+1] == ' ') {
			return i + 1
		}
	}
	return len(sub)
}

func isWritableRootsSentence(trimmed string) bool {
	return strings.HasPrefix(trimmed, "The writable root is ") ||
		strings.HasPrefix(trimmed, "The writable roots are ")
}
