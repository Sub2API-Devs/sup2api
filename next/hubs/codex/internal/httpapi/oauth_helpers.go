package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/oauthutil"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

const (
	jwtAuthClaimKey    = "https://api.openai.com/auth"
	jwtProfileClaimKey = "https://api.openai.com/profile"
	jwtFallbackMaxAge  = 10 * 86400
)

type oauthFlowMeta struct {
	Name                string `json:"name,omitempty"`
	ClearClientIdentity bool   `json:"clear_client_identity,omitempty"`
	PinUserAgentVersion *bool  `json:"pin_user_agent_version,omitempty"`
	TelemetryMode       string `json:"telemetry_mode,omitempty"`
}

type importedJWTIdentity struct {
	Email                   string
	AccountID               string
	PlanType                string
	FedRAMP                 bool
	ExpiresAt               int64
	IssuedAt                int64
	SubscriptionActiveUntil string
}

func (s *Server) prepareOAuthCommonInput(ctx context.Context, c *gin.Context, in oauthCommonFields) (engine.OAuthStartInput, string, bool) {
	var normProxy string
	if !in.ClearProxy && strings.TrimSpace(in.ProxyURL) != "" {
		if err := crypto.ValidateProxyURLPolicy(in.ProxyURL, s != nil && s.allowPrivateProxy); err != nil {
			hubhttp.RespondError(c, http.StatusBadRequest, "invalid_proxy_url", hubhttp.EnsureBilingual(err.Error(), "代理地址格式无效"))
			return engine.OAuthStartInput{}, "", false
		}
		norm, _, err := crypto.ValidateAndMaskProxyURL(in.ProxyURL)
		if err != nil {
			hubhttp.RespondError(c, http.StatusBadRequest, "invalid_proxy_url", hubhttp.EnsureBilingual(err.Error(), "代理地址格式无效"))
			return engine.OAuthStartInput{}, "", false
		}
		normProxy = norm
	}

	if tm := strings.ToLower(strings.TrimSpace(in.TelemetryMode)); tm != "" && tm != store.AutoModeInherit && tm != store.AutoModeOn && tm != store.AutoModeOff {
		hubhttp.RespondError(c, http.StatusBadRequest, "invalid_telemetry_mode", "telemetry_mode must be inherit, on, or off / 会话上报模式无效")
		return engine.OAuthStartInput{}, "", false
	}

	targetID, ok := hubhttp.ResolveReauthTarget(c, s.store, in.AccountAPIKey, in.AccountID, in.RemoteAccountID)
	if !ok {
		return engine.OAuthStartInput{}, "", false
	}

	originator := strings.TrimSpace(in.Originator)
	userAgent := strings.TrimSpace(in.UserAgent)
	var pinUA bool
	if in.PinUserAgentVersion != nil {
		pinUA = *in.PinUserAgentVersion
	}
	if in.ClearClientIdentity {
		originator, userAgent, pinUA = "", "", false
	}

	out := engine.OAuthStartInput{
		ProxyURL:            normProxy,
		ClearProxy:          in.ClearProxy,
		AccountID:           targetID,
		AccountAPIKey:       strings.TrimSpace(in.AccountAPIKey),
		InstallationID:      strings.TrimSpace(in.InstallationID),
		UserAgent:           userAgent,
		Originator:          originator,
		PinUserAgentVersion: pinUA,
	}
	if targetID > 0 && !s.inheritExistingReauthInput(ctx, c, targetID, &out, in.ClearClientIdentity, in.PinUserAgentVersion != nil) {
		return engine.OAuthStartInput{}, "", false
	}
	return out, strings.TrimSpace(in.Name), true
}

