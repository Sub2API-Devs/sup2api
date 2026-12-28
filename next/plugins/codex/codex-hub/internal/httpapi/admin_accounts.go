package httpapi

import (
	"bytes"
	"cmp"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/authz"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
)

const (
	defaultAccountsPageSize = 50
	maxAccountsPageSize     = 500
	maxSummaryKeysBatch     = 1000
)

type accountDTO struct {
	store.AccountView
	TelemetryOnline   bool `json:"telemetry_online"`
	TelemetrySessions int  `json:"telemetry_sessions"`
}

type importAccountRequest struct {
	oauthCommonFields
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresAt    int64  `json:"expires_at"`
	AuthType     string `json:"auth_type"`
}

func (s *Server) enrichAccountView(v store.AccountView, p *authz.Principal) accountDTO {
	if p != nil && p.Kind == authz.PrincipalSession && p.Role == store.RoleViewer {
		v = v.WithoutAPIKey()
	}
	ts := s.eng.AccountTelemetryStatus(v.ID)
	online := !strings.EqualFold(v.Status, store.StatusDisabled) && (ts.TelemetryActive || ts.ActiveSessions > 0)
	return accountDTO{
		AccountView:       v,
		TelemetryOnline:   online,
		TelemetrySessions: ts.ActiveSessions,
	}
}

func (s *Server) handleListAccounts(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	page := parsePositiveIntQuery(c, "page", 1)
	pageSize := min(parsePositiveIntQuery(c, "page_size", defaultAccountsPageSize), maxAccountsPageSize)
	statusFilter := strings.TrimSpace(c.Query("status"))
	if strings.EqualFold(statusFilter, "all") {
		statusFilter = ""
	}
	planFilter := strings.TrimSpace(c.Query("plan_type"))
	if strings.EqualFold(planFilter, "all") {
		planFilter = ""
	}

	views, total, err := s.store.ListAccounts(c.Request.Context(), store.ListAccountsFilter{
		Page:     page,
		PageSize: pageSize,
		Search:   strings.TrimSpace(c.Query("search")),
		Status:   statusFilter,
		PlanType: planFilter,
	})
	if err != nil {
		s.respondEngineError(c, err)
		return
	}

	items := make([]accountDTO, 0, len(views))
	for _, v := range views {
		items = append(items, s.enrichAccountView(v, p))
	}
	respondData(c, http.StatusOK, gin.H{
		"items":     items,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
	})
}

func (s *Server) handleImportAccount(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	var req importAccountRequest
	if !bindRequiredJSON(c, &req) {
		return
	}
	req.AccessToken = strings.TrimSpace(req.AccessToken)
	req.RefreshToken = strings.TrimSpace(req.RefreshToken)
	req.IDToken = strings.TrimSpace(req.IDToken)
	if req.AccessToken == "" {
		respondError(c, http.StatusBadRequest, "missing_access_token", "access_token is required / access_token 不能为空")
		return
	}

	ctx := c.Request.Context()
	commonIn, name, ok := s.prepareOAuthCommonInput(ctx, c, req.oauthCommonFields)
	if !ok {
		return
	}
	if commonIn.InstallationID != "" && !engine.IsValidUUIDv4(commonIn.InstallationID) {
		respondError(c, http.StatusBadRequest, "invalid_installation_id", "installation_id must be a valid UUID v4 / installation_id 必须是有效的 UUID v4")
		return
	}
	if !paramoverride.ValidHeaderValue(commonIn.UserAgent) || !paramoverride.ValidHeaderValue(commonIn.Originator) {
		respondError(c, http.StatusBadRequest, "invalid_header_value", "user_agent and originator must not contain control characters / 客户端头不能包含控制字符")
		return
	}

	existingID, prevChatGPTID := s.lookupPreviousAccountIdentity(ctx, commonIn.AccountID, commonIn.AccountAPIKey)
	jwtID := parseImportedJWTClaims(req.IDToken, req.AccessToken)
	expiresAt := cmp.Or(req.ExpiresAt, jwtID.ExpiresAt)
	subUntil := parseOptionalRFC3339UTC(jwtID.SubscriptionActiveUntil)

	var verifiedAt *time.Time
	if jwtID.PlanType != "" || subUntil != nil {
		ts := max(jwtID.IssuedAt, time.Now().Unix())
		utc := time.Unix(ts, 0).UTC()
		verifiedAt = &utc
	}

	authType := engine.NormalizeAccountType(req.AuthType)
	saved, err := s.store.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		AccountID:               commonIn.AccountID,
		AccountAPIKey:           commonIn.AccountAPIKey,
		Name:                    name,
		AuthType:                authType,
		Email:                   jwtID.Email,
		ChatGPTAccountID:        jwtID.AccountID,
		PlanType:                jwtID.PlanType,
		SubscriptionActiveUntil: subUntil,
		SubscriptionVerifiedAt:  verifiedAt,
		InstallationID:          commonIn.InstallationID,
		Originator:              commonIn.Originator,
		UserAgent:               commonIn.UserAgent,
		PinUserAgentVersion:     commonIn.PinUserAgentVersion,
		HasPinUserAgentVersion:  req.PinUserAgentVersion != nil,
		ClearClientIdentity:     req.ClearClientIdentity,
		Tokens: store.TokenPayload{
			AccessToken:  req.AccessToken,
			RefreshToken: req.RefreshToken,
			IDToken:      req.IDToken,
			ExpiresAt:    expiresAt,
			IsFedRAMP:    jwtID.FedRAMP,
		},
		ProxyURL:   commonIn.ProxyURL,
		ClearProxy: commonIn.ClearProxy,
	})
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	s.notifyReauthEngineSync(ctx, existingID, saved.Account.ID, prevChatGPTID, saved.Account.ChatGPTAccountID)

	respondData(c, http.StatusOK, gin.H{
		"account":         s.enrichAccountView(saved.Account, p),
		"account_api_key": saved.AccountAPIKey,
	})
}

