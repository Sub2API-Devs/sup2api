package engine

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// GenerateInput describes one data-plane or probe Gemini generation call.
type GenerateInput struct {
	Account       AccountRecord
	Model         string
	UpstreamModel string
	RawBody       []byte
	IsProbe       bool
}

// GenerateOutput holds the sanitized response payload and summary of a non-streaming generation call.
type GenerateOutput struct {
	Body      []byte
	Summary   GenerateSummary
	Transport string
}

// ExecuteGenerate runs a non-streaming `:generateContent` call through the resolved transport ("utls" or "acp").
// Account observation status NEVER blocks execution; pre-flight family-group / quota gates run only when !in.IsProbe.
func (e *Engine) ExecuteGenerate(ctx context.Context, in GenerateInput) (*GenerateOutput, error) {
	settings := e.Settings()
	if err := e.checkPreFlightGate(ctx, in, settings); err != nil {
		return nil, err
	}
	trName, trErr := e.ResolveTransport(settings)
	if trErr != nil {
		return nil, trErr
	}
	rawReq, jErr := decodeGenerateBody(in.RawBody)
	if jErr != nil {
		return nil, jErr
	}
	prepared := PrepareUpstreamRequest(rawReq, in.Model, settings, trName == "acp")
	if trName == "acp" {
		return e.executeACPGenerate(ctx, in, prepared, settings)
	}
	return e.executeUTLSGenerate(ctx, in, prepared, settings)
}

// ExecuteStreamGenerate runs a streaming `:streamGenerateContent` call, invoking writeEvent with each sanitized JSON frame.
func (e *Engine) ExecuteStreamGenerate(ctx context.Context, in GenerateInput, writeEvent func(jsonFrame []byte) error) (string, error) {
	settings := e.Settings()
	if err := e.checkPreFlightGate(ctx, in, settings); err != nil {
		return "", err
	}
	trName, trErr := e.ResolveTransport(settings)
	if trErr != nil {
		return "", trErr
	}
	rawReq, jErr := decodeGenerateBody(in.RawBody)
	if jErr != nil {
		return trName, jErr
	}
	prepared := PrepareUpstreamRequest(rawReq, in.Model, settings, trName == "acp")
	if trName == "acp" {
		return trName, e.executeACPStream(ctx, in, prepared, settings, writeEvent)
	}
	return trName, e.executeUTLSStream(ctx, in, prepared, settings, writeEvent)
}

func decodeGenerateBody(raw []byte) (map[string]any, *hubcore.HubError) {
	var rawReq map[string]any
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	if err := json.Unmarshal(raw, &rawReq); err != nil {
		return nil, &hubcore.HubError{
			HTTPStatus: http.StatusBadRequest,
			Type:       hubcore.TypeInvalidRequest,
			Code:       hubcore.CodeInvalidRequest,
			Message:    "Invalid JSON request body / 请求体 JSON 格式无效",
		}
	}
	return rawReq, nil
}

func (e *Engine) checkPreFlightGate(ctx context.Context, in GenerateInput, settings HubSettings) *hubcore.HubError {
	if in.IsProbe {
		return nil
	}
	peers, err := e.accounts.ListAccountPeers(ctx)
	if err != nil {
		return nil
	}
	idx := BuildWeeklyQuotaIndex(peers)
	return CheckPreFlightQuotaGate(in.Account, in.Model, cmp.Or(in.UpstreamModel, in.Model), false, settings, idx, time.Now())
}

func (e *Engine) executeUTLSGenerate(ctx context.Context, in GenerateInput, prepared map[string]any, settings HubSettings) (*GenerateOutput, error) {
	project := e.resolveEffectiveProject(in.Account.ProjectID, settings)
	resp, bodyBytes, err := e.sendUTLSGenerateWithSigRetry(ctx, in.Account, project, in.Model, prepared, false)
	if err != nil {
		return nil, e.handleTransportFailure(ctx, in.Account, err, !in.IsProbe)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, e.handleHTTPFailure(ctx, in, resp, bodyBytes, !in.IsProbe)
	}
	sanitized, summary, sErr := SanitizeGenerateResponseJSON(bodyBytes, in.Model)
	if sErr != nil {
		return nil, &hubcore.HubError{
			HTTPStatus: http.StatusBadGateway,
			Type:       hubcore.TypeUpstream,
			Code:       hubcore.CodeUpstreamBadGateway,
			Message:    "Upstream returned malformed JSON / 上游返回了无效的 JSON 响应",
		}
	}
	if !in.IsProbe {
		_ = e.accounts.ClearIssuesAndActivate(ctx, in.Account.ID, nil, true)
	}
	return &GenerateOutput{Body: sanitized, Summary: summary, Transport: "utls"}, nil
}

func (e *Engine) executeUTLSStream(
	ctx context.Context,
	in GenerateInput,
	prepared map[string]any,
	settings HubSettings,
	writeEvent func([]byte) error,
) error {
	project := e.resolveEffectiveProject(in.Account.ProjectID, settings)
	resp, errBytes, err := e.sendUTLSGenerateWithSigRetry(ctx, in.Account, project, in.Model, prepared, true)
	if err != nil {
		return e.handleTransportFailure(ctx, in.Account, err, !in.IsProbe)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return e.handleHTTPFailure(ctx, in, resp, errBytes, !in.IsProbe)
	}
	if err := streamSSEResponse(resp, in.Model, writeEvent); err != nil {
		if ctx.Err() == nil && !in.IsProbe {
			cleanErr := e.Redact(err.Error(), in.Account.ProxyURL, in.Account.Tokens.AccessToken, in.Account.Tokens.RefreshToken)
			_ = e.accounts.RecordCallOutcome(ctx, in.Account.ID, http.StatusBadGateway, cleanErr, false)
		}
		return err
	}
	if !in.IsProbe {
		_ = e.accounts.ClearIssuesAndActivate(ctx, in.Account.ID, nil, true)
	}
	return nil
}

