package convert

import "slices"

// Gemini validates the shape of a conversation that other protocols leave
// loose (CONVERT-MATRIX §9.9): every function call of a model turn is
// answered by a functionResponse in the user turn right after it, user and
// model turns alternate, and the conversation starts with a user turn.
// shapeGeminiHistory makes a client conversation fit. Everything it adds is
// fixed text, so a conversation converts to the same bytes on every turn
// and upstream prompt caching keeps working.

const (
	// geminiHistoryStart opens a conversation that starts with an
	// assistant turn.
	geminiHistoryStart = "[Earlier conversation omitted.]"
	// geminiMissingResult answers, as an error, a call the client sent no
	// result for (an interrupted turn).
	geminiMissingResult = "No result is available for this tool call: the turn was interrupted before it finished."
)

// shapeGeminiHistory groups the non-system messages into alternating
// turns (role assistant or user; tool messages belong to the user turn)
// and pairs tool calls with results: the user turn after a model turn with
// calls starts with one result per call, in call order, the first the
// client gave for its id or an error result when it gave none (a user turn
// holding them is added when the model turn is last or followed by
// another). A result answering no call of the model turn just before -
// unknown, repeated or late - becomes user text and media (an "other"
// loss). A conversation starting with an assistant turn gets a user turn
// before it.
func shapeGeminiHistory(msgs []canonMsg, l *losses) []canonMsg {
	var turns []canonMsg
	for _, m := range msgs {
		if m.isSystem() {
			continue
		}
		role := roleUser
		if m.role == roleAssistant {
			role = roleAssistant
		}
		if n := len(turns); n > 0 && turns[n-1].role == role {
			turns[n-1].parts = append(turns[n-1].parts, m.parts...)
			continue
		}
		turns = append(turns, canonMsg{role: role, path: m.path, parts: slices.Clone(m.parts)})
	}
	var out []canonMsg
	if len(turns) > 0 && turns[0].role == roleAssistant {
		out = append(out, canonMsg{role: roleUser, path: turns[0].path, parts: []canonPart{textPart(geminiHistoryStart, turns[0].path)}})
	}
	for i := 0; i < len(turns); i++ {
		t := turns[i]
		if t.role == roleUser {
			out = append(out, answerCalls(nil, t, l))
			continue
		}
		out = append(out, t)
		var calls []*canonCall
		for _, p := range t.parts {
			if p.kind == partToolCall && p.call.id != "" {
				calls = append(calls, p.call)
			}
		}
		if len(calls) == 0 {
			continue
		}
		next := canonMsg{role: roleUser, path: t.path}
		if i+1 < len(turns) {
			i++
			next = turns[i]
		}
		out = append(out, answerCalls(calls, next, l))
	}
	return out
}

// answerCalls returns user turn t starting with the results of calls (see
// shapeGeminiHistory); its other results become text.
func answerCalls(calls []*canonCall, t canonMsg, l *losses) canonMsg {
	first := map[string]canonPart{}
	var rest []canonPart
	for _, p := range t.parts {
		if p.kind != partToolResult {
			rest = append(rest, p)
			continue
		}
		id := p.result.id
		_, taken := first[id]
		if !taken && slices.ContainsFunc(calls, func(c *canonCall) bool { return c.id == id }) {
			first[id] = p
			continue
		}
		l.add(LossOther, p.path)
		rest = append(rest, resultAsUser(p)...)
	}
	parts := make([]canonPart, 0, len(calls)+len(rest))
	used := map[string]bool{}
	for _, c := range calls {
		p, ok := first[c.id]
		if !ok || used[c.id] {
			p = canonPart{kind: partToolResult, path: t.path, result: &canonResult{id: c.id, isError: true,
				parts: []canonPart{textPart(geminiMissingResult, t.path)}}}
		}
		used[c.id] = true
		parts = append(parts, p)
	}
	t.parts = append(parts, rest...)
	return t
}

// resultAsUser is a tool result as user content: a text naming its call,
// then its media.
func resultAsUser(p canonPart) []canonPart {
	r := p.result
	head := "Tool result for call " + r.id
	if r.isError {
		head += " (error)"
	}
	var text []canonPart
	var media []canonPart
	for _, part := range r.parts {
		if part.kind == partText || part.kind == partRefusal {
			text = append(text, part)
		} else {
			media = append(media, part)
		}
	}
	out := []canonPart{textPart(head+":\n"+texts(text, "\n"), p.path)}
	return append(out, media...)
}
