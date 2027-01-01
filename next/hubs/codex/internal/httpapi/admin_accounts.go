package httpapi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

const (
	defaultAccountsPageSize = 50
	maxAccountsPageSize     = 500
)

type accountDTO struct {
	store.AccountView
	TelemetryOnline   bool   `json:"telemetry_online"`
	TelemetrySessions int    `json:"telemetry_sessions"`
	EffectiveTimezone string `json:"effective_timezone"`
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
	online := ts.TelemetryActive || ts.ActiveSessions > 0
	return accountDTO{
		AccountView:       v,
		TelemetryOnline:   online,
		TelemetrySessions: ts.ActiveSessions,
		EffectiveTimezone: s.eng.EffectiveTimezone(engine.TimezoneChoice{Setting: v.Timezone, HasProxy: v.HasProxy, ProxyZone: v.ProxyTimezone}).String(),
	}
}

func (s *Server) handleListAccounts(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	page := hubhttp.PositiveQuery(c, "page", 1)
	pageSize := min(hubhttp.PositiveQuery(c, "page_size", defaultAccountsPageSize), maxAccountsPageSize)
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
	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"items":     items,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
	})
}

func (s *Server) handleImportAccount(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	var req importAccountRequest
	if !hubhttp.BindRequiredJSON(c, &req) {
		return
	}
	req.AccessToken = strings.TrimSpace(req.AccessToken)
	req.RefreshToken = strings.TrimSpace(req.RefreshToken)
	req.IDToken = strings.TrimSpace(req.IDToken)
	if req.AccessToken == "" {
		hubhttp.RespondError(c, http.StatusBadRequest, "missing_access_token", "access_token is required / access_token 不能为空")
		return
	}

	ctx := c.Request.Context()
	commonIn, name, ok := s.prepareOAuthCommonInput(ctx, c, req.oauthCommonFields)
	if !ok {
		return
	}
	// An account authorized again has its present proxy in commonIn.
	if !s.allowWithoutProxy(c, commonIn.ProxyURL, msgProxyNotGiven) {
		return
	}
	if commonIn.InstallationID != "" && !engine.IsValidUUIDv4(commonIn.InstallationID) {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_installation_id", "installation_id must be a valid UUID v4 / installation_id 必须是有效的 UUID v4")
		return
	}
	if !paramoverride.ValidHeaderValue(commonIn.UserAgent) || !paramoverride.ValidHeaderValue(commonIn.Originator) {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_header_value", "user_agent and originator must not contain control characters / 客户端头不能包含控制字符")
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
		ProxyURL:      commonIn.ProxyURL,
		ClearProxy:    commonIn.ClearProxy,
		TelemetryMode: strings.TrimSpace(req.TelemetryMode),
	})
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	s.notifyReauthEngineSync(ctx, existingID, saved.Account.ID, prevChatGPTID, saved.Account.ChatGPTAccountID)

	hubhttp.RespondData(c, http.StatusOK, gin.H{
		"account":         s.enrichAccountView(saved.Account, p),
		"account_api_key": saved.AccountAPIKey,
	})
}

func (s *Server) handleGetAccount(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	id, ok := hubhttp.IDParam(c)
	if !ok {
		return
	}
	view, err := s.store.GetAccountViewByID(c.Request.Context(), id)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	if !hubhttp.CheckVerifyKeyHash(c, identity.CodexIdentity, view.AccountAPIKey) {
		return
	}
	hubhttp.RespondData(c, http.StatusOK, s.enrichAccountView(*view, p))
}

func (s *Server) handlePatchAccount(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	id, ok := hubhttp.IDParam(c)
	if !ok {
		return
	}
	rawBody, ok := hubhttp.ReadControlBody(c)
	if !ok {
		return
	}
	patch, ok := s.parseAccountPatchJSON(c, rawBody)
	if !ok {
		return
	}

	ctx := c.Request.Context()
	if !s.verifyAccountKeyHashHeader(ctx, c, id) {
		return
	}
	updated, err := s.applyAccountPatchAndNotify(ctx, id, patch)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	hubhttp.RespondData(c, http.StatusOK, s.enrichAccountView(*updated, p))
}

func sameOutboundIdentityAndProxy(a, b *engine.AccountRuntimeInfo) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.TrimSpace(a.ProxyURL) == strings.TrimSpace(b.ProxyURL) &&
		strings.TrimSpace(a.InstallationID) == strings.TrimSpace(b.InstallationID) &&
		strings.TrimSpace(a.Originator) == strings.TrimSpace(b.Originator) &&
		strings.TrimSpace(a.UserAgent) == strings.TrimSpace(b.UserAgent) &&
		a.PinUserAgentVersion == b.PinUserAgentVersion
}