func (e *Engine) sendUTLSGenerateWithSigRetry(
	ctx context.Context,
	acc AccountRecord,
	project, model string,
	prepared map[string]any,
	stream bool,
) (*http.Response, []byte, error) {
	action := "generateContent"
	if stream {
		action = "streamGenerateContent"
	}
	resp, err := e.doV1InternalWithAuth(ctx, acc, action, WrapV1Internal(project, model, prepared), stream)
	if err != nil {
		return nil, nil, err
	}
	if stream && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil, nil
	}
	bodyBytes, rErr := readResponseBodyMaybeGzip(resp, 32*1024*1024)
	_ = resp.Body.Close()
	if rErr != nil {
		return nil, nil, rErr
	}
	if IsSignatureError(resp.StatusCode, bodyBytes) {
		if retriedReq, ok := StripForeignThoughtSignatures(prepared, model); ok {
			return e.sendSingleRetry(ctx, acc, action, WrapV1Internal(project, model, retriedReq), stream)
		}
	}
	return resp, bodyBytes, nil
}

func (e *Engine) sendSingleRetry(ctx context.Context, acc AccountRecord, action string, wrapped map[string]any, stream bool) (*http.Response, []byte, error) {
	resp, err := e.doV1InternalWithAuth(ctx, acc, action, wrapped, stream)
	if err != nil {
		return nil, nil, err
	}
	if stream && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil, nil
	}
	bodyBytes, rErr := readResponseBodyMaybeGzip(resp, 32*1024*1024)
	_ = resp.Body.Close()
	return resp, bodyBytes, rErr
}

func streamSSEResponse(resp *http.Response, fallbackModel string, writeEvent func([]byte) error) error {
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	san := &StreamTextSanitizer{}
	var dataLines []string

	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			if err := flushSSELines(&dataLines, san, fallbackModel, writeEvent); err != nil {
				return err
			}
			continue
		}
		if after, ok := strings.CutPrefix(line, "data:"); ok {
			dataLines = append(dataLines, strings.TrimSpace(after))
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return flushSSELines(&dataLines, san, fallbackModel, writeEvent)
}

func flushSSELines(dataLines *[]string, san *StreamTextSanitizer, fallbackModel string, writeEvent func([]byte) error) error {
	if len(*dataLines) == 0 {
		return nil
	}
	joined := strings.TrimSpace(strings.Join(*dataLines, "\n"))
	*dataLines = (*dataLines)[:0]
	if joined == "" || joined == "[DONE]" {
		return nil
	}
	if frame, ok := SanitizeSSEFrame([]byte(joined), san, fallbackModel); ok {
		return writeEvent(frame)
	}
	return nil
}

func (e *Engine) handleTransportFailure(ctx context.Context, acc AccountRecord, err error, recordCall bool) *hubcore.HubError {
	he := e.toHubError(err, acc.ProxyURL, acc.Tokens.AccessToken, acc.Tokens.RefreshToken)
	if hubcore.IsAuthRejected(err) {
		_ = e.accounts.TransitionStatus(ctx, acc.ID, "auth_expired", he.Message)
	}
	if recordCall && ctx.Err() == nil {
		_ = e.accounts.RecordCallOutcome(ctx, acc.ID, he.HTTPStatus, he.Message, false)
	}
	return he
}

func (e *Engine) handleHTTPFailure(ctx context.Context, in GenerateInput, resp *http.Response, body []byte, recordCall bool) *hubcore.HubError {
	cf := ClassifyFailure(FailureInput{
		Status:        resp.StatusCode,
		ContentType:   resp.Header.Get("Content-Type"),
		Headers:       resp.Header,
		Body:          body,
		UpstreamModel: cmp.Or(in.UpstreamModel, in.Model),
	})
	return e.persistClassifiedFailure(ctx, in.Account, cf, recordCall)
}

func (e *Engine) persistClassifiedFailure(ctx context.Context, acc AccountRecord, cf *ClassifiedFailure, recordCall bool) *hubcore.HubError {
	cleanMsg := e.Redact(cf.HubErr.Message, acc.ProxyURL, acc.Tokens.AccessToken, acc.Tokens.RefreshToken)
	cleanReason := e.Redact(cf.StatusReason, acc.ProxyURL, acc.Tokens.AccessToken, acc.Tokens.RefreshToken)
	cf.HubErr.Message = cleanMsg

	switch {
	case cf.HubErr.Code == hubcore.CodeVerificationRequired:
		_ = e.accounts.RecordVerificationRequired(ctx, acc.ID, cf.VerifyURL, cleanReason, cleanMsg, recordCall)
	case cf.HubErr.Code == hubcore.CodeAccountBanned:
		_ = e.accounts.RecordAccountBanned(ctx, acc.ID, cf.BanCode, cf.AppealURL, cleanReason, cleanMsg, recordCall)
	default:
		if cf.NextStatus != "" {
			_ = e.accounts.TransitionStatus(ctx, acc.ID, cf.NextStatus, cleanReason)
		}
		if recordCall {
			callErr := cleanMsg
			if cf.IsClientFault {
				callErr = ""
			}
			_ = e.accounts.RecordCallOutcome(ctx, acc.ID, cf.HubErr.HTTPStatus, callErr, false)
		}
	}
	return cf.HubErr
}

func isContextDone(ctx context.Context, err error) bool {
	return ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
}
