// Package httpapi wires the codex-hub Gin HTTP/WebSocket server, connecting
// PostgreSQL storage, Valkey DB 1 persistence, Casbin RBAC, the Codex 0.180.0
// simulation engine, and the embedded Vue 3 + Element Plus admin console.
package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/valkey"
)

var durableKVNamespaces = [...]string{
	"telemetry",
	"auto_reset",
	"auto_history",
}

// StoreAccountBackend adapts *store.Store to engine.AccountBackend.
type StoreAccountBackend struct {
	st *store.Store
}

// NewStoreAccountBackend wraps st as an engine.AccountBackend.
func NewStoreAccountBackend(st *store.Store) *StoreAccountBackend {
	return &StoreAccountBackend{st: st}
}

// GetAccount loads decrypted runtime credentials, proxy URL, and metadata for accountID.
func (b *StoreAccountBackend) GetAccount(ctx context.Context, accountID int64) (*engine.AccountRuntimeInfo, error) {
	if b == nil || b.st == nil {
		return nil, errors.New("httpapi: store backend not configured")
	}
	rt, err := b.st.GetAccountRuntimeByID(ctx, accountID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, engine.ErrAccountNotFound
		}
		return nil, err
	}
	info := RuntimeToEngineInfo(*rt)
	return &info, nil
}

// GetAccountByKeyHash resolves an active cxh_ak_... key hash into an engine.AccountRuntimeInfo and API key ID.
func (b *StoreAccountBackend) GetAccountByKeyHash(ctx context.Context, keyHash string) (*engine.AccountRuntimeInfo, int64, error) {
	if b == nil || b.st == nil {
		return nil, 0, errors.New("httpapi: store backend not configured")
	}
	rt, keyID, err := b.st.GetAccountRuntimeByKeyHash(ctx, keyHash)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, 0, engine.ErrAccountNotFound
		}
		return nil, 0, err
	}
	info := RuntimeToEngineInfo(*rt)
	return &info, keyID, nil
}

// ListAccounts returns all GPT accounts in runtime form for proactive refresh and policy sync.
func (b *StoreAccountBackend) ListAccounts(ctx context.Context) ([]engine.AccountRuntimeInfo, error) {
	if b == nil || b.st == nil {
		return nil, errors.New("httpapi: store backend not configured")
	}
	runtimes, err := b.st.ListAccountRuntimes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]engine.AccountRuntimeInfo, 0, len(runtimes))
	for _, rt := range runtimes {
		out = append(out, RuntimeToEngineInfo(rt))
	}
	return out, nil
}

// ListExpiringAccounts returns non-disabled accounts whose access token expires at or before the threshold.
func (b *StoreAccountBackend) ListExpiringAccounts(ctx context.Context, before time.Time) ([]engine.AccountRuntimeInfo, error) {
	if b == nil || b.st == nil {
		return nil, errors.New("httpapi: store backend not configured")
	}
	runtimes, err := b.st.ListExpiringAccounts(ctx, before)
	if err != nil {
		return nil, err
	}
	out := make([]engine.AccountRuntimeInfo, 0, len(runtimes))
	for _, rt := range runtimes {
		out = append(out, RuntimeToEngineInfo(rt))
	}
	return out, nil
}

// SaveRefreshedCredentials persists refreshed OAuth tokens and clears auth_expired/error status if needed.
func (b *StoreAccountBackend) SaveRefreshedCredentials(ctx context.Context, up engine.TokenRefreshUpdate) error {
	if b == nil || b.st == nil {
		return errors.New("httpapi: store backend not configured")
	}
	tok := store.TokenPayload{
		AccessToken:  up.Credentials.AccessToken,
		RefreshToken: up.Credentials.RefreshToken,
		IDToken:      up.Credentials.IDToken,
		ExpiresAt:    up.Credentials.ExpiresAt,
		IsFedRAMP:    engine.IsFedRAMP(up.Credentials.IDToken),
	}
	if tok.ExpiresAt <= 0 && up.TokenExpiresAt != nil {
		tok.ExpiresAt = up.TokenExpiresAt.Unix()
	}

	var subUntil *time.Time
	if s := strings.TrimSpace(up.SubscriptionActiveUntil); s != "" {
		if parsed, err := time.Parse(time.RFC3339, s); err == nil {
			utc := parsed.UTC()
			subUntil = &utc
		}
	}

	err := b.st.UpdateAccountTokens(ctx, up.AccountID, tok, up.PlanType, subUntil, up.SubscriptionVerifiedAt)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return engine.ErrAccountNotFound
		}
		return err
	}

	_, _ = b.st.TransitionAccountStatus(ctx, up.AccountID, store.StatusActive, "", store.StatusAuthExpired, store.StatusError)
	return nil
}

