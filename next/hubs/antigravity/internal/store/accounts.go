package store

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// CreateOrUpdateOAuthAccount inserts a new Antigravity account with a bound agh_ak_... key,
// or updates an existing account in place during re-authorization while preserving its key.
func (s *Store) CreateOrUpdateOAuthAccount(ctx context.Context, in UpsertAccountInput) (*AccountWithKey, error) {
	if strings.TrimSpace(in.Tokens.AccessToken) == "" && strings.TrimSpace(in.Tokens.RefreshToken) == "" {
		return nil, fmt.Errorf("%w: access_token or refresh_token is required", ErrInvalidInput)
	}

	var normProxy, proxyDisplay string
	var hasNewProxy bool
	if strings.TrimSpace(in.ProxyURL) != "" && !in.ClearProxy {
		norm, masked, pErr := crypto.ValidateAndMaskProxyURL(in.ProxyURL)
		if pErr != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidInput, pErr)
		}
		normProxy, proxyDisplay, hasNewProxy = norm, masked, true
	}

	var out *AccountWithKey
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		targetID, rErr := s.resolveUpsertTargetID(tx, in.AccountID, in.AccountAPIKey)
		if rErr != nil {
			return rErr
		}
		if targetID > 0 {
			res, uErr := s.reauthorizeAccountTx(tx, targetID, in, hasNewProxy, normProxy, proxyDisplay)
			out = res
			return uErr
		}
		res, cErr := s.createAccountTx(tx, in, normProxy, proxyDisplay)
		out = res
		return cErr
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) resolveUpsertTargetID(tx *gorm.DB, accountID int64, rawAccountKey string) (int64, error) {
	rawAccountKey = strings.TrimSpace(rawAccountKey)
	if rawAccountKey == "" {
		return accountID, nil
	}
	var keyRow APIKey
	err := tx.Where("key_hash = ? AND kind = ? AND status = ?", crypto.HashToken(rawAccountKey), crypto.KeyKindAccount, StatusActive).
		First(&keyRow).Error
	if err != nil {
		if gormpg.IsNoRows(err) && accountID > 0 {
			return accountID, nil
		}
		if gormpg.IsNoRows(err) {
			return 0, ErrNotFound
		}
		return 0, err
	}
	if keyRow.AccountID == nil || *keyRow.AccountID <= 0 {
		if accountID > 0 {
			return accountID, nil
		}
		return 0, ErrNotFound
	}
	if accountID > 0 && accountID != *keyRow.AccountID {
		return 0, fmt.Errorf("%w: account_id does not match account_api_key", ErrInvalidInput)
	}
	return *keyRow.AccountID, nil
}

func (s *Store) createAccountTx(tx *gorm.DB, in UpsertAccountInput, normProxy, proxyDisplay string) (*AccountWithKey, error) {
	now := time.Now().UTC()
	name := cmp.Or(strings.TrimSpace(in.Name), strings.TrimSpace(in.Email), strings.TrimSpace(in.SubjectID), "antigravity-account")
	authType := cmp.Or(strings.TrimSpace(in.AuthType), "google_oauth")
	initStatus := cmp.Or(strings.TrimSpace(in.Status), StatusActive)
	verifyURL := strings.TrimSpace(in.VerifyURL)
	statusReason := strings.TrimSpace(in.StatusReason)
	if verifyURL != "" && initStatus == StatusActive {
		initStatus = StatusError
		statusReason = cmp.Or(statusReason, "verification_required: account requires Google verification")
	}

	acc := Account{
		BaseAccount: subhubstore.BaseAccount{
			Name:           name,
			AuthType:       authType,
			Email:          strings.TrimSpace(in.Email),
			CredentialsEnc: []byte{},
			ProxyDisplay:   proxyDisplay,
			TokenExpiresAt: tokenExpiryTime(in.Tokens.ExpiresAt),
			Status:         initStatus,
			StatusReason:   statusReason,
			CreatedAt:      now,
			UpdatedAt:      now,
		},
		AccountProfile: AccountProfile{
			SubjectID: strings.TrimSpace(in.SubjectID),
			PlanType:  strings.TrimSpace(in.PlanType),
			PlanLabel: strings.TrimSpace(in.PlanLabel),
			ProjectID: strings.TrimSpace(in.ProjectID),
		},
		AccountHealthState: AccountHealthState{
			VerifyURL:  verifyURL,
			QuotaJSON:  "{}",
			EgressJSON: normalizeJSONObjectString(in.EgressJSON),
		},
	}
	if err := tx.Create(&acc).Error; err != nil {
		return nil, fmt.Errorf("store: create account: %w", err)
	}
	if err := s.sealCreatedAccountTx(tx, &acc, in.Tokens, normProxy); err != nil {
		return nil, err
	}
	keyRow, rawKey, err := s.InsertAccountKeyTx(tx, acc.ID, acc.Name, now)
	if err != nil {
		return nil, err
	}
	return &AccountWithKey{
		Account:       toAccountView(acc, rawKey, keyRow.KeyPrefix),
		AccountAPIKey: rawKey,
		Created:       true,
	}, nil
}

