package convert

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
)

// A client conversation is looser than an upstream takes it: a tool call
// nobody answered, a result whose call the client trimmed away, calls split
// over two messages, a conversation that starts or ends with the model.
// The normalize stage runs between parse and build and makes the parsed
// request fit the target protocol (CONVERT-MATRIX §9.9): each protocol
// lists its rules (builtinProtocols), each rule is a function of the
// request alone.
//
// Everything a rule adds is fixed text without a client path, so a
// conversation converts to the same bytes on every turn (upstream prompt
// caching keeps working) and what is added is no loss. A rule records a
// loss only where it rewrites or drops what the client sent, at its path.
//
// System and developer messages are not the rules' business: they stay
// where they are, for the builder to place.

// normalizeRule reshapes a parsed request for the target protocol.
type normalizeRule func(c *canonReq, l *losses)

// Fixed texts of the rules.
const (
	// missingToolResult answers, as an error, a call the client sent no
	// result for (an interrupted turn).
	missingToolResult = "No result is available for this tool call: the turn was interrupted before it finished."
	// historyStartText opens a conversation that starts with an assistant
	// turn.
	historyStartText = "[Earlier conversation omitted.]"
	// continueText closes a conversation that ends with an assistant turn,
	// for an upstream that only answers a user turn.
	continueText = "[Continue.]"
)

// Call id limits of the OpenAI protocols.
const (
	chatCallIDLimit      = 40
	responsesCallIDLimit = 64
)

// toolRules are the rules of every target: all four protocols want each
// call answered once, right after its turn.
var toolRules = []normalizeRule{dropEmptyTurns, pairTools, joinSplitUser}

func rules(common []normalizeRule, more ...normalizeRule) []normalizeRule {
	return append(slices.Clone(common), more...)
}

// normalize runs the rules of a target protocol.
func normalize(c *canonReq, rules []normalizeRule, l *losses) {
	for _, rule := range rules {
		rule(c, l)
	}
}

// dropEmptyTurns takes out the assistant messages that say nothing (no
// part, or empty text only): what a client keeps of a turn that was cut
// before the model wrote anything. Nothing is lost with them.
func dropEmptyTurns(c *canonReq, _ *losses) {
	c.msgs = slices.DeleteFunc(c.msgs, func(m canonMsg) bool {
		return m.role == roleAssistant && !slices.ContainsFunc(m.parts, func(p canonPart) bool {
			return p.kind != partText || p.text != ""
		})
	})
}

// pairTools pairs tool calls with results. The calls of an assistant turn
// (consecutive assistant messages: a client may split parallel calls over
// several, which become one message) are answered by the results that
// follow it, up to the next assistant message. After the turn come one
// result per call, in call order, then everything else that followed, in
// its order:
//
//   - a call without a result gets one saying so, as an error
//     (missingToolResult);
//   - results scattered between other messages move up to the turn;
//   - a second result for a call is dropped (a tool loss);
//   - a result that answers no call of the turn (its call was trimmed away,
//     or it comes too late) becomes user content (an "other" loss);
//   - a call without a name goes, with its results (a tool loss each);
//   - a call id used before in the conversation gets a new one, with its
//     results: ids are unique upstream.
func pairTools(c *canonReq, l *losses) {
	p := toolPairer{l: l, seen: map[string]int{}}
	msgs := c.msgs
	for i := 0; i < len(msgs); {
		if msgs[i].role != roleAssistant {
			p.out = append(p.out, p.unanswering(msgs[i])...)
			i++
			continue
		}
		turn := i
		for i < len(msgs) && msgs[i].role == roleAssistant {
			i++
		}
		after := i
		for i < len(msgs) && msgs[i].role != roleAssistant {
			i++
		}
		p.turn(msgs[turn:after], msgs[after:i])
	}
	c.msgs = p.out
}

// toolPairer is the state of pairTools.
type toolPairer struct {
	l   *losses
	out []canonMsg
	// seen counts the calls of each id so far.
	seen map[string]int
}

// pendingAnswer is a call of the turn being paired and its result.
type pendingAnswer struct {
	// id the client gave, and the one the call goes on with.
	clientID, id string
	result       *canonMsg
}

// turn writes an assistant turn and what followed it.
func (p *toolPairer) turn(turn, after []canonMsg) {
	var calls []*pendingAnswer
	nameless := map[string]bool{}
	for _, m := range joinCalling(turn) {
		m.parts = slices.Clone(m.parts)
		m.parts = slices.DeleteFunc(m.parts, func(part canonPart) bool {
			if part.kind != partToolCall || part.call.name != "" {
				return false
			}
			p.l.add(LossTool, part.path)
			nameless[part.call.id] = true
			return true
		})
		for i := range m.parts {
			if part := &m.parts[i]; part.kind == partToolCall && part.call.id != "" {
				calls = append(calls, p.call(part))
			}
		}
		if len(m.parts) > 0 {
			p.out = append(p.out, m)
		}
	}
	var rest []canonMsg
	for _, m := range after {
		if m.role != roleTool {
			rest = append(rest, m)
			continue
		}
		r := m.parts[0].result
		i := slices.IndexFunc(calls, func(a *pendingAnswer) bool { return a.clientID == r.id && a.result == nil })
		switch {
		case i >= 0:
			calls[i].result = p.renamed(m, calls[i].id)
		case nameless[r.id] || slices.ContainsFunc(calls, func(a *pendingAnswer) bool { return a.clientID == r.id }):
			p.l.add(LossTool, m.path)
		default:
			rest = append(rest, p.unanswering(m)...)
		}
	}
	for _, a := range calls {
		if a.result == nil {
			a.result = missingResult(a.id)
		}
		p.out = append(p.out, *a.result)
	}
	p.out = append(p.out, rest...)
}