// MarkRefreshRejected records permanent refresh rejection on the account without overwriting manual disablement.
func (b *StoreAccountBackend) MarkRefreshRejected(ctx context.Context, accountID int64, reason string) error {
	if b == nil || b.st == nil {
		return errors.New("httpapi: store backend not configured")
	}
	acc, err := b.GetAccount(ctx, accountID)
	if err != nil {
		return err
	}
	cleanReason := engine.RedactRuntimeSecrets(reason, acc.ProxyURL, acc.ResolvedCredentials())
	_, err = b.st.TransitionAccountStatus(ctx, accountID, store.StatusAuthExpired, cleanReason, store.AllNonDisabledStatuses...)
	return err
}

// UpdateQuotaSnapshot persists passive or active quota, Credits, reset-credit, and plan observations.
func (b *StoreAccountBackend) UpdateQuotaSnapshot(ctx context.Context, accountID int64, snap engine.QuotaSnapshotUpdate) error {
	if b == nil || b.st == nil {
		return errors.New("httpapi: store backend not configured")
	}
	q := store.QuotaSnapshotUpdate{
		SubscriptionVerified:  snap.PlanVerifiedAt,
		Quota5hPercent:        snap.Quota5hPercent,
		Quota5hResetAt:        snap.Quota5hResetAt,
		Quota7dPercent:        snap.Quota7dPercent,
		Quota7dResetAt:        snap.Quota7dResetAt,
		ResetCreditsAvailable: snap.ResetCreditsAvailable,
		ResetCreditsUpdatedAt: snap.ResetCreditsUpdatedAt,
		CreditsHasCredits:     snap.CreditsHasCredits,
		CreditsUnlimited:      snap.CreditsUnlimited,
		CreditsBalance:        snap.CreditsBalance,
	}
	if pt := strings.TrimSpace(snap.PlanType); pt != "" {
		q.PlanType = &pt
	}
	if err := b.st.UpdateAccountQuota(ctx, accountID, q); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return engine.ErrAccountNotFound
		}
		return err
	}
	if snap.ClearAutoLimitReason {
		_, _ = b.st.TransitionAccountStatus(ctx, accountID, store.StatusActive, "", store.StatusRateLimited)
	}
	return nil
}

// RuntimeToEngineInfo converts a store.AccountRuntime into an engine.AccountRuntimeInfo.
func RuntimeToEngineInfo(rt store.AccountRuntime) engine.AccountRuntimeInfo {
	v := rt.Account
	var subUntil string
	if v.SubscriptionActiveUntil != nil {
		subUntil = v.SubscriptionActiveUntil.UTC().Format(time.RFC3339)
	}
	expUnix := rt.Tokens.ExpiresAt
	if expUnix <= 0 && v.TokenExpiresAt != nil {
		expUnix = v.TokenExpiresAt.Unix()
	}
	st := strings.ToLower(strings.TrimSpace(v.Status))
	enabled := st != store.StatusDisabled && st != store.StatusAuthExpired && st != store.StatusError

	return engine.AccountRuntimeInfo{
		ID:                      v.ID,
		Name:                    v.Name,
		AuthType:                v.AuthType,
		Status:                  v.Status,
		StatusReason:            v.StatusReason,
		Enabled:                 &enabled,
		Email:                   v.Email,
		ChatGPTAccountID:        v.ChatGPTAccountID,
		PlanType:                v.PlanType,
		SubscriptionActiveUntil: subUntil,
		InstallationID:          v.InstallationID,
		Originator:              v.Originator,
		UserAgent:               v.UserAgent,
		PinUserAgentVersion:     v.PinUserAgentVersion,
		ProxyURL:                rt.ProxyURL,
		Credentials: engine.AccountCredentials{
			AccessToken:             rt.Tokens.AccessToken,
			RefreshToken:            rt.Tokens.RefreshToken,
			IDToken:                 rt.Tokens.IDToken,
			ExpiresAt:               expUnix,
			Email:                   v.Email,
			PlanType:                v.PlanType,
			ChatGPTAccountID:        v.ChatGPTAccountID,
			InstallationID:          v.InstallationID,
			Originator:              v.Originator,
			UserAgent:               v.UserAgent,
			PinUserAgentVersion:     v.PinUserAgentVersion,
			SubscriptionActiveUntil: subUntil,
		},
		AutoResetMode:         v.AutoResetMode,
		AutoResetThresholdDir: v.AutoResetThresholdDir,
		AutoResetDays:         v.AutoResetDays,
		AutoCreditsMode:       v.AutoCreditsMode,
	}
}

// ValkeyEngineAdapter adapts *valkey.Client to engine.PersistenceKV and engine.OAuthSessionStore.
type ValkeyEngineAdapter struct {
	vk *valkey.Client
}

