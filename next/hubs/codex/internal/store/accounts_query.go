package store

import (
	"context"
	"fmt"
	"strings"

	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// ListAccountStatuses loads only id, status, and token_expires_at for all GPT accounts without loading or decrypting keys/credentials.
func (s *Store) ListAccountStatuses(ctx context.Context) ([]AccountStatusRow, error) {
	var rows []AccountStatusRow
	err := s.db.WithContext(ctx).
		Model(&GPTAccount{}).
		Select("id, status, token_expires_at").
		Order("id ASC").
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("store: list account statuses: %w", err)
	}
	return rows, nil
}

// ListAccountSummariesByIDs batch-loads redacted AccountViews for the requested account IDs
// without loading or decrypting credentials_enc or api_keys.
func (s *Store) ListAccountSummariesByIDs(ctx context.Context, ids []int64) ([]AccountView, error) {
	cleanIDs := subhubstore.UniqueIDs(ids)
	if len(cleanIDs) == 0 {
		return []AccountView{}, nil
	}
	var rows []GPTAccount
	if err := s.db.WithContext(ctx).Where("id IN ?", cleanIDs).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("store: list account summaries by ids: %w", err)
	}
	out := make([]AccountView, 0, len(rows))
	for _, r := range rows {
		out = append(out, toAccountView(r, "", ""))
	}
	return out, nil
}

// ListAccountsByKeyHashes batch-resolves active account API key SHA-256 hashes (or raw keys)
// to their redacted AccountViews, keyed by lowercase SHA-256 hex hash.
func (s *Store) ListAccountsByKeyHashes(ctx context.Context, keysOrHashes []string) (map[string]AccountView, error) {
	keys, err := s.AccountKeysByHash(ctx, keysOrHashes)
	if err != nil || len(keys) == 0 {
		return map[string]AccountView{}, err
	}
	ids := make([]int64, 0, len(keys))
	for _, key := range keys {
		ids = append(ids, *key.AccountID)
	}
	var rows []GPTAccount
	if err := s.db.WithContext(ctx).Where("id IN ?", subhubstore.UniqueIDs(ids)).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("store: list accounts by ids: %w", err)
	}
	byID := make(map[int64]GPTAccount, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	out := make(map[string]AccountView, len(keys))
	for hash, key := range keys {
		if acc, ok := byID[*key.AccountID]; ok {
			out[hash] = toAccountView(acc, "", key.KeyPrefix)
		}
	}
	return out, nil
}

// GetAccountViewByID returns the redacted AccountView for a single account ID.
func (s *Store) GetAccountViewByID(ctx context.Context, id int64) (*AccountView, error) {
	views, _, err := s.ListAccounts(ctx, ListAccountsFilter{IDs: []int64{id}, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(views) == 0 {
		return nil, ErrNotFound
	}
	return &views[0], nil
}

// ListAccounts returns redacted GPT accounts with their active bound cxh_ak_... keys.
func (s *Store) ListAccounts(ctx context.Context, filter ListAccountsFilter) ([]AccountView, int64, error) {
	q := s.db.WithContext(ctx).Model(&GPTAccount{})
	if st := strings.TrimSpace(filter.Status); st != "" {
		q = q.Where("status = ?", st)
	}
	if pt := strings.TrimSpace(filter.PlanType); pt != "" {
		q = q.Where("plan_type = ?", pt)
	}
	if len(filter.IDs) > 0 {
		q = q.Where("id IN ?", filter.IDs)
	}
	if search := strings.TrimSpace(filter.Search); search != "" {
		like := "%" + subhubstore.EscapeLike(search) + "%"
		q = q.Where("name ILIKE ? OR email ILIKE ? OR chatgpt_account_id ILIKE ?", like, like, like)
	}

	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("store: count accounts: %w", err)
	}
	if total == 0 {
		return []AccountView{}, 0, nil
	}

	q = q.Order(subhubstore.AccountOrder(filter.OrderBy))
	q = subhubstore.Page{Page: filter.Page, PageSize: filter.PageSize, Limit: filter.Limit, Offset: filter.Offset}.Apply(q)

	var rows []GPTAccount
	if err := q.Find(&rows).Error; err != nil {
		return nil, 0, fmt.Errorf("store: list accounts: %w", err)
	}

	keyMap, err := s.ActiveAccountKeys(ctx, accountIDs(rows))
	if err != nil {
		return nil, 0, err
	}

	views := make([]AccountView, 0, len(rows))
	for _, r := range rows {
		info := keyMap[r.ID]
		views = append(views, toAccountView(r, info.Raw, info.Prefix))
	}
	return views, total, nil
}

func toAccountView(a GPTAccount, rawKey, keyPrefix string) AccountView {
	autoState := a.AccountAutomationState
	if strings.TrimSpace(autoState.TelemetryMode) == "" {
		autoState.TelemetryMode = AutoModeInherit
	}
	return AccountView{
		ID:                      a.ID,
		Name:                    a.Name,
		AuthType:                a.AuthType,
		Email:                   a.Email,
		ChatGPTAccountID:        a.ChatGPTAccountID,
		PlanType:                a.PlanType,
		SubscriptionActiveUntil: a.SubscriptionActiveUntil,
		SubscriptionVerifiedAt:  a.SubscriptionVerifiedAt,
		InstallationID:          a.InstallationID,
		Originator:              a.Originator,
		UserAgent:               a.UserAgent,
		PinUserAgentVersion:     a.PinUserAgentVersion,
		ProxyDisplay:            a.ProxyDisplay,
		HasProxy:                len(a.ProxyEnc) > 0,
		TokenExpiresAt:          a.TokenExpiresAt,
		Status:                  a.Status,
		StatusReason:            a.StatusReason,
		AccountQuotaState:       a.AccountQuotaState,
		AccountAutomationState:  autoState,
		AccountTimezoneState:    a.AccountTimezoneState,
		TotalRequests:           a.TotalRequests,
		LastUsedAt:              a.LastUsedAt,
		LastError:               a.LastError,
		LastErrorAt:             a.LastErrorAt,
		AccountAPIKey:           rawKey,
		AccountAPIKeyPrefix:     keyPrefix,
		CreatedAt:               a.CreatedAt,
		UpdatedAt:               a.UpdatedAt,
	}
}
