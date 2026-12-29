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
	var outTexts []string
	san := &StreamTextSanitizer{}

	res, err := e.acpPool.ExecuteTurn(ctx, e.buildACPTurnInput(in.Account, in.Model, prepared, settings), func(chunk acp.TurnChunk) error {
		if chunk.Thought && chunk.Text != "" {
			parts = append(parts, map[string]any{"thought": true, "text": chunk.Text})
			return nil
		}
		if chunk.Text != "" {
			if safe := san.Feed(chunk.Text); safe != "" {
				parts = append(parts, map[string]any{"text": safe})
				outTexts = append(outTexts, safe)
			}
		}
		parts = appendACPToolCallParts(parts, chunk.ToolCalls, chunk.ThoughtSignature)
		return nil
	})
	if err != nil {
		return nil, e.handleACPFailure(ctx, in.Account, cmp.Or(in.UpstreamModel, in.Model), err, !in.IsProbe)
	}
	if tail := san.Flush(); tail != "" {
		parts = append(parts, map[string]any{"text": tail})
		outTexts = append(outTexts, tail)
	}
	if len(parts) == 0 {
		parts = []any{map[string]any{"text": ""}}
	}
	e.persistACPRotatedTokens(ctx, in.Account, res)
	if !in.IsProbe {
		_ = e.accounts.ClearIssuesAndActivate(ctx, in.Account.ID, nil, true)
	}

	respObj := buildACPGeminiResponse(res, cmp.Or(res.ModelVersion, in.Model), parts, true)
	bodyBytes, mErr := json.Marshal(respObj)
	if mErr != nil {
		return nil, mErr
	}
	return &GenerateOutput{
		Body: bodyBytes,
		Summary: GenerateSummary{
			ModelVersion: cmp.Or(res.ModelVersion, in.Model),
			OutputText:   strings.TrimSpace(strings.Join(outTexts, "")),
			InputTokens:  res.Usage.PromptTokens,
			OutputTokens: res.Usage.CandidatesTokens,
		},
		Transport: "acp",
	}, nil
}

func (e *Engine) executeACPStream(
	ctx context.Context,
	in GenerateInput,
	prepared map[string]any,
	settings HubSettings,
	writeEvent func([]byte) error,
) error {
	san := &StreamTextSanitizer{}
	res, err := e.acpPool.ExecuteTurn(ctx, e.buildACPTurnInput(in.Account, in.Model, prepared, settings), func(chunk acp.TurnChunk) error {
		var chunkParts []any
		if chunk.Thought && chunk.Text != "" {
			chunkParts = append(chunkParts, map[string]any{"thought": true, "text": chunk.Text})
		} else if chunk.Text != "" {
			if safe := san.Feed(chunk.Text); safe != "" {
				chunkParts = append(chunkParts, map[string]any{"text": safe})
			}
		}
		chunkParts = appendACPToolCallParts(chunkParts, chunk.ToolCalls, chunk.ThoughtSignature)
		if len(chunkParts) == 0 {
			return nil
		}
		frame, _ := json.Marshal(map[string]any{
			"modelVersion": in.Model,
			"candidates": []any{map[string]any{
				"index":   0,
				"content": map[string]any{"role": "model", "parts": chunkParts},
			}},
		})
		return writeEvent(frame)
	})
	if err != nil {
		return e.handleACPFailure(ctx, in.Account, cmp.Or(in.UpstreamModel, in.Model), err, !in.IsProbe)
	}
	var finalParts []any
	if tail := san.Flush(); tail != "" {
		finalParts = append(finalParts, map[string]any{"text": tail})
	}
	e.persistACPRotatedTokens(ctx, in.Account, res)
	if !in.IsProbe {
		_ = e.accounts.ClearIssuesAndActivate(ctx, in.Account.ID, nil, true)
	}
	finalFrame, _ := json.Marshal(buildACPGeminiResponse(res, cmp.Or(res.ModelVersion, in.Model), finalParts, true))
	return writeEvent(finalFrame)
}

