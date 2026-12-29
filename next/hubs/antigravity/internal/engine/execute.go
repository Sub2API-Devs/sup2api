package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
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
	trName, prepared, hErr := e.admitCall(ctx, in, settings)
	if hErr != nil {
		return nil, hErr
	}
	if trName == transportACP {
		return e.executeACPGenerate(ctx, in, prepared, settings)
	}
	return e.executeUTLSGenerate(ctx, in, prepared, settings)
}

// ExecuteStreamGenerate runs a streaming `:streamGenerateContent` call, invoking writeEvent with each sanitized JSON frame.
func (e *Engine) ExecuteStreamGenerate(ctx context.Context, in GenerateInput, writeEvent func(jsonFrame []byte) error) (string, error) {
	settings := e.Settings()
	trName, prepared, hErr := e.admitCall(ctx, in, settings)
	if hErr != nil {
		return trName, hErr
	}
	if trName == transportACP {
		return trName, e.executeACPStream(ctx, in, prepared, settings, writeEvent)
	}
	return trName, e.executeUTLSStream(ctx, in, prepared, settings, writeEvent)
}

// admitCall applies the policies of a call before anything leaves the Hub, and chooses its channel.
func (e *Engine) admitCall(ctx context.Context, in GenerateInput, settings HubSettings) (string, map[string]any, *hubcore.HubError) {
	if !e.isCurrent(in.Account) {
		return "", nil, e.toHubError(staleAccountError(in.Account.ID), "")
	}
	if err := checkRequiredProxy(in.Account, settings); err != nil {
		return "", nil, err
	}
	if err := e.checkPreFlightGate(ctx, in, settings); err != nil {
		return "", nil, err
	}
	rawReq, err := decodeGenerateBody(in.RawBody)
	if err != nil {
		return "", nil, err
	}
	trName, err := e.resolveTransportFor(settings, rawReq)
	if err != nil {
		return "", nil, err
	}
	return trName, PrepareUpstreamRequest(rawReq, in.Model, settings, trName == transportACP, in.Account.ID), nil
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
	peers := e.Peers(ctx)
	if err := checkEgressPolicy(in.Account, settings, peers.Egress); err != nil {
		return err
	}
	return CheckPreFlightQuotaGate(in.Account, in.Model, cmp.Or(in.UpstreamModel, in.Model), false, settings, peers.Weekly, time.Now())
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
	var root map[string]any
	if json.Unmarshal(bodyBytes, &root) != nil || root == nil {
		return nil, e.recordFailure(ctx, in, badUpstreamAnswer("Upstream returned malformed JSON / 上游返回了无效的 JSON 响应"))
	}
	if errObj := embeddedError(root); errObj != nil {
		return nil, e.persistClassifiedFailure(ctx, in.Account, classifyEmbeddedError(errObj, cmp.Or(in.UpstreamModel, in.Model)), !in.IsProbe)
	}
	var verdict answerVerdict
	if verdict.add(unwrapResponseMap(root)); !verdict.complete() {
		return nil, e.recordFailure(ctx, in, badUpstreamAnswer("Upstream returned an empty answer / 上游返回了空回答"))
	}
	sanitized, summary, sErr := e.sanitizeGenerateResponse(root, in.Model)
	if sErr != nil {
		return nil, sErr
	}
	e.recordSuccess(ctx, in)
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
	if hErr, err := e.relayStream(ctx, in, resp, writeEvent); err != nil {
		return err // the client is gone, which says nothing about the account
	} else if hErr != nil {
		return hErr
	}
	e.recordSuccess(ctx, in)
	return nil
}

// recordSuccess counts a completed call. Only a probe may lift a ban or a verification: this call may have started
// before a parallel one found the account restricted.
func (e *Engine) recordSuccess(ctx context.Context, in GenerateInput) {
	if in.IsProbe {
		return
	}
	e.persist(ctx, in.Account, "success", func(ctx context.Context) error {
		return e.accounts.RecordDataPlaneSuccess(ctx, in.Account.ID)
	})
	e.refreshQuotaLazily(in.Account)
}

// recordFailure counts a failed call that is no verdict on the account.
func (e *Engine) recordFailure(ctx context.Context, in GenerateInput, he *hubcore.HubError) *hubcore.HubError {
	return e.persistClassifiedFailure(ctx, in.Account, &ClassifiedFailure{HubErr: he}, !in.IsProbe)
}

