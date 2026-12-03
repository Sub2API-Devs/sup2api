package convert

import (
	"encoding/json"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert/gts1"
)

// anthropicWriter writes Messages replies (CONVERT-MATRIX §9.8): thinking
// blocks carry no signature (D8) but a Gemini one under a gts1 binding
// (§9.10), refusals are text, a custom tool's input is wrapped as
// {"input": ...} and sent whole when its block stops.
type anthropicWriter struct {
	writerBase
	idx  map[int]int // content index per written block
	next int         // the next content index
}

var (
	_ truncator   = (*anthropicWriter)(nil)
	_ stateKeeper = (*anthropicWriter)(nil)
)

func newAnthropicWriter(o respOpts) eventWriter {
	w := &anthropicWriter{idx: map[int]int{}}
	w.init(w, writerCaps{citations: true}, o)
	return w
}

func anthropicID(m *Msg) string {
	if strings.HasPrefix(m.ID, "msg_") {
		return m.ID
	}
	return "msg_" + m.ID
}

func anthropicWritten(b *Block) bool { return b.Kind != BlockImage && b.Kind != BlockOpaque }

func anthropicUsage(u Usage) jmap {
	write := u.CacheWrite5m + u.CacheWrite1h
	out := jmap{"input_tokens": max(0, u.Input-u.CacheRead-write), "output_tokens": u.Output,
		"cache_read_input_tokens": u.CacheRead, "cache_creation_input_tokens": write}
	if write > 0 {
		out["cache_creation"] = jmap{"ephemeral_5m_input_tokens": u.CacheWrite5m, "ephemeral_1h_input_tokens": u.CacheWrite1h}
	}
	return out
}

// anthropicStop is the stop_reason and stop_sequence of a finish: the
// upstream's own word when it was an Anthropic one, else the word of the
// reason.
func anthropicStop(f Finish) (reason string, seq any) {
	if f.Anthropic != "" && f.Anthropic != "stop_sequence" {
		return f.Anthropic, nil
	}
	switch f.Reason {
	case FinishToolUse:
		return "tool_use", nil
	case FinishLength:
		return "max_tokens", nil
	case FinishFilter:
		return "refusal", nil
	}
	if f.StopSequence != "" {
		return "stop_sequence", f.StopSequence
	}
	return "end_turn", nil
}

// anthropicCitation is a url citation; cited_text is the cited range of
// the block text, when the upstream gave one.
func anthropicCitation(c Citation, text string) jmap {
	cited := ""
	if r := []rune(text); c.Start < c.End && c.End <= len(r) {
		cited = string(r[c.Start:c.End])
	}
	return jmap{"type": "web_search_result_location", "url": c.URL, "title": c.Title, "cited_text": cited}
}

// gts1Binding is the binding a block's signature travels under as a gts1
// value: gts1 carries Gemini signatures only, so "" for a block another
// family signed, and without a binding or a signature.
func gts1Binding(b *Block) string {
	if b.Signature == "" || b.SignedBy.Family != PlatformGemini {
		return ""
	}
	return b.SignedBy.Binding
}

// thinkingSignature is the gts1 thinking signature of a block's Gemini
// signature, "" without a binding or a signature that has no gts1 form.
func (w *anthropicWriter) thinkingSignature(b *Block) string {
	by := gts1Binding(b)
	if by == "" {
		return ""
	}
	return gts1.EncodeThinkingSignature(by, b.Signature)
}

// toolID is the tool_use id of a call: its id with its Gemini signature
// appended under the binding (gts1), else as it is (no binding, no
// signature, or an id that would grow past gts1.MaxToolIDBytes).
func (w *anthropicWriter) toolID(b *Block) string {
	by := gts1Binding(b)
	if by == "" {
		return b.ToolID
	}
	id, _ := gts1.EncodeToolID(b.ToolID, by, b.Signature)
	return id
}

// keepsState implements stateKeeper: a signature carried as gts1 is no
// reasoning loss. A text block's goes in an empty thinking block after it
// (signatureCarrier).
func (w *anthropicWriter) keepsState(b *Block) bool {
	switch b.Kind {
	case BlockToolCall:
		return w.toolID(b) != b.ToolID
	case BlockReasoning, BlockText:
		return w.thinkingSignature(b) != ""
	}
	return false
}

