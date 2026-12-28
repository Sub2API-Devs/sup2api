package clientsim

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// DecorateAux attaches URL-scoped ChatGPT cookies and (when the local transport
// bridge is active) x-sub2api-codex-obs-ctx to auxiliary requests.
func (s *Simulator) DecorateAux(
	ctx context.Context,
	acc *pluginv1.Account,
	kind, targetURL string,
	headers map[string]string,
) {
	if headers == nil {
		return
	}
	svc := s.svc.Load()
	accountID := acc.GetId()
	if svc == nil || s.Host() == nil || accountID <= 0 {
		return
	}
	proxyURL := FormatAccountProxyURL(acc)
	cookieHdr, _ := svc.CookieHeaderForAccount(ctx, accountID, proxyURL, targetURL)
	if v := strings.TrimSpace(cookieHdr); v != "" && codexprim.IsValidHeaderValue(v) {
		headers[wiredisguise.CookieHeader] = v
	}
	if s.bridgeActive() {
		obs := (simstate.ObsContext{
			AccountID:   accountID,
			ProxyFP:     codexprim.ProxyFingerprint(proxyURL),
			RequestKind: strings.TrimSpace(kind),
		}).Encode()
		if obs != "" && codexprim.IsValidHeaderValue(obs) {
			headers[wiredisguise.ObsCtxHeader] = obs
		}
	}
}

// AuxCookieRecorder returns a callback recording Set-Cookie response headers into the account's jar.
func (s *Simulator) AuxCookieRecorder() account.AuxResponseCookieRecorder {
	return s.RecordAuxResponseCookies
}

// RecordAuxResponseCookies merges Set-Cookie response headers into the account's URL-scoped cookie jar.
func (s *Simulator) RecordAuxResponseCookies(ctx context.Context, acc *pluginv1.Account, targetURL string, respHeaders map[string]string) {
	svc := s.svc.Load()
	accountID := acc.GetId()
	if svc == nil || s.Host() == nil || accountID <= 0 || len(respHeaders) == 0 {
		return
	}
	if setCookies := codexprim.ExtractSetCookieHeaders(respHeaders); len(setCookies) > 0 {
		proxyFP := codexprim.ProxyFingerprint(FormatAccountProxyURL(acc))
		svc.State().ApplyCookieUpdatesForURL(ctx, accountID, proxyFP, targetURL, setCookies, s.now())
	}
}

// AuxDecorator adapts DecorateAux to account.AuxHeaderDecorator.
func (s *Simulator) AuxDecorator() account.AuxHeaderDecorator {
	return func(ctx context.Context, acc *pluginv1.Account, kind, targetURL string, h map[string]string) {
		s.DecorateAux(ctx, acc, kind, targetURL, h)
	}
}

// ObserveBridgeLine routes one sub2api-codex-cli stdout NDJSON observation line
// to the 8-shard non-blocking ingestion pool and forwards passive rate-limit observations.
func (s *Simulator) ObserveBridgeLine(line []byte) {
	if svc := s.svc.Load(); svc != nil {
		svc.OnStdoutLine(line)
	}
	if s.onRateLimits == nil || !bytes.Contains(line, []byte(`"rate_limits"`)) {
		return
	}
	obs, ok := bgtelemetry.ParseBridgeWireObservation(line)
	if !ok || obs.AccountID <= 0 || obs.RateLimits == nil {
		return
	}
	rk := strings.TrimSpace(obs.RequestKind)
	if strings.EqualFold(rk, "probe") || strings.EqualFold(rk, "test") {
		return
	}
	rl := obs.RateLimits
	s.onRateLimits(obs.AccountID, account.ObservedRateLimits{
		PrimaryUsedPercent:     rl.PrimaryUsedPercent,
		PrimaryWindowMinutes:   rl.PrimaryWindowMinutes,
		PrimaryResetAt:         rl.PrimaryResetAt,
		SecondaryUsedPercent:   rl.SecondaryUsedPercent,
		SecondaryWindowMinutes: rl.SecondaryWindowMinutes,
		SecondaryResetAt:       rl.SecondaryResetAt,
		CreditsHasCredits:      rl.CreditsHasCredits,
		CreditsUnlimited:       rl.CreditsUnlimited,
		CreditsBalance:         rl.CreditsBalance,
		ReachedType:            rl.ReachedType,
	})
}

// HandleBroadcast processes cluster broadcast messages for shared state and owner sync.
func (s *Simulator) HandleBroadcast(ctx context.Context, topic string, payload []byte) error {
	if svc := s.svc.Load(); svc != nil {
		return svc.HandleBroadcast(ctx, topic, payload)
	}
	return nil
}