func (s *Server) applyAccountPatchAndNotify(ctx context.Context, id int64, patch store.AccountPatch) (*store.AccountView, error) {
	var prev *engine.AccountRuntimeInfo
	touchesIdentity := patch.TouchesTransportOrIdentity()
	if touchesIdentity && s.backend != nil {
		prev, _ = s.backend.GetAccount(ctx, id)
	}
	updated, err := s.store.UpdateAccountFields(ctx, id, patch)
	if err != nil {
		return nil, err
	}
	resetRuntime := touchesIdentity
	if touchesIdentity && prev != nil && s.backend != nil {
		if after, aErr := s.backend.GetAccount(ctx, id); aErr == nil && sameOutboundIdentityAndProxy(prev, after) {
			resetRuntime = false
		}
	}
	if resetRuntime {
		s.eng.OnAccountUpdated(ctx, id)
	} else {
		s.eng.OnAccountPolicyUpdated(ctx, id)
	}
	return updated, nil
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
	AutoResetMode         *string  `json:"auto_reset_mode"`
	AutoResetThresholdDir *string  `json:"auto_reset_threshold_dir"`
	AutoResetDays         *float64 `json:"auto_reset_days"`
	AutoCreditsMode       *string  `json:"auto_credits_mode"`
	TelemetryMode         *string  `json:"telemetry_mode"`
	Timezone              *string  `json:"timezone"`
}

// parseAccountPatchJSON decodes an account PATCH body. Unknown fields are ignored, among them the status
// that codex plugins up to 0.9.6 still send: the calling gateway owns account enablement.
func (s *Server) parseAccountPatchJSON(c *gin.Context, rawBody []byte) (store.AccountPatch, bool) {
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &rawMap); err != nil || rawMap == nil {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_json", "Patch body must be a JSON object / 请求体必须是 JSON 对象")
		return store.AccountPatch{}, false
	}

	var decoded decodedAccountPatchPayload
	if err := json.Unmarshal(rawBody, &decoded); err != nil {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_json", "Invalid field types in account patch / 字段类型错误")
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
	if !s.validateAccountPatchPayload(c, &decoded) {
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
		AutoResetMode:         decoded.AutoResetMode,
		AutoResetThresholdDir: decoded.AutoResetThresholdDir,
		AutoResetDays:         decoded.AutoResetDays,
		AutoCreditsMode:       decoded.AutoCreditsMode,
		TelemetryMode:         decoded.TelemetryMode,
		Timezone:              decoded.Timezone,
	}
	if rawDays, hasDays := rawMap["auto_reset_days"]; hasDays && bytes.Equal(bytes.TrimSpace(rawDays), []byte("null")) {
		patch.ClearAutoResetDays = true
		patch.AutoResetDays = nil
	}
	return patch, true
}

func (s *Server) validateAccountPatchPayload(c *gin.Context, decoded *decodedAccountPatchPayload) bool {
	if decoded.ProxyURL != nil && !s.allowWithoutProxy(c, *decoded.ProxyURL, msgProxyNotRemovable) {
		return false
	}
	if decoded.ProxyURL != nil && strings.TrimSpace(*decoded.ProxyURL) != "" {
		if err := crypto.ValidateProxyURLPolicy(*decoded.ProxyURL, s != nil && s.allowPrivateProxy); err != nil {
			hubhttp.RespondError(c, http.StatusBadRequest, "invalid_proxy_url", hubhttp.EnsureBilingual(err.Error(), "代理地址格式无效"))
			return false
		}
	}
	if decoded.InstallationID != nil {
		inst := strings.TrimSpace(*decoded.InstallationID)
		if inst != "" && (!paramoverride.ValidHeaderValue(inst) || !engine.IsValidUUIDv4(inst)) {
			hubhttp.RespondError(c, http.StatusBadRequest, "invalid_installation_id", "installation_id must be a valid UUID v4 / installation_id 必须是有效的 UUID v4")
			return false
		}
		decoded.InstallationID = &inst
	}
	if decoded.Originator != nil && !paramoverride.ValidHeaderValue(*decoded.Originator) {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_originator", "originator must not contain control characters / originator 不能包含控制字符")
		return false
	}
	if decoded.UserAgent != nil && !paramoverride.ValidHeaderValue(*decoded.UserAgent) {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_user_agent", "user_agent must not contain control characters / user_agent 不能包含控制字符")
		return false
	}
	if decoded.Timezone != nil {
		tz := strings.TrimSpace(*decoded.Timezone)
		if !engine.IsAccountTimezone(tz) {
			hubhttp.RespondError(c, http.StatusBadRequest, "invalid_timezone", "timezone must be proxy, global or an IANA time zone name such as Asia/Shanghai / timezone 必须是 proxy、global 或 IANA 时区名，例如 Asia/Shanghai")
			return false
		}
		decoded.Timezone = &tz
	}
	if decoded.AutoResetDays != nil && (*decoded.AutoResetDays < 0 || *decoded.AutoResetDays > 7) {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_auto_reset_days", "auto_reset_days must be between 0 and 7 / auto_reset_days 必须在 0 到 7 之间")
		return false
	}
	return true
}
