package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

type creditsSummaryDTO struct {
	HasCredits bool   `json:"has_credits"`
	Unlimited  bool   `json:"unlimited"`
	Balance    string `json:"balance"`
}

type accountSelfInfoDTO struct {
	AccountID               int64             `json:"account_id"`
	Name                    string            `json:"name"`
	AuthType                string            `json:"auth_type"`
	Email                   string            `json:"email"`
	ChatGPTAccountID        string            `json:"chatgpt_account_id"`
	PlanType                string            `json:"plan_type"`
	SubscriptionActiveUntil *time.Time        `json:"subscription_active_until"`
	SubscriptionVerifiedAt  *time.Time        `json:"subscription_verified_at"`
	TokenExpiresAt          *time.Time        `json:"token_expires_at,omitempty"`
	InstallationID          string            `json:"installation_id"`
	Originator              string            `json:"originator"`
	UserAgent               string            `json:"user_agent"`
	PinUserAgentVersion     bool              `json:"pin_user_agent_version"`
	HasProxy                bool              `json:"has_proxy"`
	ProxyDisplay            string            `json:"proxy_display,omitempty"`
	Status                  string            `json:"status"`
	Quota5hPercent          *float64          `json:"quota_5h_percent"`
	Quota5hResetAt          *time.Time        `json:"quota_5h_reset_at"`
	Quota7dPercent          *float64          `json:"quota_7d_percent"`
	Quota7dResetAt          *time.Time        `json:"quota_7d_reset_at"`
	ResetCreditsAvailable   int               `json:"reset_credits_available"`
	ResetCreditsUpdatedAt   *time.Time        `json:"reset_credits_updated_at,omitempty"`
	Credits                 creditsSummaryDTO `json:"credits"`
	AutoResetMode           string            `json:"auto_reset_mode"`
	AutoResetThresholdDir   string            `json:"auto_reset_threshold_dir"`
	AutoResetDays           *float64          `json:"auto_reset_days"`
	AutoCreditsMode         string            `json:"auto_credits_mode"`
}

type consumeResetRequest struct {
	CreditID        string `json:"credit_id"`
	RedeemRequestID string `json:"redeem_request_id"`
}

func (s *Server) registerSelfRoutes() {
	grp := s.router.Group("/api/v1/account")
	grp.Use(s.authSvc.AuthMiddleware(), s.authSvc.RequireAccountKey())

	grp.GET("/info", s.authSvc.RequirePermission(authz.ResourceAccountSelf, authz.ActionRead), s.handleSelfAccountInfo)
	grp.GET("/self", s.authSvc.RequirePermission(authz.ResourceAccountSelf, authz.ActionRead), s.handleSelfAccountSelf)
	grp.PATCH("/self", s.authSvc.RequirePermission(authz.ResourceAccountSelf, authz.ActionWrite), s.handleSelfAccountPatch)
	grp.GET("/usage", s.authSvc.RequirePermission(authz.ResourceAccountSelf, authz.ActionRead), s.handleSelfAccountUsage)
	grp.GET("/reset-credits", s.authSvc.RequirePermission(authz.ResourceAccountSelf, authz.ActionRead), s.handleSelfListResetCredits)
	grp.POST("/reset-credits/consume", s.authSvc.RequirePermission(authz.ResourceAccountSelf, authz.ActionWrite), s.handleSelfConsumeResetCredit)
}

func (s *Server) touchPrincipalKey(p *authz.Principal) {
	if p == nil || p.APIKeyID <= 0 {
		return
	}
	keyID := p.APIKeyID
	s.async.Go(func(ctx context.Context) {
		_ = s.store.TouchAPIKey(ctx, keyID, time.Now().UTC())
	})
}

func (s *Server) handleSelfAccountInfo(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	view, err := s.store.GetAccountViewByID(c.Request.Context(), p.AccountID)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, toAccountSelfInfoDTO(*view))
}

func (s *Server) handleSelfAccountSelf(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	view, err := s.store.GetAccountViewByID(c.Request.Context(), p.AccountID)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, toAccountSelfInfoDTO(*view))
}

