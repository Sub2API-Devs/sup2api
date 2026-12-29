package httpapi

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

var ErrAccountNotFound = errors.New("account not found")

// StoreAccountBackend adapts *store.Store to engine.AccountBackend (and hubcore.TokenBackend).
type StoreAccountBackend struct {
	st *store.Store
}

// NewStoreAccountBackend wraps st as an engine.AccountBackend.
func NewStoreAccountBackend(st *store.Store) *StoreAccountBackend {
	return &StoreAccountBackend{st: st}
}

// LoadTokens implements hubcore.TokenBackend.
func (b *StoreAccountBackend) LoadTokens(ctx context.Context, accountID int64) (hubcore.AccountView, hubcore.TokenState, error) {
	rt, err := b.st.GetAccountRuntime(ctx, accountID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return hubcore.AccountView{}, hubcore.TokenState{}, ErrAccountNotFound
		}
		return hubcore.AccountView{}, hubcore.TokenState{}, err
	}
	v := rt.Account
	var exp time.Time
	if rt.Tokens.ExpiresAt > 0 {
		exp = time.Unix(rt.Tokens.ExpiresAt, 0).UTC()
	} else if v.TokenExpiresAt != nil {
		exp = v.TokenExpiresAt.UTC()
	}
	av := hubcore.AccountView{
		ID:             v.ID,
		Name:           v.Name,
		AuthType:       v.AuthType,
		Email:          v.Email,
		SubjectID:      v.SubjectID,
		PlanType:       v.PlanType,
		Status:         v.Status,
		TokenExpiresAt: v.TokenExpiresAt,
		ProxyURL:       rt.ProxyURL,
	}
	ts := hubcore.TokenState{
		AccessToken:  rt.Tokens.AccessToken,
		RefreshToken: rt.Tokens.RefreshToken,
		ExpiresAt:    exp,
	}
	return av, ts, nil
}

// SaveTokens implements hubcore.TokenBackend.
func (b *StoreAccountBackend) SaveTokens(ctx context.Context, accountID int64, next hubcore.TokenState, _ hubcore.RefreshOutput) error {
	rt, err := b.st.GetAccountRuntime(ctx, accountID)
	if err != nil {
		return err
	}
	tok := rt.Tokens
	tok.AccessToken = next.AccessToken
	if strings.TrimSpace(next.RefreshToken) != "" {
		tok.RefreshToken = next.RefreshToken
	}
	if !next.ExpiresAt.IsZero() {
		tok.ExpiresAt = next.ExpiresAt.Unix()
	}
	if err := b.st.UpdateAccountTokens(ctx, accountID, tok, nil); err != nil {
		return err
	}
	_, _ = b.st.TransitionAccountStatus(ctx, accountID, store.StatusActive, "", store.StatusAuthExpired)
	return nil
}

// MarkRefreshRejected implements hubcore.TokenBackend.
func (b *StoreAccountBackend) MarkRefreshRejected(ctx context.Context, accountID int64, reason string) error {
	_, err := b.st.TransitionAccountStatus(ctx, accountID, store.StatusAuthExpired, reason, store.AllAccountStatuses...)
	return err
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
		})
	}
	return out, nil
}

// SaveAccountQuota persists quota_json, weekly_reset_unix, and optional discovered profile fields.
func (b *StoreAccountBackend) SaveAccountQuota(ctx context.Context, accountID int64, quotaJSON string, weeklyResetUnix int64, prof *engine.DiscoveredProfile) error {
	return b.st.UpdateAccountQuotaJSON(ctx, accountID, quotaJSON, weeklyResetUnix, toStoreProfilePatch(prof))
}

// SaveAccountEgress persists egress_json on accountID.
func (b *StoreAccountBackend) SaveAccountEgress(ctx context.Context, accountID int64, egressJSON string) error {
	return b.st.UpdateAccountEgressJSON(ctx, accountID, egressJSON)
}

// SaveRotatedRefreshToken persists an ACP-rotated refresh_token or discovered email without losing access_token.
func (b *StoreAccountBackend) SaveRotatedRefreshToken(ctx context.Context, accountID int64, newRefreshToken, discoveredEmail string) error {
	rt, err := b.st.GetAccountRuntime(ctx, accountID)
	if err != nil {
		return err
	}
	tok := rt.Tokens
	if strings.TrimSpace(newRefreshToken) != "" {
		tok.RefreshToken = strings.TrimSpace(newRefreshToken)
	}
	var patch *store.AccountProfilePatch
	if cleanEmail := strings.TrimSpace(discoveredEmail); cleanEmail != "" && rt.Account.Email == "" {
		patch = &store.AccountProfilePatch{Email: &cleanEmail}
	}
	return b.st.UpdateAccountTokens(ctx, accountID, tok, patch)
}

// RecordVerificationRequired persists verification_required state and verify_url.
func (b *StoreAccountBackend) RecordVerificationRequired(ctx context.Context, accountID int64, verifyURL, reason, callErr string, recordCall bool) error {
	return b.st.RecordVerificationRequired(ctx, accountID, verifyURL, reason, callErr, recordCall)
}

// RecordAccountBanned persists account_banned state, ban_code, and appeal_url.
func (b *StoreAccountBackend) RecordAccountBanned(ctx context.Context, accountID int64, banCode, appealURL, reason, callErr string, recordCall bool) error {
	return b.st.RecordAccountBanned(ctx, accountID, banCode, appealURL, reason, callErr, recordCall)
}

// ClearIssuesAndActivate clears verify_url, appeal_url, ban_code, and last_error, restoring active status.
func (b *StoreAccountBackend) ClearIssuesAndActivate(ctx context.Context, accountID int64, prof *engine.DiscoveredProfile, recordCall bool) error {
	return b.st.ClearAccountIssuesAndActivate(ctx, accountID, toStoreProfilePatch(prof), recordCall)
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

func toStoreProfilePatch(p *engine.DiscoveredProfile) *store.AccountProfilePatch {
	if p == nil {
		return nil
	}
	out := &store.AccountProfilePatch{}
	if p.Email != "" {
		e := p.Email
		out.Email = &e
	}
	if p.SubjectID != "" {
		s := p.SubjectID
		out.SubjectID = &s
	}
	if p.PlanType != "" {
		pt := p.PlanType
		out.PlanType = &pt
	}
	if p.PlanLabel != "" {
		pl := p.PlanLabel
		out.PlanLabel = &pl
	}
	if p.ProjectID != "" {
		pr := p.ProjectID
		out.ProjectID = &pr
	}
	return out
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
	return eng.UpdateSettings(raw)
}
