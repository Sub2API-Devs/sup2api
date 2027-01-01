package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/clientsim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
)

const postResetUsageCacheTTL = 5 * time.Second

type cachedUsageEntry struct {
	result    *UsageQueryResult
	expiresAt time.Time
}

func (e *Engine) getCachedUsage(accountID int64) (*UsageQueryResult, bool) {
	if e == nil || accountID <= 0 {
		return nil, false
	}
	now := e.now()
	e.usageCacheMu.RLock()
	entry, ok := e.usageCache[accountID]
	e.usageCacheMu.RUnlock()
	if !ok || entry.result == nil {
		return nil, false
	}
	if !now.Before(entry.expiresAt) {
		e.invalidateCachedUsage(accountID)
		return nil, false
	}
	return cloneUsageQueryResult(entry.result), true
}

func (e *Engine) putCachedUsage(accountID int64, res *UsageQueryResult) {
	if e == nil || accountID <= 0 || res == nil || res.ErrorType != "" {
		return
	}
	cp := cloneUsageQueryResult(res)
	exp := e.now().Add(postResetUsageCacheTTL)
	e.usageCacheMu.Lock()
	e.usageCache[accountID] = cachedUsageEntry{result: cp, expiresAt: exp}
	e.usageCacheMu.Unlock()
}

func (e *Engine) invalidateCachedUsage(accountID int64) {
	if e == nil || accountID <= 0 {
		return
	}
	e.usageCacheMu.Lock()
	delete(e.usageCache, accountID)
	e.usageCacheMu.Unlock()
}

