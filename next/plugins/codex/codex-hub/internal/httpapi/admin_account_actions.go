package httpapi

import (
	"cmp"
	"context"
	"crypto/subtle"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/authz"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

const (
	maxTestOutputTextLen = 1024
	HeaderVerifyKeyHash  = "X-Codex-Hub-Verify-Key-Hash"
)

type testAccountRequest struct {
	Model     string `json:"model"`
	Prompt    string `json:"prompt"`
	Transport string `json:"transport"`
}

func (s *Server) handleDeleteAccount(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if !s.verifyAccountKeyHashHeader(ctx, c, id) {
		return
	}
	if err := s.store.DeleteAccount(ctx, id); err != nil {
		s.respondEngineError(c, err)
		return
	}
	s.revokeAccountSessions(id)
	s.eng.OnAccountDisabledOrDeleted(ctx, id)
	respondData(c, http.StatusOK, gin.H{"deleted": true, "id": id})
}

func (s *Server) handleRotateAccountKey(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if !s.verifyAccountKeyHashHeader(ctx, c, id) {
		return
	}
	newRaw, err := s.store.RotateAccountAPIKey(ctx, id)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	s.revokeAccountSessions(id)
	respondData(c, http.StatusOK, gin.H{
		"account_api_key": newRaw,
		"key_prefix":      crypto.FormatKeyPrefix(newRaw),
	})
}

func (s *Server) handleRevealAccountKey(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if !s.verifyAccountKeyHashHeader(ctx, c, id) {
		return
	}
	rawKey, err := s.store.RevealAccountAPIKey(ctx, id)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	respondData(c, http.StatusOK, gin.H{
		"account_api_key": rawKey,
		"key_prefix":      crypto.FormatKeyPrefix(rawKey),
	})
}

func (s *Server) handleTestAccount(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if !s.verifyAccountKeyHashHeader(ctx, c, id) {
		return
	}
	var req testAccountRequest
	if !bindOptionalJSON(c, &req) {
		return
	}
	transport, validTransport := normalizeTestTransport(req.Transport)
	if !validTransport {
		respondError(c, http.StatusBadRequest, "invalid_transport", "transport must be auto, ws, or http / 传输方式必须为 auto、ws 或 http")
		return
	}
	acc, err := s.backend.GetAccount(ctx, id)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	res, err := s.eng.TestAccountWithOptions(ctx, *acc, engine.TestAccountOptions{
		Model:     strings.TrimSpace(req.Model),
		Prompt:    strings.TrimSpace(req.Prompt),
		Transport: transport,
	})
	if err != nil {
		s.respondEngineError(c, err)
		return
	}

	var callerTok string
	if p != nil {
		callerTok = p.RawToken
	}
	creds := acc.ResolvedCredentials()
	cleanMsg := textutil.Clip(engine.RedactRuntimeSecrets(res.ErrorMessage, acc.ProxyURL, creds, callerTok), maxStoredErrorTextLen)
	cleanOutput := textutil.Clip(engine.RedactRuntimeSecrets(res.OutputText, acc.ProxyURL, creds, callerTok), maxTestOutputTextLen)
	s.applyTestAccountOutcome(ctx, *acc, res, cleanMsg, callerTok)

	statusLabel := "error"
	if res.OK {
		statusLabel = "ok"
	}
	respondData(c, http.StatusOK, gin.H{
		"ok":               res.OK,
		"status":           statusLabel,
		"status_code":      res.StatusCode,
		"transport":        res.Transport,
		"model":            res.Model,
		"response_model":   res.ResponseModel,
		"latency_ms":       res.LatencyMs,
		"output_text":      cleanOutput,
		"input_tokens":     res.InputTokens,
		"output_tokens":    res.OutputTokens,
		"reasoning_tokens": res.ReasoningTokens,
		"error_code":       res.ErrorCode,
		"message":          cleanMsg,
	})
}

func normalizeTestTransport(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return "auto", true
	case "ws":
		return "ws", true
	case "http":
		return "http", true
	default:
		return "", false
	}
}

