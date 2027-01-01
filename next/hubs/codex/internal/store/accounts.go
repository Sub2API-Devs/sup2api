package store

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// CreateOrUpdateOAuthAccount either inserts a new GPT account and generates its
// bound cxh_ak_... key, or updates an existing account in place during
// re-authorization while preserving its bound cxh_ak_... key, installation_id,
// proxy (unless overridden or cleared), existing refresh_token/id_token (only
// when re-authorizing the same ChatGPT account), and automation settings.
func (s *Store) CreateOrUpdateOAuthAccount(ctx context.Context, in UpsertAccountInput) (*AccountWithKey, error) {
	if strings.TrimSpace(in.Tokens.AccessToken) == "" {
		return nil, fmt.Errorf("%w: access_token is required", ErrInvalidInput)
	}

	proxy, err := subhubstore.NewProxyChange(in.ProxyURL, in.ClearProxy)
	if err != nil {
		return nil, err
	}
	var out *AccountWithKey
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		targetID, err := s.ResolveTargetTx(tx, in.AccountID, in.AccountAPIKey)
		if err != nil {
			return err
		}
		if targetID > 0 {
			out, err = s.reauthorizeAccountTx(tx, targetID, in, proxy)
		} else {
			out, err = s.createAccountTx(tx, in, proxy)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) createAccountTx(tx *gorm.DB, in UpsertAccountInput, proxy subhubstore.ProxyChange) (*AccountWithKey, error) {
	autoResetMode, err := normalizeAutoMode(in.AutoResetMode)
	if err != nil {
		return nil, err
	}
	autoCreditsMode, err := normalizeAutoMode(in.AutoCreditsMode)
	if err != nil {
		return nil, err
	}
	telemetryMode, err := normalizeAutoMode(in.TelemetryMode)
	if err != nil {
		return nil, err
	}
	threshDir, err := normalizeThresholdDir(in.AutoResetThresholdDir)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	installID := strings.TrimSpace(in.InstallationID)
	if installID == "" {
		installID = uuid.NewString()
	}
	originator := strings.TrimSpace(in.Originator)
	userAgent := strings.TrimSpace(in.UserAgent)
	pinUA := in.PinUserAgentVersion
	if in.ClearClientIdentity {
		originator, userAgent, pinUA = "", "", false
	}
	name := cmp.Or(strings.TrimSpace(in.Name), strings.TrimSpace(in.Email), strings.TrimSpace(in.ChatGPTAccountID), "codex-account")
	authType := cmp.Or(strings.TrimSpace(in.AuthType), "codex")

	acc := GPTAccount{
		BaseAccount: subhubstore.BaseAccount{
			Name:           name,
			AuthType:       authType,
			Email:          strings.TrimSpace(in.Email),
			CredentialsEnc: []byte{},
			ProxyDisplay:   proxy.Display,
			TokenExpiresAt: subhubstore.UnixTime(in.Tokens.ExpiresAt),
			Status:         StatusActive,
			CreatedAt:      now,
			UpdatedAt:      now,
		},
		ChatGPTAccountID:        strings.TrimSpace(in.ChatGPTAccountID),
		PlanType:                strings.TrimSpace(in.PlanType),
		SubscriptionActiveUntil: in.SubscriptionActiveUntil,
		SubscriptionVerifiedAt:  in.SubscriptionVerifiedAt,
		InstallationID:          installID,
		Originator:              originator,
		UserAgent:               userAgent,
		PinUserAgentVersion:     pinUA,
		AccountAutomationState: AccountAutomationState{
			AutoResetMode:         autoResetMode,
			AutoResetThresholdDir: threshDir,
			AutoResetDays:         in.AutoResetDays,
			AutoCreditsMode:       autoCreditsMode,
			TelemetryMode:         telemetryMode,
		},
		AccountTimezoneState: AccountTimezoneState{Timezone: TimezoneProxy},
	}
	if err := tx.Create(&acc).Error; err != nil {
		return nil, fmt.Errorf("store: create gpt_account: %w", err)
	}
	if err := s.sealCreatedAccountTx(tx, &acc, in.Tokens, proxy); err != nil {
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

func (s *Store) sealCreatedAccountTx(tx *gorm.DB, acc *GPTAccount, tok TokenPayload, proxy subhubstore.ProxyChange) error {
	credsEnc, err := s.sealTokens(acc.ID, tok)
	if err != nil {
		return err
	}
	proxyEnc, _, err := s.SealProxy(acc.ID, proxy)
	if err != nil {
		return err
	}
	updates := map[string]any{"credentials_enc": credsEnc}
	if len(proxyEnc) > 0 {
		updates["proxy_enc"] = proxyEnc
	}
	if err := tx.Model(acc).Updates(updates).Error; err != nil {
		return fmt.Errorf("store: seal gpt_account %d: %w", acc.ID, err)
	}
	acc.CredentialsEnc = credsEnc
	acc.ProxyEnc = proxyEnc
	return nil
}

func (s *Store) reauthorizeAccountTx(tx *gorm.DB, targetID int64, in UpsertAccountInput, proxy subhubstore.ProxyChange) (*AccountWithKey, error) {
	locked, err := subhubstore.LockAccountTx[GPTAccount](tx, targetID)
	if err != nil {
		return nil, err
	}
	acc := *locked

	sameIdentity := isSameChatGPTAccount(&acc, in)
	switchedIdentity := isChatGPTAccountSwitched(&acc, in)
	finalCredsEnc, err := s.mergeReauthCredentialsEnc(acc.ID, acc.CredentialsEnc, in.Tokens, sameIdentity)
	if err != nil {
		return nil, err
	}
	if proxy.Set {
		columns, err := s.proxyColumns(acc.ID, proxy)
		if err != nil {
			return nil, err
		}
		if err := tx.Model(&acc).Updates(columns).Error; err != nil { // sets the fields of acc too
			return nil, fmt.Errorf("store: update proxy of account %d: %w", targetID, err)
		}
	}
	applyReauthFields(&acc, in, finalCredsEnc, switchedIdentity)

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

func isSameChatGPTAccount(old *GPTAccount, in UpsertAccountInput) bool {
	oldAcct := strings.TrimSpace(old.ChatGPTAccountID)
	newAcct := strings.TrimSpace(in.ChatGPTAccountID)
	if oldAcct != "" || newAcct != "" {
		return oldAcct != "" && oldAcct == newAcct
	}
	oldEmail := strings.TrimSpace(old.Email)
	newEmail := strings.TrimSpace(in.Email)
	return oldEmail != "" && strings.EqualFold(oldEmail, newEmail)
}

func isChatGPTAccountSwitched(old *GPTAccount, in UpsertAccountInput) bool {
	oldAcct := strings.TrimSpace(old.ChatGPTAccountID)
	newAcct := strings.TrimSpace(in.ChatGPTAccountID)
	if newAcct != "" && oldAcct != newAcct {
		return true
	}
	oldEmail := strings.TrimSpace(old.Email)
	newEmail := strings.TrimSpace(in.Email)
	if oldAcct != "" && newAcct == "" && newEmail != "" && !strings.EqualFold(oldEmail, newEmail) {
		return true
	}
	if oldAcct == "" && newAcct == "" && oldEmail != "" && newEmail != "" && !strings.EqualFold(oldEmail, newEmail) {
		return true
	}
	return false
}

func (s *Store) mergeReauthCredentialsEnc(accountID int64, existingEnc []byte, incoming TokenPayload, sameIdentity bool) ([]byte, error) {
	if sameIdentity && len(existingEnc) > 0 {
		needRefresh := strings.TrimSpace(incoming.RefreshToken) == ""
		needID := strings.TrimSpace(incoming.IDToken) == ""
		if (needRefresh || needID) && s.inheritMissingTokens(accountID, existingEnc, &incoming, needRefresh, needID) {
			return s.sealTokens(accountID, incoming)
		}
	}
	return s.sealTokens(accountID, incoming)
}

func (s *Store) inheritMissingTokens(accountID int64, existingEnc []byte, incoming *TokenPayload, needRefresh, needID bool) bool {
	prevTok, err := s.openTokens(accountID, existingEnc)
	if err != nil {
		return false
	}
	changed := false
	if needRefresh && strings.TrimSpace(prevTok.RefreshToken) != "" {
		incoming.RefreshToken = prevTok.RefreshToken
		changed = true
	}
	if needID && strings.TrimSpace(prevTok.IDToken) != "" {
		incoming.IDToken = prevTok.IDToken
		incoming.IsFedRAMP = incoming.IsFedRAMP || prevTok.IsFedRAMP
		changed = true
	}
	return changed
}

func applyReauthFields(acc *GPTAccount, in UpsertAccountInput, credsEnc []byte, switchedIdentity bool) {
	if switchedIdentity {
		acc.AccountQuotaState = AccountQuotaState{}
		acc.LastError = ""
		acc.LastErrorAt = nil
		acc.Email = strings.TrimSpace(in.Email)
		acc.ChatGPTAccountID = strings.TrimSpace(in.ChatGPTAccountID)
		acc.PlanType = strings.TrimSpace(in.PlanType)
		acc.SubscriptionActiveUntil = in.SubscriptionActiveUntil
		acc.SubscriptionVerifiedAt = in.SubscriptionVerifiedAt
	} else {
		applySameIdentityMetadata(acc, in)
	}

	if v := strings.TrimSpace(in.Name); v != "" {
		acc.Name = v
	}
	if v := strings.TrimSpace(in.AuthType); v != "" {
		acc.AuthType = v
	}
	if v := strings.TrimSpace(in.InstallationID); v != "" {
		acc.InstallationID = v
	} else if acc.InstallationID == "" {
		acc.InstallationID = uuid.NewString()
	}
	if v := strings.TrimSpace(in.TelemetryMode); v != "" {
		if mode, err := normalizeAutoMode(v); err == nil {
			acc.TelemetryMode = mode
		}
	}
	applyReauthClientIdentity(acc, in)
	acc.CredentialsEnc = credsEnc
	acc.TokenExpiresAt = subhubstore.UnixTime(in.Tokens.ExpiresAt)
	acc.Status = StatusActive
	acc.StatusReason = ""
	acc.UpdatedAt = time.Now().UTC()
}

func applySameIdentityMetadata(acc *GPTAccount, in UpsertAccountInput) {
	if v := strings.TrimSpace(in.Email); v != "" {
		acc.Email = v
	}
	if v := strings.TrimSpace(in.ChatGPTAccountID); v != "" {
		acc.ChatGPTAccountID = v
	}
	if v := strings.TrimSpace(in.PlanType); v != "" {
		acc.PlanType = v
		if strings.EqualFold(v, "free") && in.SubscriptionActiveUntil == nil {
			acc.SubscriptionActiveUntil = nil
		}
	}
	if in.SubscriptionActiveUntil != nil {
		acc.SubscriptionActiveUntil = in.SubscriptionActiveUntil
	}
	if in.SubscriptionVerifiedAt != nil {
		acc.SubscriptionVerifiedAt = in.SubscriptionVerifiedAt
	}
}

func applyReauthClientIdentity(acc *GPTAccount, in UpsertAccountInput) {
	if in.ClearClientIdentity {
		acc.Originator = ""
		acc.UserAgent = ""
		acc.PinUserAgentVersion = false
		return
	}
	if v := strings.TrimSpace(in.Originator); v != "" {
		acc.Originator = v
	}
	if v := strings.TrimSpace(in.UserAgent); v != "" {
		acc.UserAgent = v
	}
	if in.HasPinUserAgentVersion || in.PinUserAgentVersion {
		acc.PinUserAgentVersion = in.PinUserAgentVersion
	}
}
