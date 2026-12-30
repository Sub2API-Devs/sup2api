package account

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/classify"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	autoResetFailoverCool = 15 * time.Second

	// HeaderHubRateLimitShield, BodyFieldRateLimitShield, and RateLimitShieldAutoReset
	// signal that codex-hub is actively consuming an official reset credit for this account.
	HeaderHubRateLimitShield = "X-Codex-Hub-Rate-Limit-Shield"
	BodyFieldRateLimitShield = "codex_hub_rate_limit_shield"
	RateLimitShieldAutoReset = "auto_reset_inflight"
)

// classifyRateLimitShield keeps an account in use whose quota is being reset right now.
func (s *Service) classifyRateLimitShield(
	in *pluginv1.ClassifyErrorRequest,
	e subhubclient.StandardError,
	accountID int64,
	now time.Time,
) (*pluginv1.ClassifyErrorResponse, bool) {
	hdrShield := in.GetStatus() == http.StatusTooManyRequests &&
		strings.EqualFold(codexprim.LookupHeaderCI(in.GetHeaders(), HeaderHubRateLimitShield), RateLimitShieldAutoReset)
	if !hdrShield && !hasBodyAutoResetShield(in.GetBodyPrefix()) {
		return nil, false
	}
	reason := "upstream automatic reset in flight; failing over temporarily"
	rule := classify.Rule{
		When:     func(*classify.Input) bool { return true },
		Effect:   classify.Cooldown,
		Cooldown: autoResetFailoverCool,
		Reason:   reason + " (%d)",
	}
	resp := withClientCode(codexPolicy.With(rule).Classify(now, in), e)
	if in.GetStatus() == 0 {
		// An error frame inside a stream, not the transport error the policy takes it for.
		resp.CooldownUntilUnix = now.Add(autoResetFailoverCool).Unix()
		resp.Reason = reason
	}
	s.triggerShieldQuotaRefreshAsync(accountID)
	return resp, true
}

func hasBodyAutoResetShield(body []byte) bool {
	// The core passes on the first 4 KiB: a longer response.failed is no valid JSON.
	return bytes.Contains(body, []byte(BodyFieldRateLimitShield)) &&
		strings.EqualFold(subhubclient.LookupPartialString(body, BodyFieldRateLimitShield), RateLimitShieldAutoReset)
}

func (s *Service) triggerShieldQuotaRefreshAsync(id int64) {
	if s == nil || id <= 0 || s.host() == nil {
		return
	}
	s.shieldMu.Lock()
	if s.shieldRefreshInflight[id] {
		s.shieldMu.Unlock()
		return
	}
	s.shieldRefreshInflight[id] = true
	s.shieldMu.Unlock()

	if !s.goBackground(func(bctx context.Context) {
		s.runShieldQuotaRefresh(bctx, id)
	}) {
		s.clearShieldRefreshFlight(id)
	}
}

func (s *Service) runShieldQuotaRefresh(ctx context.Context, id int64) {
	defer s.clearShieldRefreshFlight(id)
	if !sleepWithCtx(ctx, s.shieldRefreshDelay) {
		return
	}
	s.clearObservedWindows(id)
	_ = s.RefreshUsage(ctx, id)
	_ = s.restoreAccount(ctx, id)
}

func (s *Service) clearShieldRefreshFlight(id int64) {
	s.shieldMu.Lock()
	delete(s.shieldRefreshInflight, id)
	s.shieldMu.Unlock()
}
