package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

const (
	defaultAccountName = "grok-account"
	defaultAuthType    = "grok_oauth"
	maxKeyName         = 128
)

// proxyChange is a validated change of an account's proxy.
type proxyChange struct {
	set        bool
	url        string
	maskedText string
}

func newProxyChange(raw string, clear bool) (proxyChange, error) {
	if clear {
		return proxyChange{set: true}, nil
	}
	if strings.TrimSpace(raw) == "" {
		return proxyChange{}, nil
	}
	norm, masked, err := crypto.ValidateAndMaskProxyURL(raw)
	if err != nil {
		return proxyChange{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	return proxyChange{set: true, url: norm, maskedText: masked}, nil
}

// UpsertAccount saves a finished authorization. A new account gets its own key and agent ID; an existing one keeps
// both, and also keeps the refresh and ID tokens the new authorization lacks when it is for the same login.
func (s *Store) UpsertAccount(ctx context.Context, in UpsertInput) (*UpsertResult, error) {
	if strings.TrimSpace(in.Tokens.AccessToken) == "" {
		return nil, fmt.Errorf("%w: access_token is required", ErrInvalidInput)
	}
	proxy, err := newProxyChange(in.ProxyURL, in.ClearProxy)
	if err != nil {
		return nil, err
	}
	if in.UpsertByIdentity {
		s.identityMu.Lock()
		defer s.identityMu.Unlock()
	}
	var out *UpsertResult
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		target := in.AccountID
		var err error
		if target == 0 && in.UpsertByIdentity {
			if target, err = findByIdentity(tx, in); err != nil {
				return err
			}
		}
		if target > 0 {
			out, err = s.reauthorizeTx(tx, target, in, proxy)
		} else {
			out, err = s.createTx(tx, in, proxy)
		}
		return err
	})
	return out, storeError("save account", err)
}

// findByIdentity returns the account in belongs to, or 0 when it is a new one. An agent ID decides alone: a gateway
// may have several accounts of one login, each with its own agent ID, and they must not end up sharing one here. An
// agent ID that is in use by another login is refused: updating that account would hand it to somebody else.
// Without an agent ID the login decides. One user may have a personal and several team logins, so a differing
// principal is another account.
func findByIdentity(tx *gorm.DB, in UpsertInput) (int64, error) {
	var rows []Account
	if in.Client.AgentID != "" {
		if err := tx.Where("agent_id = ?", in.Client.AgentID).Limit(1).Find(&rows).Error; err != nil {
			return 0, err
		}
		if len(rows) == 0 {
			return 0, nil
		}
		if switchedLogin(&rows[0], in) {
			return 0, fmt.Errorf("%w: agent_id already belongs to another xAI account", ErrDuplicate)
		}
		return rows[0].ID, nil
	}
	if in.Profile.UserID == "" && in.Email == "" {
		return 0, nil
	}
	err := tx.Where("user_id = ? AND auth_type = ?", in.Profile.UserID, cmp.Or(in.AuthType, defaultAuthType)).
		Order("id ASC").Find(&rows).Error
	if err != nil {
		return 0, err
	}
	for _, r := range rows {
		if strings.EqualFold(r.Email, in.Email) && !differs(r.PrincipalID, in.Profile.PrincipalID) && !differs(r.TeamID, in.Profile.TeamID) {
			return r.ID, nil
		}
	}
	return 0, nil
}

// differs reports whether both values are known and not the same.
func differs(a, b string) bool { return a != "" && b != "" && a != b }

func (s *Store) createTx(tx *gorm.DB, in UpsertInput, proxy proxyChange) (*UpsertResult, error) {
	now := time.Now().UTC()
	client := in.Client
	client.AgentID = cmp.Or(client.AgentID, grok.NewAgentID())
	acc := Account{
		BaseAccount: BaseAccount{
			Name:           cmp.Or(in.Name, in.Email, in.Profile.UserID, defaultAccountName),
			AuthType:       cmp.Or(in.AuthType, defaultAuthType),
			Email:          in.Email,
			CredentialsEnc: []byte{}, // sealed below: the row ID is part of the ciphertext's AAD
			TokenExpiresAt: unixTime(in.Tokens.ExpiresAt),
			Status:         StatusActive,
			CreatedAt:      now,
			UpdatedAt:      now,
		},
		Profile:         in.Profile,
		ClientOverrides: client,
	}
	if err := tx.Create(&acc).Error; err != nil {
		return nil, err
	}
	if err := s.seal(&acc, in.importedTokens(), proxy); err != nil {
		return nil, err
	}
	if err := tx.Save(&acc).Error; err != nil {
		return nil, err
	}
	key, raw, err := s.InsertAccountKeyTx(tx, acc.ID, keyName(acc.Name), now)
	if err != nil {
		return nil, err
	}
	return &UpsertResult{Account: toView(acc, raw, key.KeyPrefix), AccountAPIKey: raw, Created: true}, nil
}