func (s *Server) handleGetAccount(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	view, err := s.store.GetAccountViewByID(c.Request.Context(), id)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	if !checkViewKeyHashHeader(c, view) {
		return
	}
	respondData(c, http.StatusOK, s.enrichAccountView(*view, p))
}

func (s *Server) handlePatchAccount(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	rawBody, err := readControlBody(c)
	if err != nil {
		respondControlReadError(c, err)
		return
	}
	patch, ok := s.parseAccountPatchJSON(c, rawBody, false)
	if !ok {
		return
	}
	applyAdminStatusReasonLock(&patch)

	ctx := c.Request.Context()
	if !s.verifyAccountKeyHashHeader(ctx, c, id) {
		return
	}
	updated, err := s.store.UpdateAccountFields(ctx, id, patch)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	if strings.EqualFold(updated.Status, store.StatusDisabled) {
		s.revokeAccountSessions(id)
		s.eng.OnAccountDisabledOrDeleted(ctx, id)
	} else {
		s.eng.OnAccountUpdated(ctx, id)
	}
	respondData(c, http.StatusOK, s.enrichAccountView(*updated, p))
}

type decodedAccountPatchPayload struct {
	Name                  *string  `json:"name"`
	ProxyURL              *string  `json:"proxy_url"`
	ClearProxy            bool     `json:"clear_proxy"`
	InstallationID        *string  `json:"installation_id"`
	Originator            *string  `json:"originator"`
	UserAgent             *string  `json:"user_agent"`
	PinUserAgentVersion   *bool    `json:"pin_user_agent_version"`
	ClearClientIdentity   bool     `json:"clear_client_identity"`
	Status                *string  `json:"status"`
	StatusReason          *string  `json:"status_reason"`
	AutoResetMode         *string  `json:"auto_reset_mode"`
	AutoResetThresholdDir *string  `json:"auto_reset_threshold_dir"`
	AutoResetDays         *float64 `json:"auto_reset_days"`
	AutoCreditsMode       *string  `json:"auto_credits_mode"`
}

