package httpapi

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

const (
	oauthMetaFlowKey = "oauth_meta_flow"
	oauthMetaTTL     = 30 * time.Minute
)

type oauthCommonFields struct {
	Name                string `json:"name"`
	ProxyURL            string `json:"proxy_url"`
	ClearProxy          bool   `json:"clear_proxy"`
	Originator          string `json:"originator"`
	UserAgent           string `json:"user_agent"`
	PinUserAgentVersion *bool  `json:"pin_user_agent_version"`
	ClearClientIdentity bool   `json:"clear_client_identity"`
	TelemetryMode       string `json:"telemetry_mode"`
	InstallationID      string `json:"installation_id"`
	AccountID           int64  `json:"account_id"`
	RemoteAccountID     int64  `json:"remote_account_id"`
	AccountAPIKey       string `json:"account_api_key"`
}

type oauthExchangeRequest struct {
	oauthCommonFields
	SessionID   string `json:"session_id"`
	CallbackURL string `json:"callback_url"`
}

type devicePollRequest struct {
	oauthCommonFields
	SessionID string `json:"session_id"`
}

func (s *Server) registerOAuthRoutes(api *hubhttp.API) {
	for path, handler := range map[string]gin.HandlerFunc{
		"/codex/start": s.handleOAuthCodexStart, "/codex/exchange": s.handleOAuthCodexExchange,
		"/device/start": s.handleOAuthDeviceStart, "/device/poll": s.handleOAuthDevicePoll,
	} {
		api.Allow(http.MethodPost, "/oauth"+path, authz.ResourceOAuth, authz.ActionWrite, handler)
	}
}

func (s *Server) handleOAuthCodexStart(c *gin.Context) {
	var req oauthCommonFields
	if !hubhttp.BindJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()
	startIn, name, ok := s.prepareOAuthCommonInput(ctx, c, req)
	if !ok {
		return
	}
	res, err := s.eng.StartCodexOAuth(ctx, startIn)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	s.saveOAuthFlowMeta(ctx, res.SessionID, oauthFlowMeta{
		Name:                name,
		ClearClientIdentity: req.ClearClientIdentity,
		PinUserAgentVersion: req.PinUserAgentVersion,
		TelemetryMode:       strings.TrimSpace(req.TelemetryMode),
	})
	hubhttp.RespondData(c, http.StatusOK, res)
}

func (s *Server) handleOAuthCodexExchange(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	var req oauthExchangeRequest
	if !hubhttp.BindRequiredJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()
	savedMeta := s.peekOAuthFlowMeta(ctx, req.SessionID)
	req.ClearClientIdentity = req.ClearClientIdentity || savedMeta.ClearClientIdentity
	if req.PinUserAgentVersion == nil && savedMeta.PinUserAgentVersion != nil {
		req.PinUserAgentVersion = savedMeta.PinUserAgentVersion
	}
	if strings.TrimSpace(req.TelemetryMode) == "" && savedMeta.TelemetryMode != "" {
		req.TelemetryMode = savedMeta.TelemetryMode
	}

	commonIn, name, ok := s.prepareOAuthCommonInput(ctx, c, req.oauthCommonFields)
	if !ok {
		return
	}

	payload, err := s.eng.ExchangeCodexOAuth(ctx, engine.CodexOAuthExchangeInput{
		SessionID:           strings.TrimSpace(req.SessionID),
		CallbackURL:         strings.TrimSpace(req.CallbackURL),
		ProxyURL:            commonIn.ProxyURL,
		ClearProxy:          commonIn.ClearProxy,
		AccountID:           commonIn.AccountID,
		AccountAPIKey:       commonIn.AccountAPIKey,
		InstallationID:      commonIn.InstallationID,
		UserAgent:           commonIn.UserAgent,
		Originator:          commonIn.Originator,
		PinUserAgentVersion: commonIn.PinUserAgentVersion,
	})
	if err != nil {
		s.respondEngineError(c, err)
		return
	}

	s.deleteOAuthFlowMeta(ctx, req.SessionID)
	if req.ClearClientIdentity {
		payload.Originator = ""
		payload.UserAgent = ""
		payload.PinUserAgentVersion = false
	}
	resolvedName := strings.TrimSpace(name)
	if resolvedName == "" {
		resolvedName = savedMeta.Name
	}
	saved, err := s.persistAuthorizedAccount(ctx, payload, resolvedName, req.ClearClientIdentity, req.PinUserAgentVersion, req.TelemetryMode)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"account":         s.enrichAccountView(saved.Account, p),
		"account_api_key": saved.AccountAPIKey,
	})
}

