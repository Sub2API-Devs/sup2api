package acp

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	turnTick = 200 * time.Millisecond
	// toolCloseGrace is how long a turn waits for agy's usage report after the model closed its tool calls.
	toolCloseGrace = 12 * time.Second
	// A context part counts as taken in once the model starts to react to it; the rest of that reaction is cut off.
	ingestThoughtRunes = 32
	ingestTextRunes    = 48

	continuePrompt = "Your previous turn ended with no visible answer. Please continue and provide your complete answer directly."
)

// turnRun drives one client request over an open session. It may take several session/prompt exchanges: one per part
// of a long input, the answer itself, and at most one reminder when the model only thought.
type turnRun struct {
	w        *worker
	sess     acpSession
	prepared PreparedPrompt
	idle     time.Duration
	scope    logScope
	out      *turnOutput
}

type promptReply struct {
	StopReason string `json:"stopReason"`
	Usage      struct {
		InputTokens      int `json:"inputTokens"`
		OutputTokens     int `json:"outputTokens"`
		ThoughtTokens    int `json:"thoughtTokens"`
		CachedReadTokens int `json:"cachedReadTokens"`
	} `json:"usage"`

	err error // agy ended the call with an error
}

type rpcOutcome struct {
	raw json.RawMessage
	err error
}

// exchange is one running session/prompt call.
type exchange struct {
	run    *turnRun
	queue  *turnChannel
	reply  chan rpcOutcome
	handle func(streamItem) (stop bool, err error)
	// tick runs regularly while nothing arrives; stop ends the exchange successfully.
	tick func() (stop bool, err error)
	seen time.Time // when an item was last handled
}

func newTurnRun(w *worker, sess acpSession, prepared PreparedPrompt, idle time.Duration, onChunk func(TurnChunk) error) *turnRun {
	scope := w.logScope(sess.id)
	return &turnRun{
		w: w, sess: sess, prepared: prepared, idle: idle, scope: scope,
		out: newTurnOutput(prepared, scope, onChunk),
	}
}

func (r *turnRun) execute(ctx context.Context) (*TurnResult, error) {
	parts := splitPromptBlocks(r.prepared.Blocks)
	last := len(parts) - 1
	for _, part := range parts[:last] {
		if err := r.ingest(ctx, part); err != nil {
			return nil, err
		}
	}
	firstStep := -1
	if last > 0 {
		firstStep = lastConversationStep(r.w.home.HomeDir, r.sess.id)
	}
	reply, err := r.answer(ctx, parts[last])
	if err != nil {
		return nil, err
	}
	if r.needsReminder(reply) {
		r.out.restart()
		if reply, err = r.answer(ctx, []PromptBlock{{Type: "text", Text: continuePrompt}}); err != nil {
			return nil, err
		}
	}
	return r.finish(reply, firstStep)
}

// needsReminder reports whether the model ended its turn without anything the client can use. The held back text and
// open tool calls are left to finish.
func (r *turnRun) needsReminder(reply promptReply) bool {
	return reply.StopReason != "refusal" && r.out.empty() && r.scope.failure() == nil
}

// answer runs the exchange whose output goes to the client.
func (r *turnRun) answer(ctx context.Context, blocks []PromptBlock) (promptReply, error) {
	reply, err := r.exchange(ctx, blocks, r.out.handle, func() (bool, error) {
		if r.out.toolsClosedFor() >= toolCloseGrace {
			return true, nil
		}
		if r.out.started() {
			return false, nil
		}
		return false, asError(r.scope.failure())
	})
	return reply, cmp.Or(err, reply.err)
}

