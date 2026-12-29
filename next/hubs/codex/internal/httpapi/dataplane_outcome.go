package httpapi

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
)

type dataplaneOutcomeFlags struct {
	isProbe         bool
	shield429       bool
	proxyFailed     bool // 502 proxy_error: counts the call, but says nothing about the account
	streamFailed    bool
	wsHandshakeOnly bool
}

func (s *Server) recordDataplaneOutcome(
	p *authz.Principal,
	acc engine.AccountRuntimeInfo,
	statusCode int,
	respHeaders http.Header,
	errSnippet []byte,
	transportErr error,
	flags dataplaneOutcomeFlags,
) {
	var keyID int64
	var callerTok string
	if p != nil {
		keyID = p.APIKeyID
		callerTok = p.RawToken
	}
	var rawTransportErr string
	if transportErr != nil {
		rawTransportErr = transportErr.Error()
	}

	s.async.Go(func(ctx context.Context) {
		s.persistDataplaneOutcome(ctx, keyID, callerTok, acc, statusCode, respHeaders, errSnippet, rawTransportErr, flags)
	})
}

func (s *Server) persistDataplaneOutcome(
	ctx context.Context,
	keyID int64,
	callerTok string,
	acc engine.AccountRuntimeInfo,
	statusCode int,
	respHeaders http.Header,
	errSnippet []byte,
	rawTransportErr string,
	flags dataplaneOutcomeFlags,
) {
	now := time.Now().UTC()
	if keyID > 0 {
		_ = s.store.TouchAPIKey(ctx, keyID, now)
	}
	if acc.ID <= 0 {
		return
	}

	creds := acc.ResolvedCredentials()
	var classified *pluginv1.ClassifyErrorResponse
	if statusCode >= http.StatusBadRequest {
		classified = s.eng.ClassifyUpstreamFailure(ctx, acc, statusCode, respHeaders, errSnippet)
	}

	callErr := formatDataplaneCallError(rawTransportErr, statusCode, classified, acc.ProxyURL, creds, callerTok, flags)
	clearLastErr := callErr == "" && statusCode >= http.StatusOK && statusCode < http.StatusMultipleChoices && !flags.streamFailed && !flags.wsHandshakeOnly
	if !flags.isProbe {
		_ = s.store.RecordAccountCallOutcome(ctx, acc.ID, callErr, clearLastErr, now)
	}
	s.applyClassifiedStatusTransition(ctx, acc.ID, statusCode, classified, acc.ProxyURL, creds, callerTok, flags)
}

func isAccountRelevantFailure(
	rawTransportErr string,
	statusCode int,
	classified *pluginv1.ClassifyErrorResponse,
	flags dataplaneOutcomeFlags,
) bool {
	if flags.proxyFailed {
		return false
	}
	if strings.TrimSpace(rawTransportErr) != "" {
		return true
	}
	if statusCode == http.StatusTooManyRequests && flags.shield429 {
		return false
	}
	switch {
	case statusCode == http.StatusUnauthorized,
		statusCode == http.StatusForbidden,
		statusCode == http.StatusTooManyRequests,
		statusCode >= http.StatusInternalServerError:
		return true
	default:
		return classified.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_UNSPECIFIED ||
			classified.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_UNSPECIFIED
	}
}

func formatDataplaneCallError(
	rawTransportErr string,
	statusCode int,
	classified *pluginv1.ClassifyErrorResponse,
	proxyURL string,
	creds engine.AccountCredentials,
	callerTok string,
	flags dataplaneOutcomeFlags,
) string {
	if !isAccountRelevantFailure(rawTransportErr, statusCode, classified, flags) {
		return ""
	}
	raw := strings.TrimSpace(rawTransportErr)
	if raw == "" && statusCode >= http.StatusBadRequest {
		raw = cmp.Or(strings.TrimSpace(classified.GetReason()), fmt.Sprintf("HTTP %d", statusCode))
	}
	if raw == "" {
		return ""
	}
	return textutil.Clip(engine.RedactRuntimeSecrets(raw, proxyURL, creds, callerTok), maxStoredErrorTextLen)
}

func (s *Server) applyClassifiedStatusTransition(
	ctx context.Context,
	accountID int64,
	statusCode int,
	classified *pluginv1.ClassifyErrorResponse,
	proxyURL string,
	creds engine.AccountCredentials,
	callerTok string,
	flags dataplaneOutcomeFlags,
) {
	if statusCode >= http.StatusOK && statusCode < http.StatusMultipleChoices {
		if flags.streamFailed || flags.wsHandshakeOnly {
			return
		}
		_, _ = s.store.TransitionAccountStatus(ctx, accountID, store.StatusActive, "", store.StatusRateLimited, store.StatusAuthExpired, store.StatusError)
		return
	}
	if statusCode == http.StatusTooManyRequests && flags.shield429 {
		return
	}
	nextStatus, rawReason, allowed := classifyStatusDegradation(statusCode, classified)
	if nextStatus == "" {
		return
	}
	cleanReason := textutil.Clip(engine.RedactRuntimeSecrets(rawReason, proxyURL, creds, callerTok), maxStoredErrorTextLen)
	_, _ = s.store.TransitionAccountStatus(ctx, accountID, nextStatus, cleanReason, allowed...)
}

func classifyStatusDegradation(statusCode int, classified *pluginv1.ClassifyErrorResponse) (string, string, []string) {
	reason := strings.TrimSpace(classified.GetReason())
	switch statusCode {
	case http.StatusUnauthorized:
		return store.StatusAuthExpired, cmp.Or(reason, "upstream returned HTTP 401"), store.AllAccountStatuses
	case http.StatusForbidden:
		if classified == nil || classified.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE {
			return "", "", nil
		}
		if classified.GetClientErrorCode() == "daybreak_red_strong_session_required" {
			return store.StatusAuthExpired, cmp.Or(reason, "upstream required strong session re-login"), store.AllAccountStatuses
		}
		return store.StatusError, cmp.Or(reason, "upstream disabled account access (HTTP 403)"), store.AllAccountStatuses
	case http.StatusTooManyRequests:
		if classified == nil || classified.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE {
			return "", "", nil
		}
		return store.StatusRateLimited, cmp.Or(reason, "Codex usage limit reached"), []string{store.StatusActive, store.StatusRateLimited, store.StatusError}
	default:
		return "", "", nil
	}
}
