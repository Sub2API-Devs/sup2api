package acp

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"
)

type promptRPCResult struct {
	raw json.RawMessage
	err error
}

type turnStreamState struct {
	toolStream    *ToolStream
	captureTools  bool
	logOffset     int64
	held          []string
	heldLen       int
	released      bool
	accText       string
	toolClosed    bool
	trailingChars int
	cancelledTool bool
	outChars      int
	thoughtChars  int
}

func runSessionPrompt(
	ctx context.Context,
	w *worker,
	sid, modelVer string,
	prepared PreparedPrompt,
	logOffset int64,
	onChunk func(TurnChunk) error,
) (*TurnResult, error) {
	tc := w.registerTurn(sid)
	defer w.unregisterTurn(sid)

	rpcCh := make(chan promptRPCResult, 1)
	go func() {
		res, err := w.call(ctx, "session/prompt", map[string]any{"sessionId": sid, "prompt": prepared.Blocks})
		rpcCh <- promptRPCResult{raw: res, err: err}
	}()

	st := &turnStreamState{
		toolStream:   NewToolStream(prepared.CaptureTools),
		captureTools: prepared.CaptureTools,
		logOffset:    logOffset,
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	var finalRPC promptRPCResult
	loopDone := false
	for !loopDone {
		select {
		case item := <-tc.ch:
			stopNow, err := handleStreamItem(w, sid, st, item, onChunk)
			if err != nil {
				w.notify("session/cancel", map[string]any{"sessionId": sid})
				return nil, err
			}
			loopDone = stopNow
		case finalRPC = <-rpcCh:
			if err := drainTurnItems(w, sid, tc, st, onChunk); err != nil {
				return nil, err
			}
			loopDone = true
		case <-ticker.C:
			if logErr := checkPendingLogAbort(w, sid, st, logOffset); logErr != nil {
				return nil, logErr
			}
		case <-ctx.Done():
			w.notify("session/cancel", map[string]any{"sessionId": sid})
			return nil, ctx.Err()
		}
	}
	return finalizePromptTurn(w, sid, modelVer, prepared, logOffset, st, finalRPC, onChunk)
}

func checkPendingLogAbort(w *worker, sid string, st *turnStreamState, logOffset int64) error {
	if st.released || st.thoughtChars > 0 || w.activeTurnCount() != 1 {
		return nil
	}
	logErr := InspectLogDelta(w.home.HomeDir, logOffset)
	if logErr != nil {
		w.notify("session/cancel", map[string]any{"sessionId": sid})
		return logErr
	}
	return nil
}

func drainTurnItems(w *worker, sid string, tc *turnChannel, st *turnStreamState, onChunk func(TurnChunk) error) error {
	for {
		select {
		case item := <-tc.ch:
			_, err := handleStreamItem(w, sid, st, item, onChunk)
			if err != nil {
				return err
			}
		default:
			return nil
		}
	}
}

func handleStreamItem(w *worker, sid string, st *turnStreamState, item streamItem, onChunk func(TurnChunk) error) (bool, error) {
	if item.kind == "runaway" {
		w.notify("session/cancel", map[string]any{"sessionId": sid})
		return true, &ACPError{Status: 502, Message: "ACP native tool runaway loop aborted"}
	}
	if item.kind == "thought" {
		st.thoughtChars += len(item.text)
		return false, emitChunk(onChunk, TurnChunk{Thought: true, Text: item.text})
	}
	if st.toolClosed {
		st.trailingChars += len(strings.TrimSpace(item.text))
		if st.trailingChars > trailingToolCancelChar {
			st.cancelledTool = true
			w.notify("session/cancel", map[string]any{"sessionId": sid})
			return true, nil
		}
		return false, nil
	}
	if st.captureTools {
		prevLen := len(st.accText)
		st.accText += item.text
		if endIdx := HasClosedToolBlock(st.accText); endIdx > 0 {
			cut := max(0, endIdx-prevLen)
			keep, extra := item.text[:cut], strings.TrimSpace(item.text[cut:])
			if err := flushAndFeedText(st, keep, onChunk); err != nil {
				return false, err
			}
			st.toolClosed = true
			st.trailingChars += len(extra)
			if st.trailingChars > trailingToolCancelChar {
				st.cancelledTool = true
				w.notify("session/cancel", map[string]any{"sessionId": sid})
				return true, nil
			}
			return false, nil
		}
	}
	if st.released {
		return false, feedTextToDownstream(st, item.text, onChunk)
	}
	st.held = append(st.held, item.text)
	st.heldLen += len(item.text)
	joined := strings.Join(st.held, "")
	canned := CouldBeCanned(joined)
	if st.heldLen >= 400 || canned {
		if softErr := DetectSoftError(joined, w.home.HomeDir, st.logOffset); softErr != nil {
			return false, softErr
		}
	}
	if st.heldLen >= 400 || !canned {
		return false, flushHeldText(st, onChunk)
	}
	return false, nil
}

func flushAndFeedText(st *turnStreamState, keep string, onChunk func(TurnChunk) error) error {
	if !st.released {
		if keep != "" {
			st.held = append(st.held, keep)
		}
		return flushHeldText(st, onChunk)
	}
	return feedTextToDownstream(st, keep, onChunk)
}

func flushHeldText(st *turnStreamState, onChunk func(TurnChunk) error) error {
	st.released = true
	for _, chunk := range st.held {
		if err := feedTextToDownstream(st, chunk, onChunk); err != nil {
			return err
		}
	}
	st.held = nil
	return nil
}

func feedTextToDownstream(st *turnStreamState, text string, onChunk func(TurnChunk) error) error {
	if text == "" {
		return nil
	}
	st.outChars += len(text)
	safe := st.toolStream.Feed(text)
	if safe == "" {
		return nil
	}
	return emitChunk(onChunk, TurnChunk{Text: safe})
}

func emitChunk(onChunk func(TurnChunk) error, chunk TurnChunk) error {
	if onChunk == nil {
		return nil
	}
	return onChunk(chunk)
}

func finalizePromptTurn(
	w *worker,
	sid, modelVer string,
	prepared PreparedPrompt,
	logOffset int64,
	st *turnStreamState,
	finalRPC promptRPCResult,
	onChunk func(TurnChunk) error,
) (*TurnResult, error) {
	if finalRPC.err != nil && !st.cancelledTool {
		if logErr := InspectLogDelta(w.home.HomeDir, logOffset); logErr != nil {
			return nil, logErr
		}
		return nil, asACPError(finalRPC.err, w.home.HomeDir, logOffset, "")
	}
	if !st.released && len(st.held) > 0 {
		joined := strings.Join(st.held, "") + "\n"
		if softErr := DetectSoftError(joined, w.home.HomeDir, logOffset); softErr != nil {
			return nil, softErr
		}
		if err := flushHeldText(st, onChunk); err != nil {
			return nil, err
		}
	}

	var rpcPayload struct {
		StopReason string `json:"stopReason"`
		Usage      struct {
			InputTokens      int `json:"inputTokens"`
			OutputTokens     int `json:"outputTokens"`
			ThoughtTokens    int `json:"thoughtTokens"`
			CachedReadTokens int `json:"cachedReadTokens"`
		} `json:"usage"`
	}
	if len(finalRPC.raw) > 0 {
		_ = json.Unmarshal(finalRPC.raw, &rpcPayload)
	}
	if rpcPayload.StopReason == "refusal" {
		if logErr := InspectLogDelta(w.home.HomeDir, logOffset); logErr != nil {
			return nil, logErr
		}
		return nil, &ACPError{Status: 400, Message: "Model refused the prompt", ContentBlocked: true}
	}

	tailText, calls, incomplete := st.toolStream.Finish()
	if tailText != "" {
		if err := emitChunk(onChunk, TurnChunk{Text: tailText}); err != nil {
			return nil, err
		}
	}
	sig, respID := ReadTurnSignatureFromAccountDir(w.home.HomeDir, sid)
	if len(calls) > 0 {
		if err := emitChunk(onChunk, TurnChunk{ToolCalls: calls, ThoughtSignature: sig}); err != nil {
			return nil, err
		}
	}

	finishReason := "STOP"
	if (rpcPayload.StopReason == "max_tokens" || incomplete) && len(calls) == 0 {
		finishReason = "MAX_TOKENS"
	}
	promptTok := max(prepared.EstPromptTokens, rpcPayload.Usage.InputTokens)
	candTok := rpcPayload.Usage.OutputTokens
	if candTok > rpcPayload.Usage.ThoughtTokens && rpcPayload.Usage.ThoughtTokens > 0 {
		candTok -= rpcPayload.Usage.ThoughtTokens
	}
	if candTok <= 0 && (st.outChars > 0 || len(calls) > 0) {
		candTok = max(1, (st.outChars+3)/4)
	}
	thoughtsTok := rpcPayload.Usage.ThoughtTokens
	if thoughtsTok <= 0 && st.thoughtChars > 0 {
		thoughtsTok = max(1, (st.thoughtChars+3)/4)
	}

	return &TurnResult{
		ResponseID:       cmp.Or(respID, newRandomResponseID()),
		ModelVersion:     modelVer,
		FinishReason:     finishReason,
		ThoughtSignature: sig,
		Usage: UsageStats{
			PromptTokens:     promptTok,
			CandidatesTokens: candTok,
			ThoughtsTokens:   thoughtsTok,
			CachedTokens:     max(0, rpcPayload.Usage.CachedReadTokens),
		},
	}, nil
}