// signatureCarrier is the empty thinking block that carries a text block's
// signature, nil when there is none to carry. The request side puts it back
// on the text before it.
func (w *anthropicWriter) signatureCarrier(b *Block) jmap {
	if b.Kind != BlockText {
		return nil
	}
	if sig := w.thinkingSignature(b); sig != "" {
		return jmap{"type": "thinking", "thinking": "", "signature": sig}
	}
	return nil
}

// contentBlock is the content block of b: empty unless done.
func (w *anthropicWriter) contentBlock(i int, b *Block, done bool) jmap {
	text := ""
	if done {
		text = b.Text
	}
	switch b.Kind {
	case BlockReasoning:
		out := jmap{"type": "thinking", "thinking": text}
		if sig := w.thinkingSignature(b); done && sig != "" {
			out["signature"] = sig
		}
		return out
	case BlockToolCall:
		input := json.RawMessage("{}")
		if done {
			var ok bool
			if input, ok = toolObject(b); !ok {
				w.lost.add(LossTool, w.src(i, b))
			}
		}
		return jmap{"type": "tool_use", "id": w.toolID(b), "name": b.ToolName, "input": input}
	}
	out := jmap{"type": "text", "text": text}
	if done && len(b.Annotations) > 0 {
		cs := make([]any, 0, len(b.Annotations))
		for _, c := range b.Annotations {
			cs = append(cs, anthropicCitation(c, b.Text))
		}
		out["citations"] = cs
	}
	return out
}

func (w *anthropicWriter) json(m *Msg) ([]byte, error) {
	content := []any{}
	for i := range m.Blocks {
		if b := &m.Blocks[i]; anthropicWritten(b) {
			content = append(content, w.contentBlock(i, b, true))
			if c := w.signatureCarrier(b); c != nil {
				content = append(content, c)
			}
		}
	}
	reason, seq := anthropicStop(m.Finish)
	return json.Marshal(jmap{"id": anthropicID(m), "type": "message", "role": "assistant", "model": m.Model,
		"content": content, "stop_reason": reason, "stop_sequence": seq, "usage": anthropicUsage(m.Usage)})
}

func (w *anthropicWriter) start(m *Msg) []Event {
	return []Event{jsonEvent("message_start", jmap{"type": "message_start", "message": jmap{"id": anthropicID(m),
		"type": "message", "role": "assistant", "model": m.Model, "content": []any{}, "stop_reason": nil,
		"stop_sequence": nil, "usage": anthropicUsage(m.Usage)}})}
}

func (w *anthropicWriter) blockStart(i int, b *Block) []Event {
	if !anthropicWritten(b) {
		return nil
	}
	w.idx[i] = w.next
	w.next++
	return []Event{jsonEvent("content_block_start", jmap{"type": "content_block_start", "index": w.idx[i],
		"content_block": w.contentBlock(i, b, false)})}
}

func (w *anthropicWriter) delta(i int, d jmap) []Event {
	return []Event{jsonEvent("content_block_delta", jmap{"type": "content_block_delta", "index": w.idx[i], "delta": d})}
}

func (w *anthropicWriter) content(d Delta, b *Block) []Event {
	switch {
	case !anthropicWritten(b):
		return nil
	case d.Op == DeltaCitation:
		return w.delta(d.Index, jmap{"type": "citations_delta", "citation": anthropicCitation(*d.Cite, b.Text)})
	case d.Op == DeltaArgs && b.ToolKind == ToolCustom:
		return nil // sent whole at the block stop
	case d.Op == DeltaArgs:
		return w.delta(d.Index, jmap{"type": "input_json_delta", "partial_json": d.Text})
	case b.Kind == BlockReasoning:
		return w.delta(d.Index, jmap{"type": "thinking_delta", "thinking": d.Text})
	}
	return w.delta(d.Index, jmap{"type": "text_delta", "text": d.Text})
}

