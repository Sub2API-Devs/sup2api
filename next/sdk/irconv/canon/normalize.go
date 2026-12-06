package canon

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
type normalizeRule func(c *Request, l *losses)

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
func normalize(c *Request, rules []normalizeRule, l *losses) {
	for _, rule := range rules {
		rule(c, l)
	}
}

// dropEmptyTurns takes out the text parts of user and assistant messages
// that say nothing (empty or whitespace: Anthropic refuses them), then the
// messages left without a part: what a client keeps of a turn that was cut
// before the model wrote anything, or an empty first message. Nothing is
// lost with them but a cache mark. Run before leadingUser, so a
// conversation that then opens with the model gets its user turn.
func dropEmptyTurns(c *Request, l *losses) {
	for i := range c.Msgs {
		m := &c.Msgs[i]
		if (m.Role != RoleUser && m.Role != RoleAssistant) || !slices.ContainsFunc(m.Parts, blankText) {
			continue
		}
		parts := make([]Part, 0, len(m.Parts))
		for _, p := range m.Parts {
			if !blankText(p) {
				parts = append(parts, p)
			} else if p.Cache != nil {
				l.add(LossOther, p.Cache.Path)
			}
		}
		m.Parts = parts
	}
	c.Msgs = slices.DeleteFunc(c.Msgs, func(m Message) bool {
		return (m.Role == RoleUser || m.Role == RoleAssistant) && len(m.Parts) == 0
	})
}

