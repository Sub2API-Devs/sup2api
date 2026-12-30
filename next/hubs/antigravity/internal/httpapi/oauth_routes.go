package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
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
	var req oauthStartRequest
	if !hubhttp.BindJSON(c, &req) {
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
	})
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, res)
}

func (s *Server) handleOAuthGoogleExchange(c *gin.Context) {
	var req oauthExchangeRequest
	if !hubhttp.BindRequiredJSON(c, &req) {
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
	var req importAccountRequest
	if !hubhttp.BindRequiredJSON(c, &req) {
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
	id, ok := hubhttp.ResolveReauthTarget(c, s.store, accountAPIKey, accountID, remoteAccountID)
	if !ok {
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
	// Google has already replaced the former credentials, so these are stored even when the caller has hung up.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 15*time.Second)
	defer cancel()
	if err := s.checkTargetAccountKeyHashErr(saveCtx, c.GetHeader(identity.Identity.HeaderVerifyKeyHash()), data.AccountID); err != nil {
		s.respondControlError(c, err)
		return
	}
	var expUnix int64
	if !data.Tokens.ExpiresAt.IsZero() {
		expUnix = data.Tokens.ExpiresAt.Unix()
	}
	saved, err := s.saveOnboarded(saveCtx, data.EmailVerified, store.UpsertAccountInput{
		AccountID:     data.AccountID,
		AccountAPIKey: data.AccountAPIKey,
		Name:          data.Name,
		AuthType:      data.AuthType,
		Email:         data.Email,
		AccountProfile: store.AccountProfile{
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
	})
	if err != nil {
		s.respondControlError(c, err)
		return
	}
	dto := s.newDTOEnricher(saveCtx).toDTO(saved.Account.WithoutAPIKey())
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"account":         dto,
		"account_api_key": saved.AccountAPIKey,
	})
}

// saveOnboarded stores an authorization. A Google account the Hub already has is authorized again instead of added
// twice: two entries would use up one quota and rotate each other's refresh token. An email that Google did not confirm
// finds no account, or whoever imports a token could replace the credentials of any.
func (s *Server) saveOnboarded(ctx context.Context, emailVerified bool, in store.UpsertAccountInput) (*store.AccountWithKey, error) {
	s.onboardMu.Lock()
	defer s.onboardMu.Unlock()
	if in.AccountID <= 0 {
		id, err := s.store.FindAccountBySubject(ctx, in.SubjectID)
		if err != nil {
			return nil, err
		}
		if id == 0 && emailVerified {
			id, err = s.store.FindAccountByEmail(ctx, in.Email)
		}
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