func (s *Server) inheritExistingReauthInput(
	ctx context.Context,
	c *gin.Context,
	targetID int64,
	out *engine.OAuthStartInput,
	clearIdentity bool,
	hasExplicitPin bool,
) bool {
	existing, err := s.backend.GetAccount(ctx, targetID)
	if err != nil {
		s.respondEngineError(c, err)
		return false
	}
	if out.ProxyURL == "" && !out.ClearProxy {
		out.ProxyURL = strings.TrimSpace(existing.ProxyURL)
	}
	if out.InstallationID == "" && engine.IsValidUUIDv4(strings.TrimSpace(existing.InstallationID)) {
		out.InstallationID = strings.TrimSpace(existing.InstallationID)
	}
	if !clearIdentity {
		if out.Originator == "" {
			out.Originator = strings.TrimSpace(existing.Originator)
		}
		if out.UserAgent == "" {
			out.UserAgent = strings.TrimSpace(existing.UserAgent)
		}
		if !hasExplicitPin {
			out.PinUserAgentVersion = existing.PinUserAgentVersion
		}
	}
	return true
}

func (s *Server) saveOAuthFlowMeta(ctx context.Context, sessionID string, meta oauthFlowMeta) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" || (meta.Name == "" && !meta.ClearClientIdentity && meta.PinUserAgentVersion == nil && meta.TelemetryMode == "") {
		return
	}
	if raw, err := json.Marshal(meta); err == nil {
		_ = s.valkey.SaveOAuthSession(ctx, oauthMetaFlowKey, sid, raw, oauthMetaTTL)
	}
}

func (s *Server) peekOAuthFlowMeta(ctx context.Context, sessionID string) oauthFlowMeta {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return oauthFlowMeta{}
	}
	raw, err := s.valkey.GetOAuthSession(ctx, oauthMetaFlowKey, sid)
	if err != nil || len(raw) == 0 {
		return oauthFlowMeta{}
	}
	var meta oauthFlowMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return oauthFlowMeta{Name: strings.TrimSpace(string(raw))}
	}
	meta.Name = strings.TrimSpace(meta.Name)
	return meta
}

func (s *Server) deleteOAuthFlowMeta(ctx context.Context, sessionID string) {
	if sid := strings.TrimSpace(sessionID); sid != "" {
		_ = s.valkey.DeleteOAuthSession(ctx, oauthMetaFlowKey, sid)
	}
}

func parseOptionalRFC3339UTC(raw string) *time.Time {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(raw))
	if err != nil {
		return nil
	}
	utc := t.UTC()
	return &utc
}

func (s *Server) persistAuthorizedAccount(
	ctx context.Context,
	payload *engine.AuthorizedAccountPayload,
	name string,
	clearClientIdentity bool,
	pinOverride *bool,
	telemetryMode string,
) (*store.AccountWithKey, error) {
	existingID, prevChatGPTID := s.lookupPreviousAccountIdentity(ctx, payload.AccountID, payload.AccountAPIKey)
	subUntil := parseOptionalRFC3339UTC(payload.SubscriptionActiveUntil)
	var verifiedAt *time.Time
	if payload.SubscriptionVerifiedAt > 0 {
		utc := time.Unix(payload.SubscriptionVerifiedAt, 0).UTC()
		verifiedAt = &utc
	}
	pinVal := payload.PinUserAgentVersion
	hasPin := pinOverride != nil
	if pinOverride != nil {
		pinVal = *pinOverride
	}

	expAt := cmp.Or(payload.TokenExpiresAt, payload.Credentials.ExpiresAt)
	saved, err := s.store.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		AccountID:               payload.AccountID,
		AccountAPIKey:           payload.AccountAPIKey,
		Name:                    name,
		AuthType:                payload.AuthType,
		Email:                   payload.Email,
		ChatGPTAccountID:        payload.ChatGPTAccountID,
		PlanType:                payload.PlanType,
		SubscriptionActiveUntil: subUntil,
		SubscriptionVerifiedAt:  verifiedAt,
		InstallationID:          payload.InstallationID,
		Originator:              payload.Originator,
		UserAgent:               payload.UserAgent,
		PinUserAgentVersion:     pinVal,
		HasPinUserAgentVersion:  hasPin,
		ClearClientIdentity:     clearClientIdentity,
		Tokens: store.TokenPayload{
			AccessToken:  payload.Credentials.AccessToken,
			RefreshToken: payload.Credentials.RefreshToken,
			IDToken:      payload.Credentials.IDToken,
			ExpiresAt:    expAt,
			IsFedRAMP:    engine.IsFedRAMP(payload.Credentials.IDToken),
		},
		ProxyURL:      payload.ProxyURL,
		ClearProxy:    payload.ClearProxy,
		TelemetryMode: strings.TrimSpace(telemetryMode),
	})
	if err != nil {
		return nil, err
	}
	s.notifyReauthEngineSync(ctx, existingID, saved.Account.ID, prevChatGPTID, saved.Account.ChatGPTAccountID)
	return saved, nil
}

