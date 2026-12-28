package httpapi

import (
	"cmp"
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/authz"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
)

func toAccountSelfInfoDTO(view store.AccountView) accountSelfInfoDTO {
	return accountSelfInfoDTO{
		AccountID:               view.ID,
		Name:                    view.Name,
		AuthType:                view.AuthType,
		Email:                   view.Email,
		ChatGPTAccountID:        view.ChatGPTAccountID,
		PlanType:                view.PlanType,
		SubscriptionActiveUntil: view.SubscriptionActiveUntil,
		SubscriptionVerifiedAt:  view.SubscriptionVerifiedAt,
		TokenExpiresAt:          view.TokenExpiresAt,
		InstallationID:          view.InstallationID,
		Originator:              view.Originator,
		UserAgent:               view.UserAgent,
		PinUserAgentVersion:     view.PinUserAgentVersion,
		HasProxy:                view.HasProxy,
		ProxyDisplay:            view.ProxyDisplay,
		Status:                  view.Status,
		Quota5hPercent:          view.Quota5hPercent,
		Quota5hResetAt:          view.Quota5hResetAt,
		Quota7dPercent:          view.Quota7dPercent,
		Quota7dResetAt:          view.Quota7dResetAt,
		ResetCreditsAvailable:   view.ResetCreditsAvailable,
		ResetCreditsUpdatedAt:   view.ResetCreditsUpdatedAt,
		Credits: creditsSummaryDTO{
			HasCredits: view.CreditsHasCredits,
			Unlimited:  view.CreditsUnlimited,
			Balance:    view.CreditsBalance,
		},
		AutoResetMode:         view.AutoResetMode,
		AutoResetThresholdDir: view.AutoResetThresholdDir,
		AutoResetDays:         view.AutoResetDays,
		AutoCreditsMode:       view.AutoCreditsMode,
	}
}

func (s *Server) handleSelfAccountPatch(c *gin.Context) {
	p, _ := authz.PrincipalFrom(c)
	s.touchPrincipalKey(p)

	ctx := c.Request.Context()
	cur, err := s.store.GetAccountViewByID(ctx, p.AccountID)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	if strings.EqualFold(strings.TrimSpace(cur.Status), store.StatusDisabled) &&
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(cur.StatusReason)), "admin:") {
		respondError(c, http.StatusForbidden, "account_disabled", "Account is disabled by administrator / 该账号已被管理员禁用，无法自助修改或解封")
		return
	}

	rawBody, err := readControlBody(c)
	if err != nil {
		respondControlReadError(c, err)
		return
	}
	patch, ok := s.parseAccountPatchJSON(c, rawBody, true)
	if !ok {
		return
	}

	updated, err := s.store.PatchAccount(ctx, p.AccountID, patch)
	if err != nil {
		s.respondEngineError(c, err)
		return
	}
	if strings.EqualFold(updated.Status, store.StatusDisabled) {
		s.revokeAccountSessions(p.AccountID)
		s.eng.OnAccountDisabledOrDeleted(ctx, p.AccountID)
	} else {
		s.eng.OnAccountUpdated(ctx, p.AccountID)
	}
	respondData(c, http.StatusOK, toAccountSelfInfoDTO(*updated))
}

func (s *Server) attachSelfUsageMetadataHeaders(
	ctx context.Context,
	c *gin.Context,
	fallbackAcc engine.AccountRuntimeInfo,
	res *engine.UsageQueryResult,
) {
	id := fallbackAcc.ID
	email := strings.TrimSpace(fallbackAcc.Email)
	planType := strings.TrimSpace(fallbackAcc.PlanType)
	var subUntil *time.Time
	var tokExp *time.Time

	if view, err := s.store.GetAccountViewByID(ctx, id); err == nil && view != nil {
		email = cmp.Or(strings.TrimSpace(view.Email), email)
		planType = cmp.Or(strings.TrimSpace(view.PlanType), planType)
		subUntil = view.SubscriptionActiveUntil
		tokExp = view.TokenExpiresAt
	} else {
		subUntil = parseOptionalRFC3339UTC(fallbackAcc.SubscriptionActiveUntil)
		if expUnix := fallbackAcc.ResolvedCredentials().ExpiresAt; expUnix > 0 {
			utc := time.Unix(expUnix, 0).UTC()
			tokExp = &utc
		}
	}
	if res != nil && strings.TrimSpace(res.PlanType) != "" {
		planType = strings.TrimSpace(res.PlanType)
	}

	hdr := c.Writer.Header()
	if id > 0 {
		hdr.Set("X-Codex-Hub-Remote-Account-Id", strconv.FormatInt(id, 10))
	}
	if email != "" && paramoverride.ValidHeaderValue(email) {
		hdr.Set("X-Codex-Hub-Email", email)
	}
	if planType != "" && paramoverride.ValidHeaderValue(planType) {
		hdr.Set("X-Codex-Hub-Plan-Type", planType)
	}
	if !strings.EqualFold(planType, "free") && subUntil != nil {
		hdr.Set("X-Codex-Hub-Subscription-Active-Until", subUntil.UTC().Format(time.RFC3339))
	} else {
		hdr.Set("X-Codex-Hub-Subscription-Active-Until", "")
		hdr.Set("X-Codex-Hub-Subscription-Cleared", "1")
	}
	if tokExp != nil {
		hdr.Set("X-Codex-Hub-Token-Expires-At", tokExp.UTC().Format(time.RFC3339))
	}
}