func (s *Store) reauthorizeTx(tx *gorm.DB, id int64, in UpsertInput, proxy proxyChange) (*UpsertResult, error) {
	acc, err := lockAccount(tx, id)
	if err != nil {
		return nil, err
	}
	oldProxy, err := s.DecryptAccountProxy(id, acc.ProxyEnc)
	if err != nil {
		return nil, err
	}
	before := acc.ClientOverrides
	switched := switchedLogin(acc, in)
	tokens, kept := in.importedTokens(), false
	if switched {
		acc.Email, acc.Profile = in.Email, in.Profile
		acc.PlanType, acc.Billing = "", Billing{}
		acc.LastError, acc.LastErrorAt = "", nil
	} else {
		tokens, kept = s.mergeTokens(acc, in)
		acc.Email = cmp.Or(in.Email, acc.Email)
		acc.Profile = mergeProfile(acc.Profile, in.Profile)
	}
	acc.Name = cmp.Or(in.Name, acc.Name)
	acc.ClientOverrides = mergeOverrides(acc.ClientOverrides, in.Client, in.ClearClientIdentity)
	if !kept {
		acc.AuthType = cmp.Or(in.AuthType, acc.AuthType)
		acc.TokenExpiresAt = unixTime(tokens.ExpiresAt)
		acc.Status, acc.StatusReason = StatusActive, ""
	}
	acc.UpdatedAt = time.Now().UTC()
	if err := s.seal(acc, tokens, proxy); err != nil {
		return nil, err
	}
	if err := tx.Save(acc).Error; err != nil {
		return nil, err
	}
	raw, prefix, err := s.EnsureActiveAccountKeyTx(tx, id, keyName(acc.Name), acc.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &UpsertResult{
		Account:       toView(*acc, raw, prefix),
		AccountAPIKey: raw,
		SessionReset:  switched || acc.ClientOverrides != before || (proxy.set && proxy.url != oldProxy),

		KeptExistingTokens: kept,
	}, nil
}

// switchedLogin reports whether in belongs to somebody else than acc.
func switchedLogin(acc *Account, in UpsertInput) bool {
	if differs(acc.PrincipalID, in.Profile.PrincipalID) || differs(acc.TeamID, in.Profile.TeamID) {
		return true
	}
	if acc.UserID != "" && in.Profile.UserID != "" {
		return acc.UserID != in.Profile.UserID
	}
	return acc.Email != "" && in.Email != "" && !strings.EqualFold(acc.Email, in.Email)
}

func mergeProfile(old, next Profile) Profile {
	return Profile{
		UserID:        cmp.Or(next.UserID, old.UserID),
		PrincipalType: cmp.Or(next.PrincipalType, old.PrincipalType),
		PrincipalID:   cmp.Or(next.PrincipalID, old.PrincipalID),
		TeamID:        cmp.Or(next.TeamID, old.TeamID),
	}
}

func mergeOverrides(old, next ClientOverrides, clear bool) ClientOverrides {
	agent := cmp.Or(next.AgentID, old.AgentID, grok.NewAgentID())
	if clear {
		return ClientOverrides{AgentID: agent, BaseURL: cmp.Or(next.BaseURL, old.BaseURL)}
	}
	return ClientOverrides{
		AgentID:          agent,
		BaseURL:          cmp.Or(next.BaseURL, old.BaseURL),
		ClientVersion:    cmp.Or(next.ClientVersion, old.ClientVersion),
		ClientIdentifier: cmp.Or(next.ClientIdentifier, old.ClientIdentifier),
		UserAgent:        cmp.Or(next.UserAgent, old.UserAgent),
	}
}

// keyName is the name of an account's key, whose column is shorter than that of the account.
func keyName(account string) string {
	runes := []rune(account)
	return string(runes[:min(len(runes), maxKeyName)])
}

func lockAccount(tx *gorm.DB, id int64) (*Account, error) {
	var acc Account
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).Take(&acc).Error
	return &acc, err
}

// storeError keeps the package's sentinel errors and names the failed operation otherwise.
func storeError(op string, err error) error {
	switch {
	case err == nil:
		return nil
	case gormpg.IsNoRows(err):
		return ErrNotFound
	case gormpg.IsUniqueViolation(err, "idx_accounts_agent_id"):
		return fmt.Errorf("%w: agent_id is used by another account", ErrDuplicate)
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidInput), errors.Is(err, ErrDuplicate):
		return err
	}
	return fmt.Errorf("store: %s: %w", op, err)
}

func unixTime(sec int64) *time.Time {
	if sec <= 0 {
		return nil
	}
	t := time.Unix(sec, 0).UTC()
	return &t
}
