package httpapi

import (
	"cmp"
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

type oauthStartRequest struct {
	Name            string `json:"name"`
	ProxyURL        string `json:"proxy_url"`
	ClearProxy      bool   `json:"clear_proxy"`
	AccountID       int64  `json:"account_id"`
	RemoteAccountID int64  `json:"remote_account_id"`
	AccountAPIKey   string `json:"account_api_key"`
	RedirectURI     string `json:"redirect_uri"`
}

type oauthExchangeRequest struct {
	SessionID       string `json:"session_id"`
	CallbackURL     string `json:"callback_url"`
	Name            string `json:"name"`
	ProxyURL        string `json:"proxy_url"`
	ClearProxy      bool   `json:"clear_proxy"`
	AccountID       int64  `json:"account_id"`
	RemoteAccountID int64  `json:"remote_account_id"`
	AccountAPIKey   string `json:"account_api_key"`
}

type importAccountRequest struct {
	RawInput        string `json:"raw_input"`
	RefreshToken    string `json:"refresh_token"`
	AccessToken     string `json:"access_token"`
	Email           string `json:"email"`
	Name            string `json:"name"`
	ProxyURL        string `json:"proxy_url"`
	ClearProxy      bool   `json:"clear_proxy"`
	AccountID       int64  `json:"account_id"`
	RemoteAccountID int64  `json:"remote_account_id"`
	AccountAPIKey   string `json:"account_api_key"`
}

func (s *Server) handleOAuthGoogleStart(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	var req oauthStartRequest
	if !bindOptionalJSON(c, &req) {
		return
	}
	targetID := cmp.Or(req.AccountID, req.RemoteAccountID)
	if targetID > 0 && !s.verifyTargetAccountKeyHash(c, targetID) {
		return
	}
	if !s.validateOnboardingProxyInput(c, req.ProxyURL, req.ClearProxy, targetID, req.AccountAPIKey) {
		return
	}
	res, err := s.eng.StartGoogleOAuth(c.Request.Context(), engine.OAuthStartInput{
		Name:          req.Name,
		ProxyURL:      req.ProxyURL,
		ClearProxy:    req.ClearProxy,
		AccountID:     targetID,
		AccountAPIKey: req.AccountAPIKey,
		RedirectURI:   req.RedirectURI,
	})
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, res)
}

func (s *Server) handleOAuthGoogleExchange(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	var req oauthExchangeRequest
	if !bindRequiredJSON(c, &req) {
		return
	}
	targetID := cmp.Or(req.AccountID, req.RemoteAccountID)
	if targetID > 0 && !s.verifyTargetAccountKeyHash(c, targetID) {
		return
	}
	if strings.TrimSpace(req.ProxyURL) != "" {
		if err := crypto.ValidateProxyURLPolicy(req.ProxyURL, s.allowPrivateProxy); err != nil {
			hubhttp.RespondError(c, http.StatusBadRequest, "invalid_proxy_url", hubhttp.EnsureBilingual(err.Error(), "代理地址校验失败"))
			return
		}
	}
	verifyHashHeader := c.GetHeader(identity.Identity.HeaderVerifyKeyHash())
	onboarded, err := s.eng.ExchangeGoogleOAuth(c.Request.Context(), engine.OAuthExchangeInput{
		SessionID:     req.SessionID,
		CallbackURL:   req.CallbackURL,
		Name:          req.Name,
		ProxyURL:      req.ProxyURL,
		ClearProxy:    req.ClearProxy,
		AccountID:     targetID,
		AccountAPIKey: req.AccountAPIKey,
		VerifyTargetAccount: func(ctx context.Context, resolvedID int64) error {
			return s.checkTargetAccountKeyHashErr(ctx, verifyHashHeader, resolvedID)
		},
	})
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	s.persistOnboardedAndRespond(c, onboarded)
}

func (s *Server) handleImportAccount(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	var req importAccountRequest
	if !bindRequiredJSON(c, &req) {
		return
	}
	targetID := cmp.Or(req.AccountID, req.RemoteAccountID)
	if targetID > 0 && !s.verifyTargetAccountKeyHash(c, targetID) {
		return
	}
	if !s.validateOnboardingProxyInput(c, req.ProxyURL, req.ClearProxy, targetID, req.AccountAPIKey) {
		return
	}
	onboarded, err := s.eng.ImportAccount(c.Request.Context(), engine.ImportAccountInput{
		RawInput:      req.RawInput,
		RefreshToken:  req.RefreshToken,
		AccessToken:   req.AccessToken,
		Email:         req.Email,
		Name:          req.Name,
		ProxyURL:      req.ProxyURL,
		ClearProxy:    req.ClearProxy,
		AccountID:     targetID,
		AccountAPIKey: req.AccountAPIKey,
	})
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	s.persistOnboardedAndRespond(c, onboarded)
}

func (s *Server) validateOnboardingProxyInput(c *gin.Context, proxyURL string, clearProxy bool, accountID int64, accountAPIKey string) bool {
	trimmed := strings.TrimSpace(proxyURL)
	if trimmed != "" {
		if err := crypto.ValidateProxyURLPolicy(trimmed, s.allowPrivateProxy); err != nil {
			hubhttp.RespondError(c, http.StatusBadRequest, "invalid_proxy_url", hubhttp.EnsureBilingual(err.Error(), "代理地址校验失败"))
			return false
		}
		return true
	}
	isNew := accountID <= 0 && strings.TrimSpace(accountAPIKey) == ""
	if s.eng.Settings().RequireProxy && (clearProxy || isNew) {
		hubhttp.RespondError(c, http.StatusBadRequest, "proxy_required", "Account proxy is required by hub policy / 防封策略要求配置独立代理")
		return false
	}
	return true
}

func (s *Server) persistOnboardedAndRespond(c *gin.Context, data *engine.OnboardedAccountData) {
	if data.AccountID > 0 && !s.verifyTargetAccountKeyHash(c, data.AccountID) {
		return
	}
	ctx := c.Request.Context()
	var expUnix int64
	if !data.Tokens.ExpiresAt.IsZero() {
		expUnix = data.Tokens.ExpiresAt.Unix()
	}
	saved, err := s.store.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		AccountID:     data.AccountID,
		AccountAPIKey: data.AccountAPIKey,
		Name:          data.Name,
		AuthType:      data.AuthType,
		Email:         data.Email,
		AccountProfile: store.AccountProfile{
			SubjectID: data.SubjectID,
			PlanType:  data.PlanType,
			PlanLabel: data.PlanLabel,
			ProjectID: data.ProjectID,
		},
		Tokens: store.TokenPayload{
			AccessToken:  data.Tokens.AccessToken,
			RefreshToken: data.Tokens.RefreshToken,
			TokenType:    data.Tokens.TokenType,
			Scope:        data.Tokens.Scope,
			ExpiresAt:    expUnix,
		},
		ProxyURL:     data.ProxyURL,
		ClearProxy:   data.ClearProxy,
		VerifyURL:    data.VerifyURL,
		Status:       data.Status,
		StatusReason: data.StatusReason,
		EgressJSON:   data.EgressJSON,
	})
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	s.eng.OnAccountCredentialsUpdated(saved.Account.ID)
	dto := s.newDTOEnricher(ctx).toDTO(saved.Account.WithoutAPIKey())
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"account":         dto,
		"account_api_key": saved.AccountAPIKey,
	})
}