func (s *Server) parseAccountPatchJSON(c *gin.Context, rawBody []byte, selfOnly bool) (store.AccountPatch, bool) {
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &rawMap); err != nil || rawMap == nil {
		respondError(c, http.StatusBadRequest, "invalid_json", "Patch body must be a JSON object / 请求体必须是 JSON 对象")
		return store.AccountPatch{}, false
	}

	var decoded decodedAccountPatchPayload
	if err := json.Unmarshal(rawBody, &decoded); err != nil {
		respondError(c, http.StatusBadRequest, "invalid_json", "Invalid field types in account patch / 字段类型错误")
		return store.AccountPatch{}, false
	}
	if decoded.ClearProxy {
		empty := ""
		decoded.ProxyURL = &empty
	}
	if decoded.ClearClientIdentity {
		empty := ""
		pinFalse := false
		decoded.Originator = &empty
		decoded.UserAgent = &empty
		decoded.PinUserAgentVersion = &pinFalse
	}
	if !s.validateAccountPatchPayload(c, &decoded, selfOnly) {
		return store.AccountPatch{}, false
	}

	patch := store.AccountPatch{
		Name:                  decoded.Name,
		ProxyURL:              decoded.ProxyURL,
		InstallationID:        decoded.InstallationID,
		Originator:            decoded.Originator,
		UserAgent:             decoded.UserAgent,
		PinUserAgentVersion:   decoded.PinUserAgentVersion,
		ClearClientIdentity:   decoded.ClearClientIdentity,
		Status:                decoded.Status,
		StatusReason:          decoded.StatusReason,
		AutoResetMode:         decoded.AutoResetMode,
		AutoResetThresholdDir: decoded.AutoResetThresholdDir,
		AutoResetDays:         decoded.AutoResetDays,
		AutoCreditsMode:       decoded.AutoCreditsMode,
	}
	if selfOnly {
		patch.StatusReason = nil
		if patch.Status != nil && *patch.Status == store.StatusActive {
			empty := ""
			patch.StatusReason = &empty
		}
	}
	if rawDays, hasDays := rawMap["auto_reset_days"]; hasDays && bytes.Equal(bytes.TrimSpace(rawDays), []byte("null")) {
		patch.ClearAutoResetDays = true
		patch.AutoResetDays = nil
	}
	return patch, true
}

func (s *Server) validateAccountPatchPayload(c *gin.Context, decoded *decodedAccountPatchPayload, selfOnly bool) bool {
	if decoded.ProxyURL != nil && strings.TrimSpace(*decoded.ProxyURL) != "" {
		if err := crypto.ValidateProxyURLPolicy(*decoded.ProxyURL, s != nil && s.allowPrivateProxy); err != nil {
			respondError(c, http.StatusBadRequest, "invalid_proxy_url", ensureBilingual(err.Error(), "代理地址格式无效"))
			return false
		}
	}
	if decoded.InstallationID != nil {
		inst := strings.TrimSpace(*decoded.InstallationID)
		if inst != "" && (!paramoverride.ValidHeaderValue(inst) || !engine.IsValidUUIDv4(inst)) {
			respondError(c, http.StatusBadRequest, "invalid_installation_id", "installation_id must be a valid UUID v4 / installation_id 必须是有效的 UUID v4")
			return false
		}
		decoded.InstallationID = &inst
	}
	if decoded.Originator != nil && !paramoverride.ValidHeaderValue(*decoded.Originator) {
		respondError(c, http.StatusBadRequest, "invalid_originator", "originator must not contain control characters / originator 不能包含控制字符")
		return false
	}
	if decoded.UserAgent != nil && !paramoverride.ValidHeaderValue(*decoded.UserAgent) {
		respondError(c, http.StatusBadRequest, "invalid_user_agent", "user_agent must not contain control characters / user_agent 不能包含控制字符")
		return false
	}
	if decoded.Status != nil && !normalizePatchAccountStatus(c, decoded, selfOnly) {
		return false
	}
	if decoded.AutoResetDays != nil && (*decoded.AutoResetDays < 0 || *decoded.AutoResetDays > 7) {
		respondError(c, http.StatusBadRequest, "invalid_auto_reset_days", "auto_reset_days must be between 0 and 7 / auto_reset_days 必须在 0 到 7 之间")
		return false
	}
	return true
}

func normalizePatchAccountStatus(c *gin.Context, decoded *decodedAccountPatchPayload, selfOnly bool) bool {
	st := strings.ToLower(strings.TrimSpace(*decoded.Status))
	if selfOnly {
		if st != store.StatusActive && st != store.StatusDisabled {
			respondError(c, http.StatusBadRequest, "invalid_status", "Self account status must be active or disabled / 单号状态仅支持 active 或 disabled")
			return false
		}
		decoded.Status = &st
		return true
	}
	switch st {
	case store.StatusActive, store.StatusDisabled, store.StatusRateLimited, store.StatusAuthExpired, store.StatusError:
		decoded.Status = &st
		return true
	default:
		respondError(c, http.StatusBadRequest, "invalid_status", "Unsupported account status / 不支持的账号状态")
		return false
	}
}
