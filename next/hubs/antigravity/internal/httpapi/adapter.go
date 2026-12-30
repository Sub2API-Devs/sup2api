package httpapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
)

// ErrAccountNotFound is a store.ErrNotFound.
var ErrAccountNotFound = fmt.Errorf("account: %w", store.ErrNotFound)

// StoreAccountBackend adapts *store.Store to engine.AccountBackend.
type StoreAccountBackend struct {
	st *store.Store
}

// NewStoreAccountBackend wraps st as an engine.AccountBackend.
func NewStoreAccountBackend(st *store.Store) *StoreAccountBackend {
	return &StoreAccountBackend{st: st}
}

// SaveAccountState stores what agy brought back from a run with usedRefreshToken.
func (b *StoreAccountBackend) SaveAccountState(ctx context.Context, accountID int64, usedRefreshToken string, up engine.AccountStateUpdate) error {
	next := store.AccountStateUpdate{
		RefreshToken:   up.RefreshToken,
		AccessToken:    up.AccessToken,
		Email:          up.Email,
		AccountProfile: store.AccountProfile{ProjectID: up.ProjectID, PlanType: up.PlanType, PlanLabel: up.PlanLabel},
	}
	if !up.ExpiresAt.IsZero() {
		next.ExpiresAt = up.ExpiresAt.Unix()
	}
	return b.st.SaveAccountState(ctx, accountID, usedRefreshToken, next)
}

// GetAccountRecord loads decrypted runtime state and active API key ID for accountID.
func (b *StoreAccountBackend) GetAccountRecord(ctx context.Context, accountID int64) (*engine.AccountRecord, error) {
	rec, _, err := b.GetAccountRecordWithKeyID(ctx, accountID)
	return rec, err
}

// GetAccountRecordWithKeyID loads decrypted runtime state plus the active bound api_keys.id.
func (b *StoreAccountBackend) GetAccountRecordWithKeyID(ctx context.Context, accountID int64) (*engine.AccountRecord, int64, error) {
	rt, err := b.st.GetAccountRuntime(ctx, accountID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, 0, ErrAccountNotFound
		}
		return nil, 0, err
	}
	return runtimeToRecord(*rt), rt.ActiveAPIKeyID, nil
}

// FindAccountByEmail returns the only account of a Google address, or 0.
func (b *StoreAccountBackend) FindAccountByEmail(ctx context.Context, email string) (int64, error) {
	return b.st.FindAccountByEmail(ctx, email)
}

// ListAccountPeers returns non-sensitive peer rows for O(1) family-group and subnet24 indexing.
func (b *StoreAccountBackend) ListAccountPeers(ctx context.Context) ([]engine.AccountPeer, error) {
	rows, err := b.st.ListAccountPeers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]engine.AccountPeer, 0, len(rows))
	for _, r := range rows {
		out = append(out, engine.AccountPeer{
			ID:              r.ID,
			Email:           r.Email,
			PlanType:        r.PlanType,
			Status:          r.Status,
			StatusReason:    r.StatusReason,
			BanCode:         r.BanCode,
			VerifyURL:       r.VerifyURL,
			WeeklyResetUnix: r.WeeklyResetUnix,
			QuotaJSON:       r.QuotaJSON,
			EgressJSON:      r.EgressJSON,
			ProxyFP:         engine.StaticProxyFingerprint(r.ProxyURL),
		})
	}
	return out, nil
}

// ListTaintedEgress returns the exits banned accounts have used.
func (b *StoreAccountBackend) ListTaintedEgress(ctx context.Context) ([]engine.TaintedEgress, error) {
	rows, err := b.st.ListTaintedEgress(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]engine.TaintedEgress, 0, len(rows))
	for _, r := range rows {
		out = append(out, engine.TaintedEgress{IP: r.IP, ProxyFP: r.ProxyFP, SourceAccountID: r.SourceAccountID, BanCode: r.BanCode})
	}
	return out, nil
}

// SaveAccountQuota persists quota_json and weekly_reset_unix.
func (b *StoreAccountBackend) SaveAccountQuota(ctx context.Context, accountID int64, quotaJSON string, weeklyResetUnix int64) error {
	return b.st.UpdateAccountQuotaJSON(ctx, accountID, quotaJSON, weeklyResetUnix)
}