func (w *anthropicWriter) blockStop(i int, b *Block) []Event {
	if !anthropicWritten(b) {
		return nil
	}
	var out []Event
	if sig := w.thinkingSignature(b); b.Kind == BlockReasoning && sig != "" {
		out = w.delta(i, jmap{"type": "signature_delta", "signature": sig})
	}
	if b.Kind == BlockToolCall {
		input, ok := toolObject(b)
		switch {
		case b.ToolKind == ToolCustom:
			out = w.delta(i, jmap{"type": "input_json_delta", "partial_json": string(input)})
		case !ok:
			w.lost.add(LossTool, w.src(i, b))
		}
	}
	out = append(out, jsonEvent("content_block_stop", jmap{"type": "content_block_stop", "index": w.idx[i]}))
	return append(out, w.carrierEvents(b)...)
}

// carrierEvents writes a text block's signatureCarrier as a block of its
// own: start, signature_delta, stop.
func (w *anthropicWriter) carrierEvents(b *Block) []Event {
	c := w.signatureCarrier(b)
	if c == nil {
		return nil
	}
	n := w.next
	w.next++
	return []Event{
		jsonEvent("content_block_start", jmap{"type": "content_block_start", "index": n,
			"content_block": jmap{"type": "thinking", "thinking": ""}}),
		jsonEvent("content_block_delta", jmap{"type": "content_block_delta", "index": n,
			"delta": jmap{"type": "signature_delta", "signature": c["signature"]}}),
		jsonEvent("content_block_stop", jmap{"type": "content_block_stop", "index": n}),
	}
}

func (w *anthropicWriter) finish(m *Msg) []Event {
	reason, seq := anthropicStop(m.Finish)
	return []Event{
		jsonEvent("message_delta", jmap{"type": "message_delta", "delta": jmap{"stop_reason": reason, "stop_sequence": seq},
			"usage": anthropicUsage(m.Usage)}),
		jsonEvent("message_stop", jmap{"type": "message_stop"}),
	}
}

var anthropicErrorTypes = map[string]bool{
	"invalid_request_error": true, "authentication_error": true, "permission_error": true, "not_found_error": true,
	"request_too_large": true, "rate_limit_error": true, "api_error": true, "overloaded_error": true,
}

// anthropicStatusTypes are the Anthropic error types of HTTP statuses.
var anthropicStatusTypes = map[int]string{
	400: "invalid_request_error", 401: "authentication_error", 403: "permission_error", 404: "not_found_error",
	413: "request_too_large", 429: "rate_limit_error", 500: "api_error", 503: "overloaded_error", 529: "overloaded_error",
}

// anthropicCodeTypes are the Anthropic error types of the Google RPC status
// names a Gemini error carries, for an error without an HTTP code.
var anthropicCodeTypes = map[string]string{
	"INVALID_ARGUMENT": "invalid_request_error", "FAILED_PRECONDITION": "invalid_request_error",
	"OUT_OF_RANGE": "invalid_request_error", "UNAUTHENTICATED": "authentication_error",
	"PERMISSION_DENIED": "permission_error", "NOT_FOUND": "not_found_error", "RESOURCE_EXHAUSTED": "rate_limit_error",
	"INTERNAL": "api_error", "UNAVAILABLE": "overloaded_error",
}

// anthropicErrorType is the Anthropic error type of an upstream error: an
// Anthropic type as it is, else by HTTP status, else by RPC status name,
// else api_error.
func anthropicErrorType(e *UpstreamError) string {
	if anthropicErrorTypes[e.Type] {
		return e.Type
	}
	if t, ok := anthropicStatusTypes[e.Status]; ok {
		return t
	}
	if t, ok := anthropicCodeTypes[strings.ToUpper(e.Type)]; ok {
		return t
	}
	return "api_error"
}

// fail writes an error event. A retryable failure before any content block
// is an overload, which Anthropic clients retry; after content it is an
// api_error (the client has part of a reply).
func (w *anthropicWriter) fail(e *UpstreamError) []Event {
	typ := anthropicErrorType(e)
	if e.Retryable {
		typ = "api_error"
		if w.next == 0 {
			typ = "overloaded_error"
		}
	}
	return []Event{jsonEvent("error", jmap{"type": "error", "error": jmap{"type": typ, "message": e.Message}})}
}

// truncated reports a stream that ended before the reply finished (cut
// off, or empty) as a retryable error.
func (w *anthropicWriter) truncated() *UpstreamError {
	return &UpstreamError{Message: "upstream stream ended unexpectedly", Retryable: true}
}