func (s *Server) handleSelfAccountUsage(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	ctx := c.Request.Context()
	acc, err := s.backend.GetAccount(ctx, p.AccountID)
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
	s.applyUsageStatusOutcome(ctx, acc.ID, res, cleanMsg)

	if res.ErrorType == string(engine.RefreshFailureAuthRejected) && (res.StatusCode != http.StatusUnauthorized || len(res.RawBody) == 0) {
		s.attachSelfUsageMetadataHeaders(ctx, c, *acc, res)
		if cleanMsg == "" {
			cleanMsg = "upstream rejected account authorization"
		}
		respondOpenAIError(c, http.StatusUnauthorized, "invalid_request_error", "upstream_auth_rejected", cleanMsg)
		return
	}

	if res.StatusCode <= 0 {
		if cleanMsg == "" {
			cleanMsg = "Failed to query upstream usage / 查询上游用量失败"
		}
		hubhttp.RespondError(c, http.StatusBadGateway, "upstream_error", cleanMsg)
		return
	}

	if hubcore.IsProxyHTML403(res.StatusCode, res.Headers.Get("Content-Type"), res.RawBody) {
		hubhttp.WriteHubError(c, hubcore.NewProxyHTML403Error("", 0))
		return
	}

	copyUpstreamResponseHeaders(c.Writer.Header(), res.Headers)
	s.attachSelfUsageMetadataHeaders(ctx, c, *acc, res)
	c.Header("Content-Type", "application/json; charset=utf-8")
	if len(res.RawBody) > 0 {
		c.Data(res.StatusCode, "application/json; charset=utf-8", res.RawBody)
		return
	}
	hubhttp.RespondError(c, res.StatusCode, strings.ToLower(res.ErrorType), cleanMsg)
}

func (s *Server) applyUsageStatusOutcome(ctx context.Context, accountID int64, res *engine.UsageQueryResult, cleanReason string) {
	if res == nil {
		return
	}
	if res.ErrorType == string(engine.RefreshFailureAuthRejected) {
		_, _ = s.store.TransitionAccountStatus(ctx, accountID, store.StatusAuthExpired, cleanReason, store.AllAccountStatuses...)
		return
	}
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		if res.Recovered {
			_, _ = s.store.TransitionAccountStatus(ctx, accountID, store.StatusActive, "", store.StatusRateLimited, store.StatusAuthExpired, store.StatusError)
			return
		}
		_, _ = s.store.TransitionAccountStatus(ctx, accountID, store.StatusActive, "", store.StatusAuthExpired, store.StatusError)
	}
}

func (s *Server) handleSelfListResetCredits(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	ctx := c.Request.Context()
	acc, err := s.backend.GetAccount(ctx, p.AccountID)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	res, err := s.eng.ListResetCredits(ctx, *acc)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	_, _ = s.store.TransitionAccountStatus(ctx, acc.ID, store.StatusActive, "", store.StatusAuthExpired, store.StatusError)
	credits := res.Credits
	if credits == nil {
		credits = []engine.ResetCredit{}
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"available_count": res.AvailableCount,
		"credits":         credits,
	})
}

func (s *Server) handleSelfConsumeResetCredit(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	var req consumeResetRequest
	if !bindOptionalJSON(c, &req) {
		return
	}
	s.consumeResetCreditForAccount(c, p.AccountID, req.CreditID, req.RedeemRequestID)
}

func (s *Server) consumeResetCreditForAccount(
	c *gin.Context,
	accountID int64,
	creditID string,
	redeemRequestID string,
) {
	ctx := c.Request.Context()
	acc, err := s.backend.GetAccount(ctx, accountID)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}

	var redeemArgs []string
	if rid := strings.TrimSpace(redeemRequestID); rid != "" && uuid.Validate(rid) == nil {
		redeemArgs = append(redeemArgs, rid)
	}
	res, err := s.eng.ConsumeResetCredit(ctx, *acc, creditID, redeemArgs...)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}

	_, _ = s.store.TransitionAccountStatus(ctx, accountID, store.StatusActive, "", store.StatusRateLimited, store.StatusAuthExpired, store.StatusError)
	avail := s.resolveConsumedResetAvailable(ctx, accountID, res)

	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"outcome":                 res.Outcome,
		"windows_reset":           res.WindowsReset,
		"reset_credits_available": avail,
	})
}

func (s *Server) resolveConsumedResetAvailable(ctx context.Context, accountID int64, res *engine.ResetCreditConsumeResult) int {
	if res != nil && res.Usage != nil && res.Usage.ResetCreditsAvailable != nil {
		return *res.Usage.ResetCreditsAvailable
	}
	view, err := s.store.GetAccountViewByID(ctx, accountID)
	if err == nil && view != nil {
		return view.ResetCreditsAvailable
	}
	return 0
}

func respondControlReadError(c *gin.Context, err error) {
	if isBodyTooLargeError(err) {
		hubhttp.RespondError(c, http.StatusRequestEntityTooLarge, "payload_too_large", "Request body exceeds maximum size / 请求体超出大小上限")
		return
	}
	hubhttp.RespondError(c, http.StatusBadRequest, "invalid_json", "Failed to read request body / 读取请求体失败")
}

func bindOptionalJSON(c *gin.Context, dst any) bool {
	if c.Request.Body == nil {
		return true
	}
	raw, err := readControlBody(c)
	if err != nil {
		respondControlReadError(c, err)
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return true
	}
	if err := json.Unmarshal(trimmed, dst); err != nil && !errors.Is(err, io.EOF) {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_json", "Invalid JSON payload / JSON 格式错误")
		return false
	}
	return true
}
