package engine

import (
	"context"
	"errors"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// persistTimeout bounds a write about a finished call. It does not depend on the caller, who may be gone.
const persistTimeout = 5 * time.Second

// Generation returns the account's current generation. Read it before loading the account: one that changes meanwhile
// then counts as the earlier one, never the other way round.
func (e *Engine) Generation(accountID int64) uint64 { return e.generations.Current(accountID) }

// LoadAccount loads an account for a call and binds it to its current generation.
func (e *Engine) LoadAccount(ctx context.Context, accountID int64) (*AccountRecord, error) {
	n := e.Generation(accountID)
	acc, err := e.accounts.GetAccountRecord(ctx, accountID)
	if err != nil {
		return nil, err
	}
	acc.Generation = n
	return acc, nil
}

// credVersion is what the ACP pool knows generation n as: it takes 0 for a call without a version.
func credVersion(n uint64) uint64 { return n + 1 }

// isCurrent reports whether acc is still what it was when it was loaded.
func (e *Engine) isCurrent(acc AccountRecord) bool { return e.Generation(acc.ID) == acc.Generation }

// whileCurrent runs write unless acc has changed since it was loaded, and reports whether it did. The account cannot
// change while write runs.
func (e *Engine) whileCurrent(acc AccountRecord, write func()) bool {
	return e.generations.WhileCurrent(acc.ID, acc.Generation, write)
}

// persist runs a write about acc's finished call, unless the account has changed since. A failure is only logged:
// the call has its outcome already.
func (e *Engine) persist(ctx context.Context, acc AccountRecord, what string, write func(ctx context.Context) error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), persistTimeout)
	defer cancel()
	var err error
	if !e.whileCurrent(acc, func() { err = write(ctx) }) {
		e.log.Debug("antigravity: dropped the late result of a changed account", "account_id", acc.ID, "write", what)
		return
	}
	if err != nil && !errors.Is(err, hubcore.ErrCredentialsChanged) {
		e.log.Warn("antigravity: account state not saved", "account_id", acc.ID, "write", what,
			"error", e.Redact(err.Error(), acc.ProxyURL, acc.Tokens.AccessToken, acc.Tokens.RefreshToken))
	}
}

// AccountChange says what an operation does to an account, and with that what the Hub must forget about it.
type AccountChange int

const (
	ProxyChanged AccountChange = iota
	CredentialsUpdated
	AccountDeleted
)

// ChangeAccount runs write, which changes the account in the database, and starts a new generation when it reports a
// change. Results of earlier calls are written either before write or never.
func (e *Engine) ChangeAccount(accountID int64, change AccountChange, write func() (changed bool, err error)) error {
	return e.generations.Advance(accountID, write, func(n uint64) { e.forgetAccount(accountID, change, n) })
}

// OnAccountProxyChanged starts a new generation and ends everything that runs through the former proxy.
func (e *Engine) OnAccountProxyChanged(accountID int64) { e.accountChanged(accountID, ProxyChanged) }

// OnAccountCredentialsUpdated starts a new generation and drops everything obtained with the former credentials.
func (e *Engine) OnAccountCredentialsUpdated(accountID int64) {
	e.accountChanged(accountID, CredentialsUpdated)
}

// OnAccountDeleted starts a new generation and removes the account's worker and directory.
func (e *Engine) OnAccountDeleted(accountID int64) { e.accountChanged(accountID, AccountDeleted) }

func (e *Engine) accountChanged(accountID int64, change AccountChange) {
	_ = e.ChangeAccount(accountID, change, func() (bool, error) { return true, nil })
}

// forgetAccount ends every agy process of the account, waiting logins included, and deletes its directory. The next call
// builds a new one from the database.
func (e *Engine) forgetAccount(accountID int64, change AccountChange, n uint64) {
	e.InvalidatePeerCache()
	if change == ProxyChanged {
		// The credentials stay the account's, and the directory may hold newer ones than the database.
		e.acpPool.AdvanceAccount(accountID, credVersion(n), false)
		if !e.saveLeftCredentials(accountID) {
			return
		}
	} else {
		e.lazyQuota.attempts.Delete(accountID)
	}
	e.acpPool.AdvanceAccount(accountID, credVersion(n), true)
}

func staleAccountError(accountID int64) error {
	return &hubcore.RefreshError{
		Kind: hubcore.RefreshTransient, AccountID: accountID,
		Message: "the account changed during the call / 账号在请求期间已变更",
	}
}