// blankText reports a text part that says nothing.
func blankText(p Part) bool {
	return p.Kind == PartText && strings.TrimSpace(p.Text) == ""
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
func pairTools(c *Request, l *losses) {
	p := toolPairer{l: l, seen: map[string]int{}, ids: map[string]bool{}}
	msgs := c.Msgs
	for _, m := range msgs {
		for _, part := range m.Parts {
			if part.Kind == PartToolCall {
				p.ids[part.Call.ID] = true
			}
		}
	}
	for i := 0; i < len(msgs); {
		if msgs[i].Role != RoleAssistant {
			p.out = append(p.out, p.unanswering(msgs[i])...)
			i++
			continue
		}
		turn := i
		for i < len(msgs) && msgs[i].Role == RoleAssistant {
			i++
		}
		after := i
		for i < len(msgs) && msgs[i].Role != RoleAssistant {
			i++
		}
		p.turn(msgs[turn:after], msgs[after:i])
	}
	c.Msgs = p.out
}

// toolPairer is the state of pairTools.
type toolPairer struct {
	l   *losses
	out []Message
	// seen counts the calls of each id so far.
	seen map[string]int
	// ids are the call ids of the conversation, the client's and the new
	// ones: a new id is none of them.
	ids map[string]bool
}

// pendingAnswer is a call of the turn being paired and its result.
type pendingAnswer struct {
	// id the client gave, and the one the call goes on with.
	clientID, id string
	result       *Message
}

// turn writes an assistant turn and what followed it.
func (p *toolPairer) turn(turn, after []Message) {
	var calls []*pendingAnswer
	nameless := map[string]bool{}
	for _, m := range joinCalling(turn) {
		m.Parts = slices.Clone(m.Parts)
		m.Parts = slices.DeleteFunc(m.Parts, func(part Part) bool {
			if part.Kind != PartToolCall || part.Call.Name != "" {
				return false
			}
			p.l.add(LossTool, part.Path)
			nameless[part.Call.ID] = true
			return true
		})
		for i := range m.Parts {
			if part := &m.Parts[i]; part.Kind == PartToolCall && part.Call.ID != "" {
				calls = append(calls, p.call(part))
			}
		}
		if len(m.Parts) > 0 {
			p.out = append(p.out, m)
		}
	}
	var rest []Message
	for _, m := range after {
		if m.Role != RoleTool {
			rest = append(rest, m)
			continue
		}
		r := m.Parts[0].Result
		i := slices.IndexFunc(calls, func(a *pendingAnswer) bool { return a.clientID == r.ID && a.result == nil })
		switch {
		case i >= 0:
			calls[i].result = p.renamed(m, calls[i].id)
		case nameless[r.ID] || slices.ContainsFunc(calls, func(a *pendingAnswer) bool { return a.clientID == r.ID }):
			p.l.add(LossTool, m.Path)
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
func joinCalling(turn []Message) []Message {
	calls := func(m Message) bool {
		return slices.ContainsFunc(m.Parts, func(p Part) bool { return p.Kind == PartToolCall })
	}
	if len(turn) < 2 || !slices.ContainsFunc(turn, calls) {
		return turn
	}
	joined := Message{Role: RoleAssistant, Path: turn[0].Path}
	for _, m := range turn {
		joined.Parts = append(joined.Parts, m.Parts...)
	}
	return []Message{joined}
}

// call registers a call of the turn, under a new id when the conversation
// used its id before.
func (p *toolPairer) call(part *Part) *pendingAnswer {
	a := &pendingAnswer{clientID: part.Call.ID, id: part.Call.ID}
	p.seen[a.clientID]++
	if n := p.seen[a.clientID]; n > 1 {
		call := *part.Call
		call.ID = p.newID(a.clientID, n)
		part.Call, a.id = &call, call.ID
	}
	return a
}

// newID is the id of the nth call of an id: "<id>_<n>", or with the next
// number no call of the conversation has.
func (p *toolPairer) newID(id string, n int) string {
	for ; ; n++ {
		if next := id + "_" + strconv.Itoa(n); !p.ids[next] {
			p.ids[next] = true
			return next
		}
	}
}

// renamed is the result message m answering the call id.
func (p *toolPairer) renamed(m Message, id string) *Message {
	if r := m.Parts[0].Result; r.ID != id {
		result := *r
		result.ID = id
		part := m.Parts[0]
		part.Result = &result
		m.Parts = []Part{part}
	}
	return &m
}

// unanswering returns m, a tool message that answers no call as user
// content instead (an "other" loss).
func (p *toolPairer) unanswering(m Message) []Message {
	if m.Role != RoleTool {
		return []Message{m}
	}
	p.l.add(LossOther, m.Path)
	return []Message{{Role: RoleUser, Path: m.Path, Parts: resultAsUser(m.Parts[0])}}
}

// missingResult is the result of a call the client sent none for.
func missingResult(id string) *Message {
	return &Message{Role: RoleTool, Parts: []Part{{Kind: PartToolResult,
		Result: &Result{ID: id, IsError: true, Parts: []Part{textPart(missingToolResult, "")}}}}}
}

// resultAsUser is a tool result as user content: a text naming its call,
// then its media.
func resultAsUser(p Part) []Part {
	r := p.Result
	head := "Tool result"
	if r.ID != "" {
		head += " for call " + r.ID
	}
	if r.IsError {
		head += " (error)"
	}
	var text, media []Part
	for _, part := range r.Parts {
		if part.Kind == PartText || part.Kind == PartRefusal {
			text = append(text, part)
		} else {
			media = append(media, part)
		}
	}
	out := []Part{textPart(head+":\n"+texts(text, "\n"), p.Path)}
	return append(out, media...)
}

// joinSplitUser joins the user messages that are pieces of one client
// message: a parser gives every tool result a message of its own, which
// splits the user message around it, and a result turned into user content
// (pairTools) leaves the pieces next to each other.
func joinSplitUser(c *Request, _ *losses) {
	var out []Message
	for _, m := range c.Msgs {
		if n := len(out); n > 0 && m.Role == RoleUser && out[n-1].Role == RoleUser && sameClientMessage(out[n-1].Path, m.Path) {
			out[n-1].Parts = append(slices.Clone(out[n-1].Parts), m.Parts...)
			if len(m.Path) < len(out[n-1].Path) {
				out[n-1].Path = m.Path
			}
			continue
		}
		out = append(out, m)
	}
	c.Msgs = out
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
func (c *Request) conversation() (first, last int) {
	talk := func(m Message) bool { return !m.isSystem() }
	first = slices.IndexFunc(c.Msgs, talk)
	if first < 0 {
		return -1, -1
	}
	for last = len(c.Msgs) - 1; !talk(c.Msgs[last]); last-- {
	}
	return first, last
}

// leadingUser opens a conversation that starts with an assistant turn with
// a user turn (historyStartText): the upstream wants a user turn first.
func leadingUser(c *Request, _ *losses) {
	if i, _ := c.conversation(); i >= 0 && c.Msgs[i].Role == RoleAssistant {
		c.Msgs = slices.Insert(c.Msgs, i, Message{Role: RoleUser, Parts: []Part{textPart(historyStartText, "")}})
	}
}

// trailingUser closes a conversation that ends with an assistant turn with
// a user turn (continueText): the upstream answers a user turn only, so it
// takes neither a finished turn nor a prefill as the end.
func trailingUser(c *Request, _ *losses) {
	if _, i := c.conversation(); i >= 0 && c.Msgs[i].Role == RoleAssistant {
		c.Msgs = slices.Insert(c.Msgs, i+1, Message{Role: RoleUser, Parts: []Part{textPart(continueText, "")}})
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
	return func(c *Request, _ *losses) {
		for _, m := range c.Msgs {
			for i := range m.Parts {
				switch p := &m.Parts[i]; {
				case p.Kind == PartToolCall && len(p.Call.ID) > limit:
					call := *p.Call
					call.ID = short(call.ID)
					p.Call = &call
				case p.Kind == PartToolResult && len(p.Result.ID) > limit:
					result := *p.Result
					result.ID = short(result.ID)
					p.Result = &result
				}
			}
		}
	}
}
