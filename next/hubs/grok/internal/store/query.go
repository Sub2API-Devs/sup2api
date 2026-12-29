package store

import (
	"context"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// GetAccountRuntime loads an account with its decrypted tokens and proxy.
func (s *Store) GetAccountRuntime(ctx context.Context, id int64) (*AccountRuntime, error) {
	var acc Account
	if err := s.db.WithContext(ctx).Where("id = ?", id).Take(&acc).Error; err != nil {
		return nil, storeError("get account", err)
	}
	keys, err := s.ActiveAccountKeyRefs(ctx, []int64{id})
	if err != nil {
		return nil, err
	}
	rt := &AccountRuntime{Account: acc, ActiveAPIKeyID: keys[id].ID}
	if rt.Tokens, err = s.openTokens(&acc); err != nil {
		return nil, err
	}
	if rt.ProxyURL, err = s.DecryptAccountProxy(id, acc.ProxyEnc); err != nil {
		return nil, err
	}
	return rt, nil
}

// GetAccountView returns one account with its key.
func (s *Store) GetAccountView(ctx context.Context, id int64) (*AccountView, error) {
	var acc Account
	if err := s.db.WithContext(ctx).Where("id = ?", id).Take(&acc).Error; err != nil {
		return nil, storeError("get account", err)
	}
	views, err := s.viewsWithKeys(ctx, []Account{acc})
	if err != nil {
		return nil, err
	}
	return &views[0], nil
}

// ListAccounts returns one page of accounts with their keys, newest first, and the number of all matches.
func (s *Store) ListAccounts(ctx context.Context, f ListFilter) ([]AccountView, int64, error) {
	q := s.db.WithContext(ctx).Model(&Account{})
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if f.PlanType != "" {
		q = q.Where("plan_type = ?", f.PlanType)
	}
	if f.Search != "" {
		like := "%" + subhubstore.EscapeLike(f.Search) + "%"
		q = q.Where("name ILIKE ? OR email ILIKE ? OR user_id ILIKE ? OR team_id ILIKE ?", like, like, like, like)
	}
	q = q.Session(&gorm.Session{})
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, storeError("count accounts", err)
	}
	var rows []Account
	if err := q.Order("id DESC").Limit(f.PageSize).Offset((f.Page - 1) * f.PageSize).Find(&rows).Error; err != nil {
		return nil, 0, storeError("list accounts", err)
	}
	views, err := s.viewsWithKeys(ctx, rows)
	return views, total, err
}

// ListAccountSummariesByIDs returns the accounts that exist, without their keys.
func (s *Store) ListAccountSummariesByIDs(ctx context.Context, ids []int64) ([]AccountView, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []Account
	if err := s.db.WithContext(ctx).Where("id IN ?", subhubstore.UniqueIDs(ids)).Find(&rows).Error; err != nil {
		return nil, storeError("list accounts by id", err)
	}
	views := make([]AccountView, 0, len(rows))
	for _, r := range rows {
		views = append(views, toView(r, "", ""))
	}
	return views, nil
}

// ListAccountsByKeyHashes returns the accounts of active account keys by key hash. Raw keys are hashed first.
func (s *Store) ListAccountsByKeyHashes(ctx context.Context, keysOrHashes []string) (map[string]AccountView, error) {
	keys, err := s.AccountKeysByHash(ctx, keysOrHashes)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(keys))
	for _, key := range keys {
		ids = append(ids, *key.AccountID)
	}
	views, err := s.ListAccountSummariesByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]AccountView, len(keys))
	for hash, key := range keys {
		if i := slices.IndexFunc(views, func(v AccountView) bool { return v.ID == *key.AccountID }); i >= 0 {
			out[hash] = views[i]
		}
	}
	return out, nil
}

// PatchAccount applies console edits. The second result says whether the account now looks like another client: its
// proxy, agent, base URL or client identity changed.
func (s *Store) PatchAccount(ctx context.Context, id int64, patch AccountPatch) (*AccountView, bool, error) {
	proxy, err := subhubstore.PatchedProxy(patch.ProxyURL)
	if err != nil {
		return nil, false, err
	}
	reset := false
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		acc, err := subhubstore.LockAccountTx[Account](tx, id)
		if err != nil {
			return err
		}
		oldProxy, err := s.DecryptAccountProxy(id, acc.ProxyEnc)
		if err != nil {
			return err
		}
		tokens, err := s.openTokens(acc)
		if err != nil {
			return err
		}
		before := acc.ClientOverrides
		applyPatch(acc, patch)
		reset = acc.ClientOverrides != before || (proxy.Set && proxy.URL != oldProxy)
		if err := s.seal(acc, tokens, proxy); err != nil {
			return err
		}
		acc.UpdatedAt = time.Now().UTC()
		return tx.Save(acc).Error
	})
	if err != nil {
		return nil, false, storeError("patch account", err)
	}
	view, err := s.GetAccountView(ctx, id)
	return view, reset, err
}

func applyPatch(acc *Account, patch AccountPatch) {
	for dst, src := range map[*string]*string{
		&acc.Name:             patch.Name,
		&acc.BaseURL:          patch.BaseURL,
		&acc.ClientVersion:    patch.ClientVersion,
		&acc.ClientIdentifier: patch.ClientIdentifier,
		&acc.UserAgent:        patch.UserAgent,
	} {
		if src != nil {
			*dst = strings.TrimSpace(*src)
		}
	}
	// Every account keeps an agent: without one its calls would name none.
	if patch.AgentID != nil && *patch.AgentID != "" {
		acc.AgentID = *patch.AgentID
	}
}

func (s *Store) viewsWithKeys(ctx context.Context, rows []Account) ([]AccountView, error) {
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	keys, err := s.ActiveAccountKeys(ctx, ids)
	if err != nil {
		return nil, err
	}
	views := make([]AccountView, 0, len(rows))
	for _, r := range rows {
		key := keys[r.ID]
		views = append(views, toView(r, key.Raw, key.Prefix))
	}
	return views, nil
}

func toView(acc Account, rawKey, keyPrefix string) AccountView {
	return AccountView{Account: acc, HasProxy: len(acc.ProxyEnc) > 0, AccountAPIKey: rawKey, AccountAPIKeyPrefix: keyPrefix}
}