// NewValkeyEngineAdapter wraps vk as an engine.PersistenceKV and engine.OAuthSessionStore.
func NewValkeyEngineAdapter(vk *valkey.Client) *ValkeyEngineAdapter {
	return &ValkeyEngineAdapter{vk: vk}
}

// LoadAll preloads all durable simulation namespaces from Valkey DB 1 on engine startup.
func (a *ValkeyEngineAdapter) LoadAll(ctx context.Context) ([]engine.DurableKVEntry, error) {
	if a == nil || a.vk == nil {
		return nil, nil
	}
	var out []engine.DurableKVEntry
	for _, ns := range durableKVNamespaces {
		kvMap, err := a.vk.EngineKVLoadNamespace(ctx, ns)
		if err != nil {
			return nil, err
		}
		for k, v := range kvMap {
			if !engine.IsDurableKVEntry(ns, k) {
				continue
			}
			out = append(out, engine.DurableKVEntry{
				Namespace: ns,
				Key:       k,
				Value:     v.Value,
				ExpiresAt: v.ExpiresAt,
			})
		}
	}
	return out, nil
}

// Set writes a durable simulation KV entry through to Valkey DB 1.
func (a *ValkeyEngineAdapter) Set(ctx context.Context, namespace, key string, value []byte, ttl time.Duration) error {
	if a == nil || a.vk == nil || !engine.IsDurableKVEntry(namespace, key) {
		return nil
	}
	return a.vk.EngineKVSet(ctx, namespace, key, value, ttl)
}

// Delete removes a durable simulation KV entry from Valkey DB 1.
func (a *ValkeyEngineAdapter) Delete(ctx context.Context, namespace, key string) error {
	if a == nil || a.vk == nil {
		return nil
	}
	return a.vk.EngineKVDelete(ctx, namespace, key)
}

// SaveOAuthSession persists transient OAuth PKCE or Device Code login state in Valkey.
func (a *ValkeyEngineAdapter) SaveOAuthSession(ctx context.Context, kind, sessionID string, payload []byte, ttl time.Duration) error {
	if a == nil || a.vk == nil {
		return errors.New("httpapi: valkey oauth store not configured")
	}
	return a.vk.SaveOAuthSession(ctx, kind, sessionID, payload, ttl)
}

// LoadOAuthSession loads transient OAuth flow state from Valkey, returning found=false when absent.
func (a *ValkeyEngineAdapter) LoadOAuthSession(ctx context.Context, kind, sessionID string) ([]byte, bool, error) {
	if a == nil || a.vk == nil {
		return nil, false, errors.New("httpapi: valkey oauth store not configured")
	}
	raw, err := a.vk.GetOAuthSession(ctx, kind, sessionID)
	if err != nil {
		if errors.Is(err, valkey.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return raw, true, nil
}

// DeleteOAuthSession removes transient OAuth flow state from Valkey.
func (a *ValkeyEngineAdapter) DeleteOAuthSession(ctx context.Context, kind, sessionID string) error {
	if a == nil || a.vk == nil {
		return nil
	}
	return a.vk.DeleteOAuthSession(ctx, kind, sessionID)
}

// NormalizeSettingsJSON canonicalizes incoming settings JSON (mapping sup2api and UI
// aliases default_user_agent, default_originator, and native_websocket_enabled onto
// user_agent, originator, and native_websocket) before persona validation.
func NormalizeSettingsJSON(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []byte("{}")
	}
	var m map[string]any
	if err := json.Unmarshal(trimmed, &m); err != nil || m == nil {
		return trimmed
	}
	changed := false
	for _, pair := range [][2]string{
		{"default_user_agent", "user_agent"},
		{"default_originator", "originator"},
		{"native_websocket_enabled", "native_websocket"},
	} {
		aliasVal, hasAlias := m[pair[0]]
		if !hasAlias {
			continue
		}
		curVal, hasCanonical := m[pair[1]]
		curStr, isStr := curVal.(string)
		if !hasCanonical || (isStr && strings.TrimSpace(curStr) == "") {
			m[pair[1]] = aliasVal
		}
		delete(m, pair[0])
		changed = true
	}
	if changed {
		if out, mErr := json.Marshal(m); mErr == nil {
			return out
		}
	}
	return trimmed
}

// SyncSettingsFromStore loads persisted HubSettings from PostgreSQL and applies them to eng.
func SyncSettingsFromStore(ctx context.Context, st *store.Store, eng *engine.Engine) error {
	if st == nil || eng == nil {
		return nil
	}
	raw, err := st.GetHubSettings(ctx)
	if err != nil {
		return err
	}
	return eng.UpdateSettings(ctx, NormalizeSettingsJSON(raw))
}
