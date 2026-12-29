package engine

import (
	"context"
	"errors"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// refreshBackend is the hubcore.TokenBackend of an Engine.
type refreshBackend struct{ e *Engine }

func (b refreshBackend) LoadTokens(ctx context.Context, accountID int64) (hubcore.AccountView, hubcore.TokenState, error) {
	return b.e.accounts.LoadTokens(ctx, accountID)
}

func (b refreshBackend) SaveTokens(ctx context.Context, accountID int64, usedRefreshToken string, next hubcore.TokenState, _ hubcore.RefreshOutput) error {
	err := b.e.accounts.SaveRefreshedTokens(ctx, accountID, usedRefreshToken, next)
	b.logUnsaved(err, "refreshed tokens", accountID, next.AccessToken, next.RefreshToken, usedRefreshToken)
	return err
}

func (b refreshBackend) MarkRefreshRejected(ctx context.Context, accountID int64, usedRefreshToken, reason string) error {
	err := b.e.accounts.MarkRefreshRejected(ctx, accountID, usedRefreshToken, reason)
	b.logUnsaved(err, "auth_expired", accountID, usedRefreshToken)
	return err
}

func (b refreshBackend) logUnsaved(err error, what string, accountID int64, secrets ...string) {
	if err != nil && !errors.Is(err, hubcore.ErrCredentialsChanged) {
		b.e.log.Warn("antigravity: "+what+" not saved", "account_id", accountID, "error", b.e.Redact(err.Error(), "", secrets...))
	}
}

// refresh is the Refresh callback.
func (b refreshBackend) refresh(ctx context.Context, in hubcore.RefreshInput) (hubcore.RefreshOutput, error) {
	toks, err := b.e.refreshGoogleToken(ctx, in.Account.ID, in.Account.ProxyURL, in.RefreshToken)
	if err != nil {
		return hubcore.RefreshOutput{}, err
	}
	return hubcore.RefreshOutput{AccessToken: toks.AccessToken, NewRefreshToken: toks.RefreshToken, ExpiresAt: toks.ExpiresAt}, nil
}