func (s *Server) handleOAuthDeviceStart(c *gin.Context) {
	var req oauthCommonFields
	if !hubhttp.BindJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()
	startIn, name, ok := s.prepareOAuthCommonInput(ctx, c, req)
	if !ok {
		return
	}
	res, err := s.eng.StartDeviceOAuth(ctx, startIn)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	s.saveOAuthFlowMeta(ctx, res.SessionID, oauthFlowMeta{
		Name:                name,
		ClearClientIdentity: req.ClearClientIdentity,
		PinUserAgentVersion: req.PinUserAgentVersion,
		TelemetryMode:       strings.TrimSpace(req.TelemetryMode),
	})
	hubhttp.RespondData(c, http.StatusOK, res)
}

func (s *Server) handleOAuthDevicePoll(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	var req devicePollRequest
	if !hubhttp.BindRequiredJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()
	savedMeta := s.peekOAuthFlowMeta(ctx, req.SessionID)
	req.ClearClientIdentity = req.ClearClientIdentity || savedMeta.ClearClientIdentity
	if req.PinUserAgentVersion == nil && savedMeta.PinUserAgentVersion != nil {
		req.PinUserAgentVersion = savedMeta.PinUserAgentVersion
	}
	if strings.TrimSpace(req.TelemetryMode) == "" && savedMeta.TelemetryMode != "" {
		req.TelemetryMode = savedMeta.TelemetryMode
	}

	commonIn, name, ok := s.prepareOAuthCommonInput(ctx, c, req.oauthCommonFields)
	if !ok {
		return
	}

	res, err := s.eng.PollDeviceOAuth(ctx, engine.DeviceOAuthPollInput{
		SessionID:           strings.TrimSpace(req.SessionID),
		ProxyURL:            commonIn.ProxyURL,
		ClearProxy:          commonIn.ClearProxy,
		AccountID:           commonIn.AccountID,
		AccountAPIKey:       commonIn.AccountAPIKey,
		InstallationID:      commonIn.InstallationID,
		UserAgent:           commonIn.UserAgent,
		Originator:          commonIn.Originator,
		PinUserAgentVersion: commonIn.PinUserAgentVersion,
	})
	if err != nil {
		s.respondEngineError(c, err)
		return
	}

	if res.Status != engine.DevicePollDone || res.Account == nil {
		out := gin.H{"status": res.Status}
		if res.Interval > 0 {
			out["interval"] = res.Interval
		}
		if res.Message != "" {
			out["message"] = hubhttp.EnsureBilingual(res.Message, "设备码授权失败")
		}
		hubhttp.RespondData(c, http.StatusOK, out)
		return
	}

	s.deleteOAuthFlowMeta(ctx, req.SessionID)
	if req.ClearClientIdentity {
		res.Account.Originator = ""
		res.Account.UserAgent = ""
		res.Account.PinUserAgentVersion = false
	}
	resolvedName := strings.TrimSpace(name)
	if resolvedName == "" {
		resolvedName = savedMeta.Name
	}
	saved, err := s.persistAuthorizedAccount(ctx, res.Account, resolvedName, req.ClearClientIdentity, req.PinUserAgentVersion, req.TelemetryMode)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"status":          engine.DevicePollDone,
		"account":         s.enrichAccountView(saved.Account, p),
		"account_api_key": saved.AccountAPIKey,
	})
}
