package store

import (
	"context"
	"fmt"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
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
	tok, err := s.decryptAccountTokens(acc.ID, acc.CredentialsEnc)
	if err != nil {
		return nil, err
	}
	proxyURL, err := s.DecryptAccountProxy(acc.ID, acc.ProxyEnc)
	if err != nil {
		return nil, err
	}
	keyMap, err := s.loadActiveAccountKeys(ctx, []Account{acc})
	if err != nil {
		return nil, err
	}
	ki := keyMap[acc.ID]
	return &AccountRuntime{
		Account:        toAccountView(acc, ki.raw, ki.prefix),
		Tokens:         tok,
		ProxyURL:       strings.TrimSpace(proxyURL),
		AccountAPIKey:  ki.raw,
		ActiveAPIKeyID: ki.id,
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
		like := "%" + escapeILIKE(search) + "%"
		q = q.Where("name ILIKE ? OR email ILIKE ? OR subject_id ILIKE ? OR project_id ILIKE ?", like, like, like, like)
	}

	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("store: count accounts: %w", err)
	}
	if total == 0 {
		return []AccountView{}, 0, nil
	}

	q = q.Order(accountOrderClause(filter.OrderBy))
	limit, offset := resolvePagination(filter)
	if limit > 0 {
		q = q.Limit(limit).Offset(offset)
	}

	var rows []Account
	if err := q.Find(&rows).Error; err != nil {
		return nil, 0, fmt.Errorf("store: list accounts: %w", err)
	}
	keyMap, err := s.loadActiveAccountKeys(ctx, rows)
	if err != nil {
		return nil, 0, err
	}
	views := make([]AccountView, 0, len(rows))
	for _, r := range rows {
		info := keyMap[r.ID]
		views = append(views, toAccountView(r, info.raw, info.prefix))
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
	cleanIDs := normalizeUniqueAccountIDs(ids)
	if len(cleanIDs) == 0 {
		return []AccountView{}, nil
	}
	var rows []Account
	if err := s.db.WithContext(ctx).Where("id IN ?", cleanIDs).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("store: list account summaries by ids: %w", err)
	}
	prefixes, err := s.loadActiveKeyPrefixes(ctx, cleanIDs)
	if err != nil {
		return nil, err
	}
	out := make([]AccountView, 0, len(rows))
	for _, r := range rows {
		out = append(out, toAccountView(r, "", prefixes[r.ID]))
	}
	return out, nil
}

// ListAccountsByKeyHashes batch-resolves active account API keys or SHA-256 hashes to AccountViews.
func (s *Store) ListAccountsByKeyHashes(ctx context.Context, keysOrHashes []string) (map[string]AccountView, error) {
	hashes := normalizeUniqueKeyHashes(keysOrHashes)
	if len(hashes) == 0 {
		return map[string]AccountView{}, nil
	}
	var keyRows []APIKey
	err := s.db.WithContext(ctx).
		Where("kind = ? AND status = ? AND key_hash IN ?", crypto.KeyKindAccount, StatusActive, hashes).
		Find(&keyRows).Error
	if err != nil {
		return nil, fmt.Errorf("store: list account keys by hash: %w", err)
	}
	accountIDs := collectDistinctAccountIDs(keyRows)
	if len(accountIDs) == 0 {
		return map[string]AccountView{}, nil
	}
	var accRows []Account
	if err := s.db.WithContext(ctx).Where("id IN ?", accountIDs).Find(&accRows).Error; err != nil {
		return nil, fmt.Errorf("store: list accounts by ids: %w", err)
	}
	accByID := make(map[int64]Account, len(accRows))
	for _, a := range accRows {
		accByID[a.ID] = a
	}
	out := make(map[string]AccountView, len(keyRows))
	for _, kr := range keyRows {
		if kr.AccountID == nil {
			continue
		}
		if acc, ok := accByID[*kr.AccountID]; ok {
			out[kr.KeyHash] = toAccountView(acc, "", kr.KeyPrefix)
		}
	}
	return out, nil
}

func (s *Store) loadActiveKeyPrefixes(ctx context.Context, ids []int64) (map[int64]string, error) {
	var keyRows []APIKey
	err := s.db.WithContext(ctx).
		Select("account_id, key_prefix").
		Where("kind = ? AND status = ? AND account_id IN ?", crypto.KeyKindAccount, StatusActive, ids).
		Order("id DESC").
		Find(&keyRows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[int64]string, len(keyRows))
	for _, kr := range keyRows {
		if kr.AccountID != nil {
			if _, exists := out[*kr.AccountID]; !exists {
				out[*kr.AccountID] = kr.KeyPrefix
			}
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

func normalizeUniqueAccountIDs(ids []int64) []int64 {
	seen := make(map[int64]bool, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func collectDistinctAccountIDs(keyRows []APIKey) []int64 {
	seen := make(map[int64]bool, len(keyRows))
	out := make([]int64, 0, len(keyRows))
	for _, kr := range keyRows {
		if kr.AccountID != nil && *kr.AccountID > 0 && !seen[*kr.AccountID] {
			seen[*kr.AccountID] = true
			out = append(out, *kr.AccountID)
		}
	}
	return out
}

func normalizeUniqueKeyHashes(items []string) []string {
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		h := crypto.NormalizeKeyHash(raw)
		if h != "" && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}

func escapeILIKE(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func accountOrderClause(orderBy string) clause.OrderByColumn {
	switch strings.ToLower(strings.TrimSpace(orderBy)) {
	case "id_asc":
		return clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: false}
	case "created_desc":
		return clause.OrderByColumn{Column: clause.Column{Name: "created_at"}, Desc: true}
	case "last_used_desc":
		return clause.OrderByColumn{Column: clause.Column{Name: "last_used_at"}, Desc: true}
	default:
		return clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}
	}
}

func resolvePagination(f ListAccountsFilter) (limit, offset int) {
	if f.PageSize > 0 {
		page := max(f.Page, 1)
		return f.PageSize, (page - 1) * f.PageSize
	}
	if f.Limit > 0 {
		return f.Limit, max(f.Offset, 0)
	}
	return 0, 0
}