func cloneUsageQueryResult(src *UsageQueryResult) *UsageQueryResult {
	if src == nil {
		return nil
	}
	out := *src
	if src.Headers != nil {
		out.Headers = src.Headers.Clone()
	}
	if len(src.RawBody) > 0 {
		out.RawBody = json.RawMessage(bytes.Clone(src.RawBody))
	}
	if len(src.Windows) > 0 {
		out.Windows = slices.Clone(src.Windows)
	}
	out.Quota5hPercent = clonePtr(src.Quota5hPercent)
	out.Quota5hResetAt = clonePtr(src.Quota5hResetAt)
	out.Quota7dPercent = clonePtr(src.Quota7dPercent)
	out.Quota7dResetAt = clonePtr(src.Quota7dResetAt)
	out.ResetCreditsAvailable = clonePtr(src.ResetCreditsAvailable)
	out.Credits = clonePtr(src.Credits)
	return &out
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// ValidateSettings validates submitted hub settings JSON and returns normalized JSON when the input had to be changed.
func (e *Engine) ValidateSettings(rawJSON []byte) (json.RawMessage, error) {
	_, norm, err := persona.ParseAndValidateSettings(rawJSON)
	return norm, err
}

// CheckSubmittedIdentity refuses submitted hub settings that clear the client identity.
func (e *Engine) CheckSubmittedIdentity(rawJSON []byte) error {
	return persona.CheckSubmittedIdentity(rawJSON)
}

// UpdateSettings validates and applies new global persona/telemetry/automation settings live.
func (e *Engine) UpdateSettings(ctx context.Context, rawJSON []byte) error {
	s, _, err := persona.ParseAndValidateSettings(rawJSON)
	if err != nil {
		return err
	}
	e.settings.Store(s)
	e.sim.Configure(ctx, s)
	return nil
}

// Settings returns the active global persona/telemetry/automation settings snapshot.
func (e *Engine) Settings() *persona.Settings {
	if e != nil {
		if s := e.settings.Load(); s != nil {
			return s
		}
	}
	return persona.DefaultSettings()
}

// Host returns the Engine's in-memory LocalHost (non-nil after Start).
func (e *Engine) Host() *LocalHost { return e.host }

// Bridge returns the Engine's outbound transport bridge client.
func (e *Engine) Bridge() *bridge.Client { return e.bridge }

// Simulator returns the underlying Codex 0.180.0 client simulation facade.
func (e *Engine) Simulator() *clientsim.Simulator { return e.sim }

// DefaultAgent returns the resolved default outbound User-Agent.
func (e *Engine) DefaultAgent() DefaultAgent {
	ag := (AccountCredentials{}).ResolveAgent(e.Settings())
	return DefaultAgent{UserAgent: ag.UserAgent}
}

// ShouldShieldRateLimit429 reports whether accountID has an active inflight auto_reset
// or is within the 15s post-done grace window.
func (e *Engine) ShouldShieldRateLimit429(ctx context.Context, accountID int64) bool {
	if e == nil || e.acctSvc == nil || accountID <= 0 {
		return false
	}
	if e.accounts != nil && !e.acctSvc.HasAccountPolicy(accountID) {
		if info, err := e.accounts.GetAccount(ctx, accountID); err == nil && info != nil {
			e.acctSvc.UpsertAccountSettingsJSON(accountID, info.SettingsJSON())
		}
	}
	return e.acctSvc.ShouldShieldRateLimit429(ctx, accountID)
}

// ShouldShieldRateLimit429WithPayload evaluates whether an HTTP/WebSocket 429 response
// (including pure-body 429s without x-codex-* headers) should be shielded by an active or
// newly triggered automatic 7d window reset.
func (e *Engine) ShouldShieldRateLimit429WithPayload(
	ctx context.Context,
	acc AccountRuntimeInfo,
	headers http.Header,
	bodyPrefix []byte,
) bool {
	if e == nil || e.acctSvc == nil || acc.ID <= 0 {
		return false
	}
	if e.ShouldShieldRateLimit429(ctx, acc.ID) {
		return true
	}
	if len(headers) == 0 && len(bodyPrefix) == 0 {
		return false
	}
	_ = e.ClassifyUpstreamFailure(ctx, acc, http.StatusTooManyRequests, headers, bodyPrefix)
	return e.ShouldShieldRateLimit429(ctx, acc.ID)
}

// LoadAutoHistories batch-reads per-account automation histories (up to 10 newest entries each)
// from in-memory LocalHost KV in 0ms.
func (e *Engine) LoadAutoHistories(ctx context.Context, ids []int64) map[int64][]AutoHistoryEntry {
	out := make(map[int64][]AutoHistoryEntry, len(ids))
	if e == nil || e.acctSvc == nil || len(ids) == 0 {
		return out
	}
	rawMap, err := e.acctSvc.LoadAutoHistories(ctx, ids)
	if err != nil {
		return out
	}
	for k, entries := range rawMap {
		if id, pErr := strconv.ParseInt(k, 10, 64); pErr == nil && id > 0 && len(entries) > 0 {
			out[id] = entries
		}
	}
	return out
}

func (e *Engine) syncAccountTelemetryModes(ctx context.Context) {
	if e == nil || e.accounts == nil {
		return
	}
	svc := e.sim.Service()
	if svc == nil {
		return
	}
	list, err := e.accounts.ListAccounts(ctx)
	if err != nil {
		return
	}
	for _, info := range list {
		if info.ID > 0 {
			svc.InitAccountTelemetryMode(info.ID, info.TelemetryMode)
		}
	}
}

// OnAccountUpdated refreshes cached automation policy and purges stale cookies/telemetry auth on edits.
func (e *Engine) OnAccountUpdated(ctx context.Context, accountID int64) {
	e.onAccountUpdated(ctx, accountID, true)
}

// OnAccountPolicyUpdated refreshes per-account automation and optional telemetry reporting mode
// without tearing down the live OwnerSupervisor residency or simstate session/turn pools.
func (e *Engine) OnAccountPolicyUpdated(ctx context.Context, accountID int64) {
	e.onAccountUpdated(ctx, accountID, false)
}

func (e *Engine) onAccountUpdated(ctx context.Context, accountID int64, resetRuntime bool) {
	if e == nil || accountID <= 0 {
		return
	}
	e.invalidateCachedUsage(accountID)
	e.wakeProxyTimezoneLoop()
	if resetRuntime {
		e.refresher.Forget(accountID)
	}
	svc := e.sim.Service()
	if e.accounts != nil {
		if info, err := e.accounts.GetAccount(ctx, accountID); err == nil && info != nil {
			e.acctSvc.UpsertAccountSettingsJSON(accountID, info.SettingsJSON())
			if svc != nil {
				svc.SetAccountTelemetryMode(accountID, info.TelemetryMode)
			}
		}
	}
	if resetRuntime && svc != nil {
		svc.NotifyAccountChanged(ctx, accountID, true)
	}
}

// OnAccountDeleted runs when an account is deleted or rebound to another ChatGPT account: it evicts cookies, session/turn state, automation caches, and stops background telemetry.
func (e *Engine) OnAccountDeleted(ctx context.Context, accountID int64) {
	if e == nil || accountID <= 0 {
		return
	}
	e.invalidateCachedUsage(accountID)
	e.refresher.Forget(accountID)
	if e.quotaWriter != nil {
		e.quotaWriter.forgetAccount(accountID)
	}
	e.acctSvc.HandleAccountEvents(ctx, []account.AccountEvent{
		{Type: account.EventAccountDeleted, AccountID: accountID},
	})
	if svc := e.sim.Service(); svc != nil {
		svc.ForgetAccountTelemetryMode(accountID)
		svc.NotifyAccountChanged(ctx, accountID, true)
	}
}

// AccountTelemetryStatus reports live background telemetry owner status and active session slots for UI display.
func (e *Engine) AccountTelemetryStatus(accountID int64) AccountLiveTelemetryStatus {
	if e == nil || accountID <= 0 {
		return AccountLiveTelemetryStatus{}
	}
	active, sessions := e.sim.AccountLiveStatus(context.Background(), accountID)
	return AccountLiveTelemetryStatus{
		TelemetryActive: active,
		ActiveSessions:  sessions,
	}
}

func (e *Engine) tryLock(ctx context.Context, name string, ttl time.Duration) (func(context.Context), bool, error) {
	if e != nil && e.locker != nil {
		return e.locker.TryLock(ctx, name, ttl)
	}
	if e != nil && e.host != nil && e.host.Locks() != nil {
		lk, ok, err := e.host.Locks().TryAcquire(ctx, name, ttl)
		if err != nil || !ok || lk == nil {
			return nil, false, err
		}
		return func(rctx context.Context) { _ = lk.Release(rctx) }, true, nil
	}
	return func(context.Context) {}, true, nil
}

func (e *Engine) now() time.Time {
	if e != nil && e.clock != nil {
		return e.clock()
	}
	return time.Now()
}

func composeBridgeStdoutHook(primary, secondary func([]byte)) func([]byte) {
	if secondary == nil {
		return primary
	}
	return func(line []byte) {
		primary(line)
		secondary(line)
	}
}

func (e *Engine) onPlanVerified(ctx context.Context, accountID int64, planType string) {
	e.acctSvc.RecordVerifiedPlan(ctx, accountID, planType)
	if accountID > 0 && planType != "" {
		now := e.now()
		e.enqueueQuotaSnapshot(accountID, QuotaSnapshotUpdate{
			ObservedAt:     now,
			PlanType:       planType,
			PlanVerifiedAt: &now,
		})
	}
}