// ingest feeds one part of a long input. The model's reaction is discarded and cut short.
func (r *turnRun) ingest(ctx context.Context, blocks []PromptBlock) error {
	var text strings.Builder
	thought, canceled := 0, false
	reply, err := r.exchange(ctx, blocks, func(item streamItem) (bool, error) {
		switch item.kind {
		case streamRunaway:
			return false, errRunaway()
		case streamThought:
			thought += utf8.RuneCountInString(item.text)
		case streamText:
			text.WriteString(clipText(item.text, 1024))
		}
		if canceled {
			return false, nil
		}
		reacted := utf8.RuneCountInString(text.String()) >= ingestTextRunes && !CouldBeCanned(text.String())
		if reacted || thought >= ingestThoughtRunes {
			canceled = true
			r.w.notifyCancel(r.sess.id) // the next part has to wait until agy confirms by ending this call
		}
		return false, nil
	}, func() (bool, error) { return false, asError(r.scope.failure()) })
	if err != nil {
		return err
	}
	if reply.err != nil && (!canceled || !r.w.alive.Load()) { // agy may answer a canceled call with an error
		return reply.err
	}
	if soft := detectSoftError(text.String(), r.scope); soft != nil {
		return soft
	}
	if reply.StopReason == "refusal" {
		return r.refusal()
	}
	return nil
}

func (r *turnRun) refusal() error {
	if found := r.scope.failure(); found != nil {
		return found
	}
	return &ACPError{Status: 400, Message: "Model refused the prompt", ContentBlocked: true}
}

func (r *turnRun) exchange(
	ctx context.Context,
	blocks []PromptBlock,
	handle func(streamItem) (bool, error),
	tick func() (bool, error),
) (promptReply, error) {
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	x := &exchange{
		run:    r,
		queue:  r.w.registerTurn(r.sess.id),
		reply:  make(chan rpcOutcome, 1),
		handle: handle,
		tick:   tick,
		seen:   time.Now(),
	}
	defer r.w.unregisterTurn(r.sess.id)
	go func() {
		raw, err := r.w.call(callCtx, r.sess.id, "session/prompt", map[string]any{"sessionId": r.sess.id, "prompt": blocks})
		x.reply <- rpcOutcome{raw: raw, err: err}
	}()

	outcome, finished, err := x.wait(ctx)
	if !finished { // agy is still generating
		r.w.notifyCancel(r.sess.id)
	}
	var reply promptReply
	if len(outcome.raw) > 0 {
		_ = json.Unmarshal(outcome.raw, &reply)
	}
	reply.err = outcome.err
	return reply, err
}

// wait pumps the queue until agy ends the call (finished), the handler has what it needs, or something fails.
func (x *exchange) wait(ctx context.Context) (outcome rpcOutcome, finished bool, err error) {
	ticker := time.NewTicker(turnTick)
	defer ticker.Stop()
	for {
		stop := false
		select {
		case <-x.queue.readyCh:
			stop, err = x.drain(ctx)
		case outcome = <-x.reply:
			// Everything agy sent before its reply is already queued.
			_, err = x.drain(ctx)
			return outcome, true, err
		case <-ticker.C:
			stop, err = x.idleTick()
		case <-ctx.Done():
			err = ctx.Err()
		}
		if stop || err != nil {
			return outcome, false, err
		}
	}
}

func (x *exchange) drain(ctx context.Context) (stop bool, err error) {
	for ctx.Err() == nil {
		item, ok, err := x.queue.pop()
		if err != nil {
			return true, &ACPError{Status: 502, Message: err.Error(), cause: err}
		}
		if !ok {
			return false, nil
		}
		stop, err = x.handle(item)
		x.seen = time.Now()
		if stop || err != nil {
			return true, err
		}
	}
	return true, ctx.Err()
}

func (x *exchange) idleTick() (stop bool, err error) {
	if stop, err = x.tick(); stop || err != nil {
		return stop, err
	}
	last := x.queue.lastActivity()
	if x.seen.After(last) { // a slow client is no silence of agy's
		last = x.seen
	}
	if silent := time.Since(last); silent >= x.run.idle {
		return false, &ACPError{Status: 504, Message: fmt.Sprintf("ACP stream was silent for %d seconds", int(silent.Seconds()))}
	}
	return false, nil
}

func errRunaway() error {
	return &ACPError{Status: 502, Message: "ACP turn aborted: the model called a built-in agent tool"}
}

// asError avoids a non-nil error interface around a nil *ACPError.
func asError(e *ACPError) error {
	if e == nil {
		return nil
	}
	return e
}
