package store

import (
	"context"
	"fmt"
	"strings"

	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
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
	cleanIDs := normalizeUniqueAccountIDs(ids)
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

func normalizeUniqueAccountIDs(ids []int64) []int64 {
	if len(ids) == 0 {
		return nil
	}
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

// ListAccountsByKeyHashes batch-resolves active account API key SHA-256 hashes (or raw keys)
// to their redacted AccountViews, keyed by lowercase SHA-256 hex hash.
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

	var accRows []GPTAccount
	if err := s.db.WithContext(ctx).Where("id IN ?", accountIDs).Find(&accRows).Error; err != nil {
		return nil, fmt.Errorf("store: list accounts by ids: %w", err)
	}
	accByID := make(map[int64]GPTAccount, len(accRows))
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

func collectDistinctAccountIDs(keyRows []APIKey) []int64 {
	idSet := make(map[int64]bool, len(keyRows))
	out := make([]int64, 0, len(keyRows))
	for _, kr := range keyRows {
		if kr.AccountID != nil && *kr.AccountID > 0 && !idSet[*kr.AccountID] {
			idSet[*kr.AccountID] = true
			out = append(out, *kr.AccountID)
		}
	}
	return out
}

func normalizeUniqueKeyHashes(items []string) []string {
	if len(items) == 0 {
		return nil
	}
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
		like := "%" + escapeILIKE(search) + "%"
		q = q.Where("name ILIKE ? OR email ILIKE ? OR chatgpt_account_id ILIKE ?", like, like, like)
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

	var rows []GPTAccount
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

func toAccountView(a GPTAccount, rawKey, keyPrefix string) AccountView {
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
		AccountAutomationState:  a.AccountAutomationState,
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

func escapeILIKE(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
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