func (e *Engine) buildACPTurnInput(acc AccountRecord, model string, prepared map[string]any, settings HubSettings) acp.TurnInput {
	return acp.TurnInput{
		AccountID: acc.ID,
		AgyBin:    settings.AgyBin,
		ProxyURL:  acc.ProxyURL,
		Timezone:  e.resolveAccountTimezone(acc),
		Model:     model,
		Request:   prepared,
		Tokens: acp.TokenSync{
			AccessToken:  acc.Tokens.AccessToken,
			RefreshToken: acc.Tokens.RefreshToken,
			ExpiresAt:    acc.Tokens.ExpiresAt,
		},
	}
}

func appendACPToolCallParts(dst []any, calls []acp.ToolCall, sig string) []any {
	for i, c := range calls {
		fc := map[string]any{"id": c.ID, "name": c.Name, "args": c.Arguments}
		part := map[string]any{"functionCall": fc}
		if i == 0 {
			part["thoughtSignature"] = cmp.Or(sig, DummyThoughtSignature)
		}
		dst = append(dst, part)
	}
	return dst
}

func buildACPGeminiResponse(res *acp.TurnResult, modelVer string, parts []any, final bool) map[string]any {
	if parts == nil {
		parts = []any{}
	}
	cand := map[string]any{
		"index":   0,
		"content": map[string]any{"role": "model", "parts": parts},
	}
	if final {
		cand["finishReason"] = cmp.Or(res.FinishReason, "STOP")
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
		"responseId":    res.ResponseID,
		"modelVersion":  modelVer,
		"candidates":    []any{cand},
		"usageMetadata": um,
	}
}

func (e *Engine) persistACPRotatedTokens(ctx context.Context, acc AccountRecord, res *acp.TurnResult) {
	if res == nil {
		return
	}
	rotRT := strings.TrimSpace(res.RotatedRefresh)
	if rotRT == strings.TrimSpace(acc.Tokens.RefreshToken) {
		rotRT = ""
	}
	needEmail := strings.TrimSpace(res.DiscoveredEmail) != "" && strings.TrimSpace(acc.Email) == ""
	if rotRT == "" && !needEmail {
		return
	}
	_ = e.accounts.SaveRotatedRefreshToken(ctx, acc.ID, rotRT, res.DiscoveredEmail)
}

func (e *Engine) handleACPFailure(ctx context.Context, acc AccountRecord, upstreamModel string, err error, recordCall bool) *hubcore.HubError {
	if isContextDone(ctx, err) {
		return &hubcore.HubError{HTTPStatus: 499, Type: hubcore.TypeInvalidRequest, Code: hubcore.CodeInvalidRequest, Message: "Client canceled request"}
	}
	var ae *acp.ACPError
	if !errors.As(err, &ae) {
		return e.handleTransportFailure(ctx, acc, err, recordCall)
	}
	explicitReason := ae.ReasonCode
	if ae.ContentBlocked && explicitReason == "" {
		explicitReason = "CONTENT_SAFETY"
	}
	bodyPayload, _ := json.Marshal(map[string]any{
		"error": map[string]any{"message": cmp.Or(ae.Message, "ACP execution failed")},
	})
	if ae.ContentBlocked {
		bodyPayload = []byte(`{"error":{"message":"` + strings.ReplaceAll(ae.Message, `"`, `'`) + ` (CONTENT_SAFETY)"}}`)
	}
	cf := ClassifyFailure(FailureInput{
		Status:           cmp.Or(ae.Status, http.StatusBadGateway),
		Body:             bodyPayload,
		UpstreamModel:    upstreamModel,
		ProxyUnreachable: ae.ProxyUnreachable,
		ExplicitReason:   explicitReason,
		ExplicitVerify:   ae.VerifyURL,
		RetryAfterHint:   ae.RetryAfterSec,
	})
	return e.persistClassifiedFailure(ctx, acc, cf, recordCall)
}
