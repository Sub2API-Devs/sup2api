package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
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
	Account   AccountRecord // with what agy found out about it during the call
}

// ExecuteGenerate runs a non-streaming `:generateContent` call. Account observation status NEVER blocks execution;
// pre-flight family-group / quota gates run only when !in.IsProbe.
func (e *Engine) ExecuteGenerate(ctx context.Context, in GenerateInput) (*GenerateOutput, error) {
	settings := e.Settings()
	prepared, hErr := e.admitCall(ctx, in, settings)
	if hErr != nil {
		return nil, hErr
	}
	return e.executeACPGenerate(ctx, in, prepared, settings)
}

// ExecuteStreamGenerate runs a streaming `:streamGenerateContent` call, invoking writeEvent with each sanitized JSON frame.
func (e *Engine) ExecuteStreamGenerate(ctx context.Context, in GenerateInput, writeEvent func(jsonFrame []byte) error) error {
	settings := e.Settings()
	prepared, hErr := e.admitCall(ctx, in, settings)
	if hErr != nil {
		return hErr
	}
	return e.executeACPStream(ctx, in, prepared, settings, writeEvent)
}

// admitCall applies the policies of a call before anything leaves the Hub, and prepares its request.
func (e *Engine) admitCall(ctx context.Context, in GenerateInput, settings HubSettings) (map[string]any, *hubcore.HubError) {
	if !e.isCurrent(in.Account) {
		return nil, e.toHubError(staleAccountError(in.Account.ID), "")
	}
	if err := checkRequiredProxy(in.Account.ProxyURL, settings); err != nil {
		return nil, err
	}
	if err := e.checkPreFlightGate(ctx, in, settings); err != nil {
		return nil, err
	}
	rawReq, err := decodeGenerateBody(in.RawBody)
	if err != nil {
		return nil, err
	}
	if mime, unsupported := acp.InspectUnsupportedACPMedia(rawReq); unsupported {
		return nil, invalidRequest("Only images can be attached, not " + clipString(mime, 100) + " / 仅支持图片附件，不支持 " + clipString(mime, 100))
	}
	if err := e.checkBridge(); err != nil {
		return nil, err
	}
	return PrepareUpstreamRequest(rawReq, in.Model, settings, in.Account.ID), nil
}

func invalidRequest(message string) *hubcore.HubError {
	return &hubcore.HubError{HTTPStatus: http.StatusBadRequest, Type: hubcore.TypeInvalidRequest, Code: hubcore.CodeInvalidRequest, Message: message}
}

func decodeGenerateBody(raw []byte) (map[string]any, *hubcore.HubError) {
	var rawReq map[string]any
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	if err := json.Unmarshal(raw, &rawReq); err != nil {
		return nil, invalidRequest("Invalid JSON request body / 请求体 JSON 格式无效")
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

func (e *Engine) handleTransportFailure(ctx context.Context, acc AccountRecord, err error, recordCall bool) *hubcore.HubError {
	if he := abandonedCall(ctx, err); he != nil {
		return he
	}
	he := e.toHubError(err, acc.ProxyURL, acc.Tokens.AccessToken, acc.Tokens.RefreshToken)
	return e.persistClassifiedFailure(ctx, acc, &ClassifiedFailure{HubErr: he}, recordCall)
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