func (s *Server) applyTestAccountOutcome(
	ctx context.Context,
	acc engine.AccountRuntimeInfo,
	res *engine.TestAccountResult,
	cleanMsg, callerTok string,
) {
	creds := acc.ResolvedCredentials()
	callErr := ""
	if !res.OK {
		callErr = cmp.Or(cleanMsg, formatDataplaneCallError("", res.StatusCode, nil, acc.ProxyURL, creds, callerTok, dataplaneOutcomeFlags{}))
	}
	_ = s.store.RecordAccountCallOutcome(ctx, acc.ID, callErr, res.OK, time.Now().UTC())

	if res.OK {
		_, _ = s.store.TransitionAccountStatus(ctx, acc.ID, store.StatusActive, "", store.StatusRateLimited, store.StatusAuthExpired, store.StatusError)
		return
	}
	if res.StatusCode == http.StatusUnauthorized {
		reason := cmp.Or(cleanMsg, "upstream returned HTTP 401")
		_, _ = s.store.TransitionAccountStatus(ctx, acc.ID, store.StatusAuthExpired, reason, store.AllNonDisabledStatuses...)
		return
	}
	if res.StatusCode == http.StatusTooManyRequests {
		classified := s.eng.ClassifyUpstreamFailure(ctx, acc, http.StatusTooManyRequests, res.ResponseHeaders, res.ErrorBody)
		if !s.eng.ShouldShieldRateLimit429WithPayload(ctx, acc, res.ResponseHeaders, res.ErrorBody) {
			s.applyClassifiedStatusTransition(ctx, acc.ID, http.StatusTooManyRequests, classified, acc.ProxyURL, creds, callerTok, dataplaneOutcomeFlags{})
		}
	}
}

func (s *Server) handleRefreshAccountUsage(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if !s.verifyAccountKeyHashHeader(ctx, c, id) {
		return
	}
	acc, err := s.backend.GetAccount(ctx, id)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	res, err := s.eng.QueryUsage(ctx, *acc)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	cleanMsg := engine.RedactRuntimeSecrets(res.ErrorMessage, acc.ProxyURL, acc.ResolvedCredentials())
	s.applyUsageStatusOutcome(ctx, id, res, cleanMsg)
	if res.ErrorType != "" {
		if res.ErrorType == string(engine.RefreshFailureAuthRejected) {
			msg := cmp.Or(cleanMsg, "account authorization rejected")
			respondOpenAIError(c, http.StatusUnauthorized, "invalid_request_error", "upstream_auth_rejected", ensureBilingual(msg, authRejectedZh))
			return
		}
		respondError(c, http.StatusBadGateway, "upstream_error", ensureBilingual(cleanMsg, "查询上游用量失败"))
		return
	}

	view, err := s.store.GetAccountViewByID(ctx, id)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	respondData(c, http.StatusOK, gin.H{
		"account": s.enrichAccountView(*view, p),
		"usage":   res,
	})
}

func (s *Server) handleAdminConsumeResetCredit(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	if !s.verifyAccountKeyHashHeader(c.Request.Context(), c, id) {
		return
	}
	var req consumeResetRequest
	if !bindOptionalJSON(c, &req) {
		return
	}
	s.consumeResetCreditForAccount(c, id, req.CreditID, req.RedeemRequestID, false)
}

func checkViewKeyHashHeader(c *gin.Context, view *store.AccountView) bool {
	expected := strings.ToLower(strings.TrimSpace(c.GetHeader(HeaderVerifyKeyHash)))
	if expected == "" {
		return true
	}
	actual := ""
	if view != nil && strings.TrimSpace(view.AccountAPIKey) != "" {
		actual = crypto.HashToken(strings.TrimSpace(view.AccountAPIKey))
	}
	if actual == "" || subtle.ConstantTimeCompare([]byte(actual), []byte(expected)) != 1 {
		respondError(c, http.StatusConflict, "account_key_mismatch", "account_api_key does not belong to target remote_account_id")
		return false
	}
	return true
}

func (s *Server) verifyAccountKeyHashHeader(ctx context.Context, c *gin.Context, accountID int64) bool {
	if strings.TrimSpace(c.GetHeader(HeaderVerifyKeyHash)) == "" {
		return true
	}
	view, err := s.store.GetAccountViewByID(ctx, accountID)
	if err != nil {
		s.respondEngineError(c, err)
		return false
	}
	return checkViewKeyHashHeader(c, view)
}

func applyAdminStatusReasonLock(patch *store.AccountPatch) {
	if patch == nil || patch.Status == nil {
		return
	}
	if *patch.Status == store.StatusDisabled {
		rawReason := ""
		if patch.StatusReason != nil {
			rawReason = strings.TrimSpace(*patch.StatusReason)
		}
		locked := "admin:disabled"
		if rawReason != "" {
			if strings.HasPrefix(strings.ToLower(rawReason), "admin:") {
				locked = rawReason
			} else {
				locked = "admin:" + rawReason
			}
		}
		patch.StatusReason = &locked
		return
	}
	if *patch.Status == store.StatusActive && patch.StatusReason == nil {
		empty := ""
		patch.StatusReason = &empty
	}
}
