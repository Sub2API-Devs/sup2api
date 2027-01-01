package engine

import (
	"cmp"
	"context"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// MemoryAccountBackend is a thread-safe in-memory AccountBackend implementation for tests and standalone runs.
type MemoryAccountBackend struct {
	mu          sync.RWMutex
	accounts    map[int64]AccountRuntimeInfo
	snapshots   map[int64]QuotaSnapshotUpdate
	rejected    map[int64]string
	updateCalls int
}

// NewMemoryAccountBackend creates an empty MemoryAccountBackend.
func NewMemoryAccountBackend() *MemoryAccountBackend {
	return &MemoryAccountBackend{
		accounts:  make(map[int64]AccountRuntimeInfo),
		snapshots: make(map[int64]QuotaSnapshotUpdate),
		rejected:  make(map[int64]string),
	}
}

// Put inserts or replaces an account in memory.
func (m *MemoryAccountBackend) Put(acc AccountRuntimeInfo) {
	m.mu.Lock()
	cp := acc
	if acc.AutoResetDays != nil {
		d := *acc.AutoResetDays
		cp.AutoResetDays = &d
	}
	if acc.Enabled != nil {
		en := *acc.Enabled
		cp.Enabled = &en
	}
	m.accounts[acc.ID] = cp
	m.mu.Unlock()
}

// Snapshot returns the most recent QuotaSnapshotUpdate recorded for accountID.
func (m *MemoryAccountBackend) Snapshot(accountID int64) (QuotaSnapshotUpdate, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.snapshots[accountID]
	return s, ok
}

// QuotaUpdateCalls returns the total number of UpdateQuotaSnapshot calls executed.
func (m *MemoryAccountBackend) QuotaUpdateCalls() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.updateCalls
}

// RejectedReason returns any recorded AUTH_REJECTED reason for accountID.
func (m *MemoryAccountBackend) RejectedReason(accountID int64) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.rejected[accountID]
}

func (m *MemoryAccountBackend) GetAccount(_ context.Context, accountID int64) (*AccountRuntimeInfo, error) {
	m.mu.RLock()
	acc, ok := m.accounts[accountID]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrAccountNotFound
	}
	cp := acc
	return &cp, nil
}

func (m *MemoryAccountBackend) ListAccounts(_ context.Context) ([]AccountRuntimeInfo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]AccountRuntimeInfo, 0, len(m.accounts))
	for _, a := range m.accounts {
		out = append(out, a)
	}
	return out, nil
}

func (m *MemoryAccountBackend) ListExpiringAccounts(_ context.Context, before time.Time) ([]AccountRuntimeInfo, error) {
	cutoff := before.Unix()
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []AccountRuntimeInfo
	for _, a := range m.accounts {
		if !a.IsEnabled() {
			continue
		}
		exp := effectiveTokenExpiry(a.ResolvedCredentials())
		if exp > 0 && exp <= cutoff {
			out = append(out, a)
		}
	}
	return out, nil
}

func (m *MemoryAccountBackend) SaveRefreshedCredentials(_ context.Context, up TokenRefreshUpdate) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	acc, ok := m.accounts[up.AccountID]
	if !ok {
		return ErrAccountNotFound
	}
	if acc.ResolvedCredentials().RefreshToken != up.UsedRefreshToken {
		return hubcore.ErrCredentialsChanged
	}
	acc.Credentials = up.Credentials
	acc.Email = cmp.Or(up.Email, acc.Email)
	acc.ChatGPTAccountID = cmp.Or(up.ChatGPTAccountID, acc.ChatGPTAccountID)
	acc.PlanType = cmp.Or(up.PlanType, acc.PlanType)
	acc.SubscriptionActiveUntil = up.SubscriptionActiveUntil
	acc.Credentials.SubscriptionActiveUntil = up.SubscriptionActiveUntil
	acc.InstallationID = cmp.Or(up.InstallationID, acc.InstallationID)
	st := strings.ToLower(strings.TrimSpace(acc.Status))
	if st == "error" || st == "auth_expired" {
		acc.Status = "active"
		acc.StatusReason = ""
	}
	delete(m.rejected, up.AccountID)
	m.accounts[up.AccountID] = acc
	return nil
}

func (m *MemoryAccountBackend) MarkRefreshRejected(_ context.Context, accountID int64, usedRefreshToken, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if acc, ok := m.accounts[accountID]; ok && acc.ResolvedCredentials().RefreshToken != usedRefreshToken {
		return hubcore.ErrCredentialsChanged
	}
	m.rejected[accountID] = reason
	if acc, ok := m.accounts[accountID]; ok {
		acc.Status = "auth_expired"
		acc.StatusReason = reason
		m.accounts[accountID] = acc
	}
	return nil
}

func (m *MemoryAccountBackend) UpdateQuotaSnapshot(_ context.Context, accountID int64, snap QuotaSnapshotUpdate) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updateCalls++
	prev := m.snapshots[accountID]
	merged := mergeQuotaSnapshot(prev, snap)
	m.snapshots[accountID] = merged
	if acc, ok := m.accounts[accountID]; ok {
		if snap.PlanType != "" {
			acc.PlanType = snap.PlanType
			acc.Credentials.PlanType = snap.PlanType
		}
		if snap.ClearAutoLimitReason && strings.EqualFold(strings.TrimSpace(acc.Status), "rate_limited") {
			acc.Status = "active"
			acc.StatusReason = ""
		}
		m.accounts[accountID] = acc
	}
	return nil
}

func (m *MemoryAccountBackend) SaveProxyTimezone(_ context.Context, accountID int64, timezone, proxyFP string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	acc, ok := m.accounts[accountID]
	if !ok {
		return ErrAccountNotFound
	}
	acc.ProxyTimezone, acc.ProxyTimezoneFP = timezone, proxyFP
	m.accounts[accountID] = acc
	return nil
}

func mergeQuotaSnapshot(prev, next QuotaSnapshotUpdate) QuotaSnapshotUpdate {
	out := prev
	if !next.ObservedAt.IsZero() {
		out.ObservedAt = next.ObservedAt
	}
	if next.PlanType != "" {
		out.PlanType = next.PlanType
	}
	if next.PlanVerifiedAt != nil {
		out.PlanVerifiedAt = next.PlanVerifiedAt
	}
	if next.Quota5hPercent != nil {
		out.Quota5hPercent = next.Quota5hPercent
	}
	if next.Quota5hResetAt != nil {
		out.Quota5hResetAt = next.Quota5hResetAt
	}
	if next.Quota7dPercent != nil {
		out.Quota7dPercent = next.Quota7dPercent
	}
	if next.Quota7dResetAt != nil {
		out.Quota7dResetAt = next.Quota7dResetAt
	}
	if next.ResetCreditsAvailable != nil {
		out.ResetCreditsAvailable = next.ResetCreditsAvailable
	}
	if next.ResetCreditsUpdatedAt != nil {
		out.ResetCreditsUpdatedAt = next.ResetCreditsUpdatedAt
	}
	if next.CreditsHasCredits != nil {
		out.CreditsHasCredits = next.CreditsHasCredits
	}
	if next.CreditsUnlimited != nil {
		out.CreditsUnlimited = next.CreditsUnlimited
	}
	if next.CreditsBalance != nil {
		out.CreditsBalance = next.CreditsBalance
	}
	if next.ClearAutoLimitReason {
		out.ClearAutoLimitReason = true
	}
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	return maps.Clone(in)
}