// joinCalling makes one message of an assistant turn in several messages
// that calls tools: the results follow the message of their calls, so
// calls split over messages cannot stay apart.
func joinCalling(turn []canonMsg) []canonMsg {
	calls := func(m canonMsg) bool {
		return slices.ContainsFunc(m.parts, func(p canonPart) bool { return p.kind == partToolCall })
	}
	if len(turn) < 2 || !slices.ContainsFunc(turn, calls) {
		return turn
	}
	joined := canonMsg{role: roleAssistant, path: turn[0].path}
	for _, m := range turn {
		joined.parts = append(joined.parts, m.parts...)
	}
	return []canonMsg{joined}
}

// call registers a call of the turn, under a new id when the conversation
// used its id before.
func (p *toolPairer) call(part *canonPart) *pendingAnswer {
	a := &pendingAnswer{clientID: part.call.id, id: part.call.id}
	p.seen[a.clientID]++
	if n := p.seen[a.clientID]; n > 1 {
		call := *part.call
		call.id = a.clientID + "_" + strconv.Itoa(n)
		part.call, a.id = &call, call.id
	}
	return a
}

// renamed is the result message m answering the call id.
func (p *toolPairer) renamed(m canonMsg, id string) *canonMsg {
	if r := m.parts[0].result; r.id != id {
		result := *r
		result.id = id
		part := m.parts[0]
		part.result = &result
		m.parts = []canonPart{part}
	}
	return &m
}

// unanswering returns m, a tool message that answers no call as user
// content instead (an "other" loss).
func (p *toolPairer) unanswering(m canonMsg) []canonMsg {
	if m.role != roleTool {
		return []canonMsg{m}
	}
	p.l.add(LossOther, m.path)
	return []canonMsg{{role: roleUser, path: m.path, parts: resultAsUser(m.parts[0])}}
}

// missingResult is the result of a call the client sent none for.
func missingResult(id string) *canonMsg {
	return &canonMsg{role: roleTool, parts: []canonPart{{kind: partToolResult,
		result: &canonResult{id: id, isError: true, parts: []canonPart{textPart(missingToolResult, "")}}}}}
}

// resultAsUser is a tool result as user content: a text naming its call,
// then its media.
func resultAsUser(p canonPart) []canonPart {
	r := p.result
	head := "Tool result"
	if r.id != "" {
		head += " for call " + r.id
	}
	if r.isError {
		head += " (error)"
	}
	var text, media []canonPart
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

// joinSplitUser joins the user messages that are pieces of one client
// message: a parser gives every tool result a message of its own, which
// splits the user message around it, and a result turned into user content
// (pairTools) leaves the pieces next to each other.
func joinSplitUser(c *canonReq, _ *losses) {
	var out []canonMsg
	for _, m := range c.msgs {
		if n := len(out); n > 0 && m.role == roleUser && out[n-1].role == roleUser && sameClientMessage(out[n-1].path, m.path) {
			out[n-1].parts = append(slices.Clone(out[n-1].parts), m.parts...)
			if len(m.path) < len(out[n-1].path) {
				out[n-1].path = m.path
			}
			continue
		}
		out = append(out, m)
	}
	c.msgs = out
}

// sameClientMessage reports two paths in one client message: equal, or one
// below the other ("contents[1]" and "contents[1].parts[2]").
func sameClientMessage(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	return a == b || strings.HasPrefix(b, a+".")
}

// conversation returns the indexes of the first and the last message that
// is not a system message, -1 when there is none.
func (c *canonReq) conversation() (first, last int) {
	talk := func(m canonMsg) bool { return !m.isSystem() }
	first = slices.IndexFunc(c.msgs, talk)
	if first < 0 {
		return -1, -1
	}
	for last = len(c.msgs) - 1; !talk(c.msgs[last]); last-- {
	}
	return first, last
}

// leadingUser opens a conversation that starts with an assistant turn with
// a user turn (historyStartText): the upstream wants a user turn first.
func leadingUser(c *canonReq, _ *losses) {
	if i, _ := c.conversation(); i >= 0 && c.msgs[i].role == roleAssistant {
		c.msgs = slices.Insert(c.msgs, i, canonMsg{role: roleUser, parts: []canonPart{textPart(historyStartText, "")}})
	}
}

// trailingUser closes a conversation that ends with an assistant turn with
// a user turn (continueText): the upstream answers a user turn only, so it
// takes neither a finished turn nor a prefill as the end.
func trailingUser(c *canonReq, _ *losses) {
	if _, i := c.conversation(); i >= 0 && c.msgs[i].role == roleAssistant {
		c.msgs = slices.Insert(c.msgs, i+1, canonMsg{role: roleUser, parts: []canonPart{textPart(continueText, "")}})
	}
}

// shortCallIDs is the rule that makes call ids fit a protocol's limit: a
// longer id (another upstream issued it) becomes "call_" and 32 hex digits
// of its hash, on the call and on its result alike. The reply names new
// calls only, so nothing maps back.
func shortCallIDs(limit int) normalizeRule {
	short := func(id string) string {
		if len(id) <= limit {
			return id
		}
		sum := sha256.Sum256([]byte(id))
		return "call_" + hex.EncodeToString(sum[:16])
	}
	return func(c *canonReq, _ *losses) {
		for _, m := range c.msgs {
			for i := range m.parts {
				switch p := &m.parts[i]; {
				case p.kind == partToolCall && len(p.call.id) > limit:
					call := *p.call
					call.id = short(call.id)
					p.call = &call
				case p.kind == partToolResult && len(p.result.id) > limit:
					result := *p.result
					result.id = short(result.id)
					p.result = &result
				}
			}
		}
	}
}