// HandleEvents processes core account lifecycle events (deleted, status_changed, updated).
func (s *Simulator) HandleEvents(ctx context.Context, events []*pluginv1.Event) error {
	svc := s.svc.Load()
	if svc == nil {
		return nil
	}
	for _, ev := range decodePluginAccountEvents(events) {
		switch ev.Type {
		case account.EventAccountDeleted:
			svc.NotifyAccountChanged(ctx, ev.AccountID, true)
		case account.EventAccountStatusChanged:
			svc.NotifyAccountChanged(ctx, ev.AccountID, ev.Status != "" && ev.Status != "active" && ev.Status != "rate_limited" && ev.Status != "cooldown")
		case account.EventAccountUpdated:
			svc.NotifyAccountChanged(ctx, ev.AccountID, accountUpdateInvalidatesAuth(ev.ChangedFields))
		}
	}
	return nil
}

func decodePluginAccountEvents(events []*pluginv1.Event) []account.AccountEvent {
	out := make([]account.AccountEvent, 0, len(events))
	for _, ev := range events {
		if decoded, ok := decodeSinglePluginAccountEvent(ev); ok {
			out = append(out, decoded)
		}
	}
	return out
}

func decodeSinglePluginAccountEvent(ev *pluginv1.Event) (account.AccountEvent, bool) {
	if ev == nil {
		return account.AccountEvent{}, false
	}
	var wire struct {
		PluginKey     string   `json:"plugin_key"`
		AccountID     int64    `json:"account_id"`
		Status        string   `json:"status"`
		ChangedFields []string `json:"changed_fields"`
	}
	if err := json.Unmarshal([]byte(ev.GetPayloadJson()), &wire); err != nil || wire.AccountID <= 0 {
		return account.AccountEvent{}, false
	}
	if pk := strings.TrimSpace(wire.PluginKey); pk != "" && pk != "codex" {
		return account.AccountEvent{}, false
	}
	changed := make([]string, 0, len(wire.ChangedFields))
	for _, f := range wire.ChangedFields {
		changed = append(changed, strings.ToLower(strings.TrimSpace(f)))
	}
	return account.AccountEvent{
		Type:          ev.GetType(),
		AccountID:     wire.AccountID,
		Status:        strings.ToLower(strings.TrimSpace(wire.Status)),
		ChangedFields: changed,
	}, true
}

// OnRefreshSynced synchronizes refreshed credentials (or purges permanently rejected auth)
// into active background client telemetry state.
func (s *Simulator) OnRefreshSynced(ctx context.Context, acc *pluginv1.Account, oldCreds account.Credentials, sync account.SyncInfo) {
	svc := s.svc.Load()
	accountID := acc.GetId()
	if svc == nil || accountID <= 0 {
		return
	}
	if sync.PermanentRejected {
		svc.NotifyAccountChanged(ctx, accountID, true)
		return
	}
	if sync.NewAccessToken == "" {
		return
	}
	updated := oldCreds
	updated.AccessToken = sync.NewAccessToken
	updated.IDToken = cmp.Or(sync.NewIDToken, oldCreds.IDToken)
	updated.PlanType = cmp.Or(sync.NewPlanType, oldCreds.PlanType)
	updated.ChatGPTAccountID = cmp.Or(sync.NewChatGPTAccountID, oldCreds.ChatGPTAccountID)
	updated.InstallationID = cmp.Or(sync.InstallationID, oldCreds.EffectiveInstallationID(accountID))
	acctClaim, plan := resolveClaimsWithJWTFallback(updated)
	agent := updated.ResolveAgent(s.settings())
	svc.SyncRefreshedAccountAuthWithPlan(
		ctx, accountID, sync.PreviousAccessToken, updated.AccessToken,
		acctClaim, updated.InstallationID, FormatAccountProxyURL(acc),
		agent.UserAgent, agent.Originator, account.IsFedRAMP(updated.IDToken), plan,
	)
}

// OnQuotaPlanObserved propagates a plan_type discovered on wham/usage into active client telemetry.
func (s *Simulator) OnQuotaPlanObserved(ctx context.Context, acc *pluginv1.Account, creds account.Credentials, planType string) {
	svc := s.svc.Load()
	accountID := acc.GetId()
	cleanPlan := codexprim.NormalizePlanType(planType)
	if svc == nil || accountID <= 0 || cleanPlan == "" || creds.AccessToken == "" {
		return
	}
	acctClaim, _ := resolveClaimsWithJWTFallback(creds)
	agent := creds.ResolveAgent(s.settings())
	svc.SyncRefreshedAccountAuthWithPlan(
		ctx, accountID, creds.AccessToken, creds.AccessToken,
		acctClaim, creds.EffectiveInstallationID(accountID), FormatAccountProxyURL(acc),
		agent.UserAgent, agent.Originator, account.IsFedRAMP(creds.IDToken), cleanPlan,
	)
}
