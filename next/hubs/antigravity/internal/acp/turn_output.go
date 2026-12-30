package acp

import (
	"cmp"
	"strings"
	"time"
)

// trailingToolCancelBytes is how much text after the closed tool calls is tolerated before the model is stopped.
const trailingToolCancelBytes = 120

// turnOutput turns agy's stream into the chunks the client gets.
type turnOutput struct {
	onChunk func(TurnChunk) error
	scope   logScope
	aliases toolAliases
	tools   *ToolStream
	capture bool // the client declared tools

	held     strings.Builder // the start of the answer, until it cannot be an error banner anymore
	released bool
	raw      strings.Builder // everything the model wrote, to find the end of its tool calls
	closedAt time.Time       // when the tool calls were complete
	trailing int

	visible      bool // the client got something other than thoughts and white space
	textBytes    int
	thoughtBytes int
}

func newTurnOutput(prepared PreparedPrompt, scope logScope, onChunk func(TurnChunk) error) *turnOutput {
	if onChunk == nil {
		onChunk = func(TurnChunk) error { return nil }
	}
	return &turnOutput{
		onChunk: onChunk,
		scope:   scope,
		aliases: prepared.aliases,
		tools:   NewToolStream(prepared.CaptureTools),
		capture: prepared.CaptureTools,
	}
}

// restart prepares for a second answer after an empty one.
func (o *turnOutput) restart() {
	o.held.Reset()
	o.raw.Reset()
	o.released = false
	o.tools = NewToolStream(o.capture)
}

func (o *turnOutput) started() bool { return o.released || o.thoughtBytes > 0 }

// empty reports whether the model has produced neither text nor any part of a tool call.
func (o *turnOutput) empty() bool {
	return !o.visible && strings.TrimSpace(o.held.String()) == "" && !o.tools.pending()
}

func (o *turnOutput) toolsClosedFor() time.Duration {
	if o.closedAt.IsZero() {
		return 0
	}
	return time.Since(o.closedAt)
}

// handle processes one item; stop means the answer is complete although agy has not ended the call.
func (o *turnOutput) handle(item streamItem) (stop bool, err error) {
	switch item.kind {
	case streamRunaway:
		return false, errRunaway()
	case streamThought:
		o.thoughtBytes += len(item.text)
		return false, o.onChunk(TurnChunk{Thought: true, Text: item.text})
	}
	if !o.closedAt.IsZero() {
		return o.ignoreTrailing(item.text), nil
	}
	if !o.capture {
		return false, o.text(item.text)
	}
	before := o.raw.Len()
	o.raw.WriteString(item.text)
	end := o.toolCallsEnd(before)
	if end < 0 {
		return false, o.text(item.text)
	}
	cut := max(0, end-before)
	if err := o.release(item.text[:cut]); err != nil {
		return false, err
	}
	o.closedAt = time.Now()
	return o.ignoreTrailing(item.text[cut:]), nil
}

// toolCallsEnd searches the raw answer only when the part after before can have completed a closing tag.
func (o *turnOutput) toolCallsEnd(before int) int {
	all := o.raw.String()
	tail := all[max(0, before-len(altClose)):]
	if !strings.Contains(tail, tagClose) && !strings.Contains(tail, altClose) {
		return -1
	}
	return HasClosedToolBlock(all)
}

func (o *turnOutput) ignoreTrailing(text string) bool {
	o.trailing += len(strings.TrimSpace(text))
	return o.trailing > trailingToolCancelBytes
}

// text passes model text on, holding back its start while that may be an error banner.
func (o *turnOutput) text(text string) error {
	if o.released {
		return o.emitText(text)
	}
	o.held.WriteString(text)
	head := o.held.String()
	canned := CouldBeCanned(head)
	if canned {
		if soft := detectSoftError(head, o.scope); soft != nil {
			return soft
		}
	}
	if canned && len(head) < softErrorHead {
		return nil
	}
	return o.release("")
}

// release sends the held back start of the answer, followed by more.
func (o *turnOutput) release(more string) error {
	head := o.held.String()
	o.held.Reset()
	o.released = true
	return o.emitText(head + more)
}

func (o *turnOutput) emitText(text string) error {
	o.textBytes += len(text)
	return o.send(o.tools.Feed(text))
}

func (o *turnOutput) send(text string) error {
	if text == "" {
		return nil
	}
	o.visible = o.visible || strings.TrimSpace(text) != ""
	return o.onChunk(TurnChunk{Text: text})
}

// finish checks what the model produced as a whole, sends the rest and builds the result.
func (r *turnRun) finish(reply promptReply, afterStep int) (*TurnResult, error) {
	o := r.out
	if head := o.held.String(); head != "" {
		if soft := detectSoftError(head, r.scope); soft != nil {
			return nil, soft
		}
		if err := o.release(""); err != nil {
			return nil, err
		}
	}
	if reply.StopReason == "refusal" {
		return nil, r.refusal()
	}
	tail, calls, incomplete := o.tools.Finish()
	if err := o.send(tail); err != nil {
		return nil, err
	}
	if len(calls) == 0 && (incomplete || !o.visible) {
		if found := r.scope.failure(); found != nil {
			return nil, found
		}
		msg := "Upstream returned an empty answer / 上游返回了空回答"
		if incomplete {
			msg = "Upstream ended the answer inside a tool call / 上游在工具调用中途中断"
		}
		return nil, &ACPError{Status: 502, Message: msg}
	}

	sig, respID := readTurnSignature(r.w.home.HomeDir, r.sess.id, afterStep)
	if len(calls) > 0 {
		if err := o.onChunk(TurnChunk{ToolCalls: o.aliases.restore(calls), ThoughtSignature: sig}); err != nil {
			return nil, err
		}
	}
	finishReason := "STOP"
	if reply.StopReason == "max_tokens" && len(calls) == 0 {
		finishReason = "MAX_TOKENS"
	}
	return &TurnResult{
		ResponseID:       cmp.Or(respID, newRandomResponseID()),
		ModelVersion:     r.sess.model,
		FinishReason:     finishReason,
		ThoughtSignature: sig,
		Usage:            o.usage(reply, r.prepared.EstPromptTokens),
	}, nil
}

// usage prefers agy's counters and estimates only what it did not report. Its input counter leaves out cached tokens
// and its output counter includes thoughts.
func (o *turnOutput) usage(reply promptReply, estimatedPrompt int) UsageStats {
	u := reply.Usage
	out := UsageStats{
		PromptTokens:     estimatedPrompt,
		CandidatesTokens: u.OutputTokens,
		ThoughtsTokens:   u.ThoughtTokens,
		CachedTokens:     max(0, u.CachedReadTokens),
	}
	if u.InputTokens > 0 {
		out.PromptTokens = u.InputTokens + out.CachedTokens
	}
	if u.ThoughtTokens > 0 && u.OutputTokens > u.ThoughtTokens {
		out.CandidatesTokens -= u.ThoughtTokens
	}
	if out.CandidatesTokens <= 0 && o.textBytes > 0 {
		out.CandidatesTokens = estimateTokens(o.textBytes)
	}
	if out.ThoughtsTokens <= 0 && o.thoughtBytes > 0 {
		out.ThoughtsTokens = estimateTokens(o.thoughtBytes)
	}
	return out
}

func estimateTokens(bytes int) int { return max(1, (bytes+3)/4) }