// SaveAccountEgress persists egress_json on accountID.
func (b *StoreAccountBackend) SaveAccountEgress(ctx context.Context, accountID int64, egressJSON string) error {
	return b.st.UpdateAccountEgressJSON(ctx, accountID, egressJSON)
}

// RecordVerificationRequired persists verification_required state and verify_url.
func (b *StoreAccountBackend) RecordVerificationRequired(ctx context.Context, accountID int64, verifyURL, reason, callErr string, recordCall bool) error {
	return b.st.RecordVerificationRequired(ctx, accountID, verifyURL, reason, callErr, recordCall)
}

// RecordAccountBanned persists account_banned state, ban_code, and appeal_url, and remembers the account's exit.
func (b *StoreAccountBackend) RecordAccountBanned(ctx context.Context, accountID int64, banCode, appealURL, reason, callErr string, recordCall bool) error {
	if err := b.st.RecordAccountBanned(ctx, accountID, banCode, appealURL, reason, callErr, recordCall); err != nil {
		return err
	}
	rt, err := b.st.GetAccountRuntime(ctx, accountID)
	if err != nil {
		return err
	}
	exit := store.TaintedEgress{
		ProxyFP:         engine.StaticProxyFingerprint(rt.ProxyURL),
		SourceAccountID: accountID,
		BanCode:         banCode,
	}
	if rep := engine.ParseStoredEgressJSON(rt.Account.EgressJSON); rep != nil {
		exit.IP = rep.IP
	}
	return b.st.RecordTaintedEgress(ctx, exit)
}

// ClearIssuesAndActivate clears verify_url, appeal_url, ban_code, and last_error, restoring active status.
func (b *StoreAccountBackend) ClearIssuesAndActivate(ctx context.Context, accountID int64, recordCall bool) error {
	return b.st.ClearAccountIssuesAndActivate(ctx, accountID, recordCall)
}

// RecordDataPlaneSuccess counts a completed call without lifting a ban or a pending verification.
func (b *StoreAccountBackend) RecordDataPlaneSuccess(ctx context.Context, accountID int64) error {
	return b.st.RecordDataPlaneSuccess(ctx, accountID)
}

// TransitionStatus updates account observation status.
func (b *StoreAccountBackend) TransitionStatus(ctx context.Context, accountID int64, nextStatus, reason string) error {
	_, err := b.st.TransitionAccountStatus(ctx, accountID, nextStatus, reason, store.AllAccountStatuses...)
	return err
}

// RecordCallOutcome records call counters and redacted error text (never storing 4xx client faults as last_error).
func (b *StoreAccountBackend) RecordCallOutcome(ctx context.Context, accountID int64, httpStatus int, callErr string, completed bool) error {
	return b.st.RecordCallOutcome(ctx, accountID, httpStatus, callErr, completed, time.Now().UTC())
}

func runtimeToRecord(rt store.AccountRuntime) *engine.AccountRecord {
	v := rt.Account
	var exp time.Time
	if rt.Tokens.ExpiresAt > 0 {
		exp = time.Unix(rt.Tokens.ExpiresAt, 0).UTC()
	} else if v.TokenExpiresAt != nil {
		exp = v.TokenExpiresAt.UTC()
	}
	return &engine.AccountRecord{
		ID:              v.ID,
		Name:            v.Name,
		AuthType:        v.AuthType,
		Email:           v.Email,
		SubjectID:       v.SubjectID,
		PlanType:        v.PlanType,
		PlanLabel:       cmp.Or(v.PlanLabel, engine.TierLabelFor(v.PlanType)),
		ProjectID:       v.ProjectID,
		ProxyURL:        rt.ProxyURL,
		ProxyDisplay:    v.ProxyDisplay,
		Status:          v.Status,
		StatusReason:    v.StatusReason,
		BanCode:         v.BanCode,
		VerifyURL:       v.VerifyURL,
		AppealURL:       v.AppealURL,
		WeeklyResetUnix: v.WeeklyResetUnix,
		QuotaJSON:       v.QuotaJSON,
		EgressJSON:      v.EgressJSON,
		Tokens: engine.AccountTokens{
			AccessToken:  rt.Tokens.AccessToken,
			RefreshToken: rt.Tokens.RefreshToken,
			TokenType:    rt.Tokens.TokenType,
			Scope:        rt.Tokens.Scope,
			ExpiresAt:    exp,
		},
	}
}