func (s *Store) sealCreatedAccountTx(tx *gorm.DB, acc *Account, tok TokenPayload, normProxy string) error {
	credsEnc, err := s.encryptAccountTokens(acc.ID, tok)
	if err != nil {
		return err
	}
	proxyEnc, err := s.EncryptAccountProxy(acc.ID, normProxy)
	if err != nil {
		return err
	}
	updates := map[string]any{"credentials_enc": credsEnc}
	if len(proxyEnc) > 0 {
		updates["proxy_enc"] = proxyEnc
	}
	if err := tx.Model(acc).Updates(updates).Error; err != nil {
		return fmt.Errorf("store: seal account %d: %w", acc.ID, err)
	}
	acc.CredentialsEnc = credsEnc
	acc.ProxyEnc = proxyEnc
	return nil
}

func (s *Store) reauthorizeAccountTx(
	tx *gorm.DB,
	targetID int64,
	in UpsertAccountInput,
	hasNewProxy bool,
	normProxy, proxyDisplay string,
) (*AccountWithKey, error) {
	var acc Account
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", targetID).First(&acc).Error
	if err != nil {
		if gormpg.IsNoRows(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: lock account %d: %w", targetID, err)
	}

	sameIdentity := isSameGoogleAccount(&acc, in)
	switched := isGoogleAccountSwitched(&acc, in)
	mergedTokens := s.mergeReauthTokens(acc.ID, acc.CredentialsEnc, in.Tokens, sameIdentity)
	credsEnc, err := s.encryptAccountTokens(acc.ID, mergedTokens)
	if err != nil {
		return nil, err
	}
	proxyChanged, proxyEnc, err := s.resolveReauthProxy(acc, in.ClearProxy, hasNewProxy, normProxy)
	if err != nil {
		return nil, err
	}
	applyReauthFields(&acc, in, credsEnc, mergedTokens, switched, proxyChanged, hasNewProxy, proxyEnc, proxyDisplay)

	if err := tx.Save(&acc).Error; err != nil {
		return nil, fmt.Errorf("store: update reauthorized account %d: %w", targetID, err)
	}
	rawKey, keyPrefix, err := s.EnsureActiveAccountKeyTx(tx, acc.ID, acc.Name, acc.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &AccountWithKey{
		Account:       toAccountView(acc, rawKey, keyPrefix),
		AccountAPIKey: rawKey,
		Created:       false,
	}, nil
}

func (s *Store) resolveReauthProxy(acc Account, clearProxy, hasNewProxy bool, normProxy string) (bool, []byte, error) {
	if clearProxy {
		return len(acc.ProxyEnc) > 0, nil, nil
	}
	if !hasNewProxy {
		return false, acc.ProxyEnc, nil
	}
	prevProxy, _ := s.DecryptAccountProxy(acc.ID, acc.ProxyEnc)
	enc, err := s.EncryptAccountProxy(acc.ID, normProxy)
	if err != nil {
		return false, nil, err
	}
	return strings.TrimSpace(prevProxy) != normProxy, enc, nil
}

func (s *Store) mergeReauthTokens(accountID int64, existingEnc []byte, incoming TokenPayload, sameIdentity bool) TokenPayload {
	if !sameIdentity || len(existingEnc) == 0 || strings.TrimSpace(incoming.RefreshToken) != "" {
		return incoming
	}
	prev, err := s.decryptAccountTokens(accountID, existingEnc)
	if err == nil && strings.TrimSpace(prev.RefreshToken) != "" {
		incoming.RefreshToken = prev.RefreshToken
	}
	return incoming
}

func isSameGoogleAccount(old *Account, in UpsertAccountInput) bool {
	oldSub, newSub := strings.TrimSpace(old.SubjectID), strings.TrimSpace(in.SubjectID)
	if oldSub != "" || newSub != "" {
		return oldSub != "" && oldSub == newSub
	}
	oldEmail, newEmail := strings.TrimSpace(old.Email), strings.TrimSpace(in.Email)
	return oldEmail != "" && strings.EqualFold(oldEmail, newEmail)
}

func isGoogleAccountSwitched(old *Account, in UpsertAccountInput) bool {
	oldSub, newSub := strings.TrimSpace(old.SubjectID), strings.TrimSpace(in.SubjectID)
	if newSub != "" && oldSub != "" && oldSub != newSub {
		return true
	}
	oldEmail, newEmail := strings.TrimSpace(old.Email), strings.TrimSpace(in.Email)
	return oldEmail != "" && newEmail != "" && !strings.EqualFold(oldEmail, newEmail)
}

func applyReauthFields(
	acc *Account,
	in UpsertAccountInput,
	credsEnc []byte,
	tok TokenPayload,
	switched, proxyChanged, hasNewProxy bool,
	proxyEnc []byte,
	proxyDisplay string,
) {
	if switched {
		acc.QuotaJSON = "{}"
		acc.WeeklyResetUnix = 0
		acc.Email = strings.TrimSpace(in.Email)
		acc.AccountProfile = AccountProfile{
			SubjectID: strings.TrimSpace(in.SubjectID),
			PlanType:  strings.TrimSpace(in.PlanType),
			PlanLabel: strings.TrimSpace(in.PlanLabel),
			ProjectID: strings.TrimSpace(in.ProjectID),
		}
	} else {
		applyNonEmptyProfile(acc, in)
	}
	if v := strings.TrimSpace(in.Name); v != "" {
		acc.Name = v
	}
	if v := strings.TrimSpace(in.AuthType); v != "" {
		acc.AuthType = v
	}
	if in.ClearProxy {
		acc.ProxyEnc, acc.ProxyDisplay = nil, ""
	} else if hasNewProxy {
		acc.ProxyEnc, acc.ProxyDisplay = proxyEnc, proxyDisplay
	}
	if strings.TrimSpace(in.EgressJSON) != "" {
		acc.EgressJSON = in.EgressJSON
	} else if proxyChanged || switched {
		acc.EgressJSON = "{}"
	}
	acc.QuotaJSON = normalizeJSONObjectString(acc.QuotaJSON)
	acc.EgressJSON = normalizeJSONObjectString(acc.EgressJSON)
	acc.CredentialsEnc = credsEnc
	acc.TokenExpiresAt = tokenExpiryTime(tok.ExpiresAt)
	acc.BanCode = ""
	acc.AppealURL = ""
	acc.VerifyURL = strings.TrimSpace(in.VerifyURL)
	acc.LastError = ""
	acc.LastErrorAt = nil
	if acc.VerifyURL != "" || strings.TrimSpace(in.Status) == StatusError {
		acc.Status = StatusError
		acc.StatusReason = cmp.Or(strings.TrimSpace(in.StatusReason), "verification_required: account requires Google verification")
	} else {
		acc.Status = cmp.Or(strings.TrimSpace(in.Status), StatusActive)
		acc.StatusReason = strings.TrimSpace(in.StatusReason)
	}
	acc.UpdatedAt = time.Now().UTC()
}

func applyNonEmptyProfile(acc *Account, in UpsertAccountInput) {
	if v := strings.TrimSpace(in.Email); v != "" {
		acc.Email = v
	}
	if v := strings.TrimSpace(in.SubjectID); v != "" {
		acc.SubjectID = v
	}
	if v := strings.TrimSpace(in.PlanType); v != "" {
		acc.PlanType = v
	}
	if v := strings.TrimSpace(in.PlanLabel); v != "" {
		acc.PlanLabel = v
	}
	if v := strings.TrimSpace(in.ProjectID); v != "" {
		acc.ProjectID = v
	}
}