func badUpstreamAnswer(message string) *hubcore.HubError {
	return &hubcore.HubError{
		HTTPStatus: http.StatusBadGateway,
		Type:       hubcore.TypeUpstream,
		Code:       hubcore.CodeUpstreamBadGateway,
		Message:    message,
	}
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
	resp, err := e.doV1InternalWithAuth(ctx, acc, action, wrapV1Internal(project, model, prepared), stream)
	if err != nil {
		return nil, nil, err
	}
	if stream && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil, nil
	}
	bodyBytes, rErr := readResponseBodyMaybeGzip(resp, maxAnswerBytes)
	_ = resp.Body.Close()
	if rErr != nil {
		return nil, nil, rErr
	}
	if IsSignatureError(resp.StatusCode, bodyBytes) {
		if retriedReq, ok := StripForeignThoughtSignatures(prepared, model); ok {
			return e.sendSingleRetry(ctx, acc, action, wrapV1Internal(project, model, retriedReq), stream)
		}
	}
	return resp, bodyBytes, nil
}

func (e *Engine) sendSingleRetry(ctx context.Context, acc AccountRecord, action string, wrapped v1Envelope, stream bool) (*http.Response, []byte, error) {
	resp, err := e.doV1InternalWithAuth(ctx, acc, action, wrapped, stream)
	if err != nil {
		return nil, nil, err
	}
	if stream && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil, nil
	}
	bodyBytes, rErr := readResponseBodyMaybeGzip(resp, maxAnswerBytes)
	_ = resp.Body.Close()
	return resp, bodyBytes, rErr
}

func (e *Engine) handleTransportFailure(ctx context.Context, acc AccountRecord, err error, recordCall bool) *hubcore.HubError {
	if he := abandonedCall(ctx, err); he != nil {
		return he
	}
	he := e.toHubError(err, acc.ProxyURL, acc.Tokens.AccessToken, acc.Tokens.RefreshToken)
	cf := &ClassifiedFailure{HubErr: he}
	if hubcore.IsAuthRejected(err) {
		cf.NextStatus, cf.StatusReason = "auth_expired", he.Message
	}
	return e.persistClassifiedFailure(ctx, acc, cf, recordCall)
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
	if cf.NextStatus != "" && !e.isCurrent(acc) {
		// The verdict is about the former credentials or proxy: another try with the present ones is due.
		return e.toHubError(staleAccountError(acc.ID), "")
	}
	redact := func(s string) string {
		return e.Redact(s, acc.ProxyURL, acc.Tokens.AccessToken, acc.Tokens.RefreshToken)
	}
	cf.HubErr.Message = clipString(redact(cf.HubErr.Message), 1024)
	msg, reason := cf.HubErr.Message, clipString(redact(cf.StatusReason), 1024)

	e.persist(ctx, acc, "failure", func(ctx context.Context) error {
		switch cf.HubErr.Code {
		case hubcore.CodeVerificationRequired:
			defer e.InvalidatePeerCache()
			return e.accounts.RecordVerificationRequired(ctx, acc.ID, cf.VerifyURL, reason, msg, recordCall)
		case hubcore.CodeAccountBanned:
			defer e.InvalidatePeerCache()
			return e.accounts.RecordAccountBanned(ctx, acc.ID, cf.BanCode, cf.AppealURL, reason, msg, recordCall)
		}
		return e.recordOrdinaryFailure(ctx, acc.ID, cf, reason, recordCall)
	})
	return cf.HubErr
}

func (e *Engine) recordOrdinaryFailure(ctx context.Context, accountID int64, cf *ClassifiedFailure, reason string, recordCall bool) error {
	var errs []error
	if cf.NextStatus != "" {
		errs = append(errs, e.accounts.TransitionStatus(ctx, accountID, cf.NextStatus, reason))
	}
	if recordCall {
		callErr := cf.HubErr.Message
		if cf.IsClientFault {
			callErr = ""
		}
		errs = append(errs, e.accounts.RecordCallOutcome(ctx, accountID, cf.HubErr.HTTPStatus, callErr, false))
	}
	return errors.Join(errs...)
}

// clientWriteError marks a failure to pass an answer on to the caller.
type clientWriteError struct{ err error }

func (e *clientWriteError) Error() string { return "write to client: " + e.err.Error() }
func (e *clientWriteError) Unwrap() error { return e.err }

// abandonedCall answers a call that ended because of its caller: gone (499) or out of time (504). It returns nil for
// every other failure. Neither is recorded, since the account did nothing wrong.
func abandonedCall(ctx context.Context, err error) *hubcore.HubError {
	var we *clientWriteError
	switch {
	case errors.As(err, &we) || errors.Is(ctx.Err(), context.Canceled):
		return &hubcore.HubError{HTTPStatus: 499, Type: hubcore.TypeInvalidRequest, Code: hubcore.CodeInvalidRequest, Message: "Client canceled request / 客户端已取消请求"}
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return &hubcore.HubError{HTTPStatus: http.StatusGatewayTimeout, Type: hubcore.TypeUpstream, Code: hubcore.CodeUpstreamUnavailable, Message: "Upstream call timed out / 上游调用超时"}
	}
	return nil
}