func (s *Server) lookupPreviousAccountIdentity(ctx context.Context, accountID int64, rawAccountKey string) (int64, string) {
	if accountID <= 0 {
		if key := strings.TrimSpace(rawAccountKey); key != "" {
			if resolved, err := s.store.ResolveAPIKey(ctx, key); err == nil && resolved != nil && resolved.AccountID > 0 {
				accountID = resolved.AccountID
			}
		}
	}
	if accountID <= 0 {
		return 0, ""
	}
	view, err := s.store.GetAccountViewByID(ctx, accountID)
	if err != nil || view == nil {
		return 0, ""
	}
	return view.ID, strings.TrimSpace(view.ChatGPTAccountID)
}

func (s *Server) notifyReauthEngineSync(ctx context.Context, existingID, accountID int64, prevChatGPTID, nextChatGPTID string) {
	prevChatGPTID = strings.TrimSpace(prevChatGPTID)
	nextChatGPTID = strings.TrimSpace(nextChatGPTID)
	if existingID > 0 && nextChatGPTID != "" && prevChatGPTID != nextChatGPTID {
		s.wsSessions.RevokeAccount(accountID)
		s.eng.OnAccountDeleted(ctx, accountID)
	}
	s.eng.OnAccountUpdated(ctx, accountID)
}

func parseImportedJWTClaims(idToken, accessToken string) importedJWTIdentity {
	id := importedJWTIdentity{FedRAMP: engine.IsFedRAMP(idToken)}
	var idUntil, atUntil string
	if idClaims, ok := oauthutil.DecodeJWTClaims(idToken); ok && idClaims != nil {
		fillImportedClaims(&id, idClaims, &idUntil, false)
	}
	if atClaims, ok := oauthutil.DecodeJWTClaims(accessToken); ok && atClaims != nil {
		fillImportedClaims(&id, atClaims, &atUntil, true)
	}
	id.SubscriptionActiveUntil = pickNewerRFC3339(idUntil, atUntil)
	if id.IssuedAt <= 0 && id.ExpiresAt > 0 {
		id.IssuedAt = max(id.ExpiresAt-jwtFallbackMaxAge, 0)
	}
	return id
}

func fillImportedClaims(dst *importedJWTIdentity, claims map[string]any, outUntil *string, readExp bool) {
	profile, _ := claims[jwtProfileClaimKey].(map[string]any)
	auth, _ := claims[jwtAuthClaimKey].(map[string]any)
	email, _ := claims["email"].(string)
	profEmail, _ := profile["email"].(string)
	acctID, _ := auth["chatgpt_account_id"].(string)
	rawPlan, _ := auth["chatgpt_plan_type"].(string)
	rawUntil, _ := auth["chatgpt_subscription_active_until"].(string)

	dst.Email = cmp.Or(dst.Email, strings.TrimSpace(email), strings.TrimSpace(profEmail))
	dst.AccountID = cmp.Or(dst.AccountID, strings.TrimSpace(acctID))
	dst.PlanType = cmp.Or(dst.PlanType, engine.NormalizePlanType(rawPlan))
	if t := parseOptionalRFC3339UTC(rawUntil); t != nil {
		*outUntil = t.Format(time.RFC3339)
	}
	if readExp {
		if exp, ok := oauthutil.ParseExpiresAt(claims["exp"]); ok {
			dst.ExpiresAt = exp
		}
	}
	if iat, ok := oauthutil.ParseExpiresAt(claims["iat"]); ok && iat > dst.IssuedAt {
		dst.IssuedAt = iat
	}
}

func pickNewerRFC3339(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	ta := parseOptionalRFC3339UTC(a)
	tb := parseOptionalRFC3339UTC(b)
	if ta != nil && tb != nil && tb.After(*ta) {
		return b
	}
	return a
}
