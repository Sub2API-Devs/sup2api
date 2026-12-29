package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func (e *Engine) executeACPGenerate(
	ctx context.Context,
	in GenerateInput,
	prepared map[string]any,
	settings HubSettings,
) (*GenerateOutput, error) {
	var parts []any
	res, err := e.runACPTurn(ctx, in, prepared, settings, func(added []any) error {
		parts = appendACPParts(parts, added)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		parts = []any{textPart("", false)}
	}
	var outText strings.Builder
	appendAnswerText(&outText, parts)
	modelVersion := cmp.Or(res.ModelVersion, in.Model)
	body, mErr := json.Marshal(buildACPGeminiResponse(res, modelVersion, parts))
	if mErr != nil {
		return nil, mErr
	}
	return &GenerateOutput{
		Body: body,
		Summary: GenerateSummary{
			ModelVersion: modelVersion,
			OutputText:   strings.TrimSpace(outText.String()),
			InputTokens:  res.Usage.PromptTokens,
			OutputTokens: res.Usage.CandidatesTokens,
		},
		Transport: transportACP,
	}, nil
}

// appendACPParts joins the pieces of one text: a complete answer has no reason to show how agy cut it.
func appendACPParts(parts, added []any) []any {
	for _, part := range added {
		pm := part.(map[string]any)
		text, isText := pm["text"].(string)
		if last := len(parts) - 1; isText && last >= 0 {
			prev := parts[last].(map[string]any)
			if prevText, ok := prev["text"].(string); ok && prev["thought"] == pm["thought"] {
				prev["text"] = prevText + text
				continue
			}
		}
		parts = append(parts, pm)
	}
	return parts
}

func (e *Engine) executeACPStream(
	ctx context.Context,
	in GenerateInput,
	prepared map[string]any,
	settings HubSettings,
	writeEvent func([]byte) error,
) error {
	send := func(frame map[string]any) error {
		raw, err := json.Marshal(frame)
		if err != nil {
			return err
		}
		if err := writeEvent(raw); err != nil {
			return &clientWriteError{err: err}
		}
		return nil
	}
	res, err := e.runACPTurn(ctx, in, prepared, settings, func(added []any) error {
		return send(map[string]any{
			"modelVersion": in.Model,
			"candidates": []any{map[string]any{
				"index":   0,
				"content": map[string]any{"role": "model", "parts": added},
			}},
		})
	})
	if err != nil {
		return err
	}
	return send(buildACPGeminiResponse(res, cmp.Or(res.ModelVersion, in.Model), nil))
}

// runACPTurn runs one turn, passes its sanitized parts to emit, and records the outcome.
func (e *Engine) runACPTurn(
	ctx context.Context,
	in GenerateInput,
	prepared map[string]any,
	settings HubSettings,
	emit func(parts []any) error,
) (*acp.TurnResult, error) {
	acc := in.Account
	san := newPartSanitizer(e.accountsDir())
	started := false
	pass := func(parts []any) error {
		parts = withoutEmptyText(parts)
		if len(parts) == 0 {
			return nil
		}
		return emit(parts)
	}
	var res *acp.TurnResult
	err := e.withACPRecovery(ctx, &acc, func(tokens acp.TokenSync) error {
		turn := acp.TurnInput{
			AccountID:    acc.ID,
			AgyBin:       settings.AgyBin,
			ProxyURL:     acc.ProxyURL,
			RequireProxy: settings.RequireProxy,
			Timezone:     e.resolveAccountTimezone(acc),
			Model:        in.Model,
			Request:      prepared,
			Tokens:       tokens,
			CredVersion:  acc.Generation,
		}
		var err error
		res, err = e.acpPool.ExecuteTurn(ctx, turn, func(chunk acp.TurnChunk) error {
			started = true
			return pass(sanitizeACPChunk(san, chunk))
		})
		if err != nil && started {
			return &startedTurnError{err: err}
		}
		return err
	})
	if err == nil {
		e.persistACPRotatedTokens(ctx, acc, res.RotatedRefresh, res.DiscoveredEmail)
		err = pass(san.flush(nil))
	}
	if err != nil {
		return nil, e.handleACPFailure(ctx, acc, cmp.Or(in.UpstreamModel, in.Model), err, !in.IsProbe)
	}
	e.recordSuccess(ctx, in)
	return res, nil
}

// startedTurnError marks a turn that failed after its first output: it cannot be run again.
type startedTurnError struct{ err error }

func (e *startedTurnError) Error() string { return e.err.Error() }
func (e *startedTurnError) Unwrap() error { return e.err }

// withACPRecovery runs call with the account's tokens. When Google answers 401 for the access token alone, the tokens
// are refreshed once, the worker is dropped so that agy reads the new ones, and call runs again. acc is updated.
func (e *Engine) withACPRecovery(ctx context.Context, acc *AccountRecord, call func(acp.TokenSync) error) error {
	err := call(tokenSync(acc.Tokens, false))
	var ae *acp.ACPError
	var started *startedTurnError
	if !errors.As(err, &ae) || errors.As(err, &started) || ae.Status != http.StatusUnauthorized || ae.AuthRevoked || acc.ID <= 0 {
		return err
	}
	e.persistFailedTurnTokens(ctx, *acc, ae) // the refresh below reads the token from the database
	next, err := e.recoverTokens(ctx, *acc, acc.Tokens.AccessToken)
	if err != nil {
		return err
	}
	acc.Tokens.AccessToken, acc.Tokens.RefreshToken, acc.Tokens.ExpiresAt = next.AccessToken, next.RefreshToken, next.ExpiresAt
	if e.acpPool != nil {
		e.acpPool.RemoveAccount(acc.ID, false)
	}
	return call(tokenSync(acc.Tokens, true))
}

func tokenSync(t AccountTokens, force bool) acp.TokenSync {
	return acp.TokenSync{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, ExpiresAt: t.ExpiresAt, ForceWrite: force}
}

func sanitizeACPChunk(san *partSanitizer, chunk acp.TurnChunk) []any {
	var parts []any
	if chunk.Text != "" {
		parts = san.add(parts, textPart(chunk.Text, chunk.Thought))
	}
	for i, c := range chunk.ToolCalls {
		part := map[string]any{"functionCall": map[string]any{"id": c.ID, "name": c.Name, "args": c.Arguments}}
		if i == 0 {
			part["thoughtSignature"] = cmp.Or(chunk.ThoughtSignature, DummyThoughtSignature)
		}
		parts = san.add(parts, part)
	}
	return parts
}

func withoutEmptyText(parts []any) []any {
	kept := parts[:0]
	for _, p := range parts {
		if text, isText := p.(map[string]any)["text"].(string); !isText || text != "" {
			kept = append(kept, p)
		}
	}
	return kept
}

func buildACPGeminiResponse(res *acp.TurnResult, modelVer string, parts []any) map[string]any {
	if parts == nil {
		parts = []any{}
	}
	totalTok := res.Usage.PromptTokens + res.Usage.CandidatesTokens + res.Usage.ThoughtsTokens
	um := map[string]any{
		"promptTokenCount":     res.Usage.PromptTokens,
		"candidatesTokenCount": res.Usage.CandidatesTokens,
		"thoughtsTokenCount":   res.Usage.ThoughtsTokens,
		"totalTokenCount":      totalTok,
		"promptTokensDetails":  []map[string]any{{"modality": "TEXT", "tokenCount": res.Usage.PromptTokens}},
	}
	if res.Usage.CachedTokens > 0 {
		um["cachedContentTokenCount"] = res.Usage.CachedTokens
	}
	return map[string]any{
		"responseId":   res.ResponseID,
		"modelVersion": modelVer,
		"candidates": []any{map[string]any{
			"index":        0,
			"finishReason": cmp.Or(res.FinishReason, "STOP"),
			"content":      map[string]any{"role": "model", "parts": parts},
		}},
		"usageMetadata": um,
	}
}

// persistACPRotatedTokens stores the refresh token agy rotated itself, and the email it found for an account without.
// The former token may be invalid from then on, so the write does not depend on the caller still being there.
func (e *Engine) persistACPRotatedTokens(ctx context.Context, acc AccountRecord, rotatedRT, email string) {
	rotatedRT, email = strings.TrimSpace(rotatedRT), strings.TrimSpace(email)
	if rotatedRT == strings.TrimSpace(acc.Tokens.RefreshToken) {
		rotatedRT = ""
	}
	if strings.TrimSpace(acc.Email) != "" {
		email = ""
	}
	if rotatedRT == "" && email == "" {
		return
	}
	e.persist(ctx, acc, "rotated token", func(ctx context.Context) error {
		return e.accounts.SaveRotatedRefreshToken(ctx, acc.ID, acc.Tokens.RefreshToken, rotatedRT, email)
	})
}

// persistFailedTurnTokens keeps what agy rotated before its turn failed, unless Google has revoked the authorization.
func (e *Engine) persistFailedTurnTokens(ctx context.Context, acc AccountRecord, ae *acp.ACPError) {
	if !ae.AuthRevoked {
		e.persistACPRotatedTokens(ctx, acc, ae.RotatedRefresh, ae.DiscoveredEmail)
	}
}

func (e *Engine) handleACPFailure(ctx context.Context, acc AccountRecord, upstreamModel string, err error, recordCall bool) *hubcore.HubError {
	var ae *acp.ACPError
	hasAE := errors.As(err, &ae)
	if hasAE {
		e.persistFailedTurnTokens(ctx, acc, ae)
	}
	if he := abandonedCall(ctx, err); he != nil {
		return he
	}
	if !hasAE {
		return e.handleTransportFailure(ctx, acc, err, recordCall)
	}
	message, explicitReason := cmp.Or(ae.Message, "ACP execution failed"), ae.ReasonCode
	if ae.ContentBlocked {
		message = ae.Message + " (CONTENT_SAFETY)"
		explicitReason = cmp.Or(explicitReason, "CONTENT_SAFETY")
	}
	body, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message}})
	cf := ClassifyFailure(FailureInput{
		Status:           cmp.Or(ae.Status, http.StatusBadGateway),
		Body:             body,
		UpstreamModel:    upstreamModel,
		ProxyUnreachable: ae.ProxyUnreachable,
		ExplicitReason:   explicitReason,
		ExplicitVerify:   ae.VerifyURL,
		ExplicitAppeal:   ae.AppealURL,
		RetryAfterHint:   ae.RetryAfterSec,
	})
	return e.persistClassifiedFailure(ctx, acc, cf, recordCall)
}
