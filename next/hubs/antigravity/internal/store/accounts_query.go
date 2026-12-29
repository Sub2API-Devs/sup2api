package store

import (
	"context"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// ListAccountPeers loads what the family-group and egress indexes need of every account, with the decrypted proxy.
func (s *Store) ListAccountPeers(ctx context.Context) ([]AccountPeerRow, error) {
	var rows []AccountPeerRow
	err := s.db.WithContext(ctx).
		Model(&Account{}).
		Select("id, email, plan_type, status, status_reason, ban_code, verify_url, weekly_reset_unix, quota_json, egress_json, proxy_enc").
		Order("id ASC").
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("store: list account peers: %w", err)
	}
	for i := range rows {
		// A proxy that cannot be decrypted stays empty: that account cannot run, and the others keep their index.
		proxyURL, _ := s.DecryptAccountProxy(rows[i].ID, rows[i].ProxyEnc)
		rows[i].ProxyURL = strings.TrimSpace(proxyURL)
	}
	return rows, nil
}

// GetAccountRuntime loads decrypted credentials, proxy URL, and active bound key for upstream execution.
func (s *Store) GetAccountRuntime(ctx context.Context, id int64) (*AccountRuntime, error) {
	if id <= 0 {
		return nil, ErrNotFound
	}
	var acc Account
	if err := s.db.WithContext(ctx).Where("id = ?", id).First(&acc).Error; err != nil {
		if gormpg.IsNoRows(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get account %d: %w", id, err)
	}
	tok, err := s.openTokens(acc.ID, acc.CredentialsEnc)
	if err != nil {
		return nil, err
	}
	proxyURL, err := s.DecryptAccountProxy(acc.ID, acc.ProxyEnc)
	if err != nil {
		return nil, err
	}
	keyMap, err := s.ActiveAccountKeys(ctx, []int64{id})
	if err != nil {
		return nil, err
	}
	ki := keyMap[acc.ID]
	return &AccountRuntime{
		Account:        toAccountView(acc, ki.Raw, ki.Prefix),
		Tokens:         tok,
		ProxyURL:       strings.TrimSpace(proxyURL),
		AccountAPIKey:  ki.Raw,
		ActiveAPIKeyID: ki.ID,
	}, nil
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

// ListAccounts returns redacted Antigravity accounts with normalized status and plan_type tier filtering.
func (s *Store) ListAccounts(ctx context.Context, filter ListAccountsFilter) ([]AccountView, int64, error) {
	q := s.db.WithContext(ctx).Model(&Account{})
	q = applyStatusFilter(q, filter.Status)
	q = applyPlanTypeFilter(q, filter.PlanType)
	if len(filter.IDs) > 0 {
		q = q.Where("id IN ?", filter.IDs)
	}
	if search := strings.TrimSpace(filter.Search); search != "" {
		like := "%" + subhubstore.EscapeLike(search) + "%"
		q = q.Where("name ILIKE ? OR email ILIKE ? OR subject_id ILIKE ? OR project_id ILIKE ?", like, like, like, like)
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

	var rows []Account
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

// applyStatusFilter aligns list status filtering 1:1 with GetOverviewStats mutually exclusive buckets.
func applyStatusFilter(q *gorm.DB, rawStatus string) *gorm.DB {
	st := strings.TrimSpace(rawStatus)
	if st == "" {
		return q
	}
	lower := strings.ToLower(st)
	switch lower {
	case "banned":
		return q.Where("ban_code <> ?", "")
	case "verification_required":
		return q.Where("ban_code = ? AND (verify_url <> ? OR status_reason LIKE ?)", "", "", "verification_required%")
	case StatusError, StatusActive, StatusRateLimited, StatusAuthExpired:
		return q.Where("status = ? AND ban_code = ? AND verify_url = ? AND status_reason NOT LIKE ?", lower, "", "", "verification_required%")
	default:
		return q.Where("status = ?", st)
	}
}

// applyPlanTypeFilter implements contract §2.4 tier group matching.
func applyPlanTypeFilter(q *gorm.DB, rawPlan string) *gorm.DB {
	pt := strings.TrimSpace(rawPlan)
	if pt == "" {
		return q
	}
	switch strings.ToLower(pt) {
	case "g1-ultra-tier":
		return q.Where("LOWER(plan_type) IN ?", []string{"g1-ultra-tier", "g1-ultra-lite-tier"})
	case "g1-pro-tier":
		return q.Where("LOWER(plan_type) IN ?", []string{"g1-pro-tier", "g1-pro-plus-tier", "acp-paid-tier", "acp-tier"})
	case "free-tier":
		return q.Where("LOWER(plan_type) IN ?", []string{"free-tier", "standard-tier"})
	default:
		return q.Where("LOWER(plan_type) = LOWER(?)", pt)
	}
}

// ListAccountSummariesByIDs batch-loads redacted AccountViews with key_prefix for the given IDs.
func (s *Store) ListAccountSummariesByIDs(ctx context.Context, ids []int64) ([]AccountView, error) {
	cleanIDs := subhubstore.UniqueIDs(ids)
	if len(cleanIDs) == 0 {
		return []AccountView{}, nil
	}
	var rows []Account
	if err := s.db.WithContext(ctx).Where("id IN ?", cleanIDs).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("store: list account summaries by ids: %w", err)
	}
	keys, err := s.ActiveAccountKeyRefs(ctx, cleanIDs)
	if err != nil {
		return nil, err
	}
	out := make([]AccountView, 0, len(rows))
	for _, r := range rows {
		out = append(out, toAccountView(r, "", keys[r.ID].Prefix))
	}
	return out, nil
}

// ListAccountsByKeyHashes batch-resolves active account API keys or SHA-256 hashes to AccountViews.
func (s *Store) ListAccountsByKeyHashes(ctx context.Context, keysOrHashes []string) (map[string]AccountView, error) {
	keys, err := s.AccountKeysByHash(ctx, keysOrHashes)
	if err != nil || len(keys) == 0 {
		return map[string]AccountView{}, err
	}
	ids := make([]int64, 0, len(keys))
	for _, key := range keys {
		ids = append(ids, *key.AccountID)
	}
	var rows []Account
	if err := s.db.WithContext(ctx).Where("id IN ?", subhubstore.UniqueIDs(ids)).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("store: list accounts by ids: %w", err)
	}
	byID := make(map[int64]Account, len(rows))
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

func toAccountView(a Account, rawKey, keyPrefix string) AccountView {
	return AccountView{
		ID:                 a.ID,
		Name:               a.Name,
		AuthType:           a.AuthType,
		Email:              a.Email,
		KeyPrefix:          keyPrefix,
		HasProxy:           len(a.ProxyEnc) > 0,
		ProxyDisplay:       a.ProxyDisplay,
		TokenExpiresAt:     a.TokenExpiresAt,
		Status:             a.Status,
		StatusReason:       a.StatusReason,
		AccountProfile:     a.AccountProfile,
		AccountHealthState: a.AccountHealthState,
		TotalRequests:      a.TotalRequests,
		LastUsedAt:         a.LastUsedAt,
		LastError:          a.LastError,
		LastErrorAt:        a.LastErrorAt,
		AccountAPIKey:      rawKey,
		CreatedAt:          a.CreatedAt,
		UpdatedAt:          a.UpdatedAt,
	}
}
