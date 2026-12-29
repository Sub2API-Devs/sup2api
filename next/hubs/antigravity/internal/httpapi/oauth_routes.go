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
	targetID, ok := s.resolveOnboardingTarget(c, req.AccountID, req.RemoteAccountID, req.AccountAPIKey)
	if !ok {
		return
	}
	if !s.validateOnboardingProxyInput(c, req.ProxyURL, req.ClearProxy, targetID) {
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
	targetID, ok := s.resolveOnboardingTarget(c, req.AccountID, req.RemoteAccountID, req.AccountAPIKey)
	if !ok {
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
	targetID, ok := s.resolveOnboardingTarget(c, req.AccountID, req.RemoteAccountID, req.AccountAPIKey)
	if !ok {
		return
	}
	if !s.validateOnboardingProxyInput(c, req.ProxyURL, req.ClearProxy, targetID) {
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

// resolveOnboardingTarget returns the existing account a request is about, or 0 for a new one. The account may be named
// by its key alone, and needs its own proxy from the first request on all the same.
func (s *Server) resolveOnboardingTarget(c *gin.Context, accountID, remoteAccountID int64, accountAPIKey string) (int64, bool) {
	if accountID > 0 && remoteAccountID > 0 && accountID != remoteAccountID {
		hubhttp.RespondError(c, http.StatusBadRequest, "account_mismatch", "account_id and remote_account_id differ / account_id 与 remote_account_id 不一致")
		return 0, false
	}
	id, err := s.store.ResolveAccountTarget(c.Request.Context(), cmp.Or(accountID, remoteAccountID), accountAPIKey)
	if err != nil {
		s.respondControlError(c, err)
		return 0, false
	}
	if id > 0 && !s.verifyTargetAccountKeyHash(c, id) {
		return 0, false
	}
	return id, true
}

func (s *Server) validateOnboardingProxyInput(c *gin.Context, proxyURL string, clearProxy bool, accountID int64) bool {
	trimmed := strings.TrimSpace(proxyURL)
	if trimmed != "" {
		if err := crypto.ValidateProxyURLPolicy(trimmed, s.allowPrivateProxy); err != nil {
			hubhttp.RespondError(c, http.StatusBadRequest, "invalid_proxy_url", hubhttp.EnsureBilingual(err.Error(), "代理地址校验失败"))
			return false
		}
		return true
	}
	if s.eng.Settings().RequireProxy && (clearProxy || accountID <= 0) {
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
	saved, err := s.saveOnboarded(ctx, store.UpsertAccountInput{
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
	dto := s.newDTOEnricher(ctx).toDTO(saved.Account.WithoutAPIKey())
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"account":         dto,
		"account_api_key": saved.AccountAPIKey,
	})
}

// saveOnboarded stores an authorization. A Google account the Hub already has is authorized again instead of added
// twice: two entries would use up one quota and rotate each other's refresh token.
func (s *Server) saveOnboarded(ctx context.Context, in store.UpsertAccountInput) (*store.AccountWithKey, error) {
	s.onboardMu.Lock()
	defer s.onboardMu.Unlock()
	if in.AccountID <= 0 {
		id, err := s.store.FindAccountBySubject(ctx, in.SubjectID)
		if err != nil {
			return nil, err
		}
		in.AccountID = id
	}
	if in.AccountID <= 0 {
		defer s.eng.InvalidatePeerCache()
		return s.store.CreateOrUpdateOAuthAccount(ctx, in)
	}
	var saved *store.AccountWithKey
	err := s.eng.ChangeAccount(in.AccountID, engine.CredentialsUpdated, func() (bool, error) {
		var err error
		saved, err = s.store.CreateOrUpdateOAuthAccount(ctx, in)
		return err == nil, err
	})
	return saved, err
}
