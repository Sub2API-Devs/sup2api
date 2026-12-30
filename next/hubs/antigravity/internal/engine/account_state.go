package engine

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// AccountStateUpdate is what agy brought back about an account that the database does not know yet. Empty fields stay
// as they are.
type AccountStateUpdate struct {
	RefreshToken string
	AccessToken  string
	ExpiresAt    time.Time // of AccessToken
	Email        string
	ProjectID    string
	PlanType     string
	PlanLabel    string
}

// newAccountState compares what agy left behind with acc. The access token and its expiry only count when they outlive
// the stored ones or belong to a new refresh token. The stored expiry has whole seconds.
func newAccountState(acc AccountRecord, state acp.AccountState) AccountStateUpdate {
	var up AccountStateUpdate
	if state.RotatedRefresh != strings.TrimSpace(acc.Tokens.RefreshToken) {
		up.RefreshToken = state.RotatedRefresh
	}
	newer := up.RefreshToken != "" || state.ExpiresAt.Unix() > acc.Tokens.ExpiresAt.Unix()
	extended := state.ExpiresAt.After(time.Now()) // or it is the past date the Hub writes for an unknown expiry
	if state.AccessToken != "" && newer && (state.AccessToken != acc.Tokens.AccessToken || extended) {
		up.AccessToken, up.ExpiresAt = state.AccessToken, state.ExpiresAt
	}
	if !strings.EqualFold(state.DiscoveredEmail, strings.TrimSpace(acc.Email)) {
		up.Email = state.DiscoveredEmail
	}
	if state.ProjectID != acc.ProjectID {
		up.ProjectID = state.ProjectID
	}
	if state.PlanType != "" && state.PlanType != acc.PlanType {
		up.PlanType, up.PlanLabel = state.PlanType, TierLabelFor(state.PlanType)
	}
	return up
}

func (acc *AccountRecord) apply(up AccountStateUpdate) {
	acc.Tokens.RefreshToken = cmp.Or(up.RefreshToken, acc.Tokens.RefreshToken)
	if up.AccessToken != "" {
		acc.Tokens.AccessToken, acc.Tokens.ExpiresAt = up.AccessToken, up.ExpiresAt
	}
	acc.Email = cmp.Or(up.Email, acc.Email)
	acc.ProjectID = cmp.Or(up.ProjectID, acc.ProjectID)
	if up.PlanType != "" {
		acc.PlanType, acc.PlanLabel = up.PlanType, up.PlanLabel
	}
}

// persistAccountState stores what is new in state and updates acc. A former refresh token may be invalid from then on,
// so the write does not depend on the caller still being there. Nothing new writes nothing.
func (e *Engine) persistAccountState(ctx context.Context, acc *AccountRecord, state acp.AccountState) {
	up := newAccountState(*acc, state)
	if up == (AccountStateUpdate{}) {
		return
	}
	used := acc.Tokens.RefreshToken
	e.persist(ctx, *acc, "account state", func(ctx context.Context) error {
		return e.accounts.SaveAccountState(ctx, acc.ID, used, up)
	})
	acc.apply(up)
}

// persistFailedState keeps what agy found out before it failed with err, unless Google has revoked the authorization.
// The access token of a 401 is the one Google refused.
func (e *Engine) persistFailedState(ctx context.Context, acc *AccountRecord, state acp.AccountState, err error) {
	if ae, ok := errors.AsType[*acp.ACPError](err); ok {
		if ae.AuthRevoked {
			return
		}
		if ae.Status == http.StatusUnauthorized {
			state.AccessToken = ""
		}
	}
	e.persistAccountState(ctx, acc, state)
}

// saveLeftCredentials stores a token that agy has rotated on disk and no call has brought back yet. The account's
// processes have stopped, and its generation is locked by the caller. It reports whether the directory may go.
func (e *Engine) saveLeftCredentials(accountID int64) bool {
	ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
	defer cancel()
	acc, err := e.accounts.GetAccountRecord(ctx, accountID)
	if err != nil {
		e.log.Warn("antigravity: cannot compare the account's directory with the database", "account_id", accountID, "error", e.Redact(err.Error(), ""))
		return false
	}
	up := newAccountState(*acc, e.acpPool.LeftCredentials(accountID, acc.Tokens.RefreshToken))
	if up == (AccountStateUpdate{}) {
		return true
	}
	err = e.accounts.SaveAccountState(ctx, accountID, acc.Tokens.RefreshToken, up)
	if errors.Is(err, hubcore.ErrCredentialsChanged) {
		return true // the database has other credentials by now: those on disk are the former ones
	}
	if err != nil {
		e.log.Warn("antigravity: credentials of the account's directory not saved", "account_id", accountID,
			"error", e.Redact(err.Error(), acc.ProxyURL, acc.Tokens.RefreshToken, up.RefreshToken, up.AccessToken))
		return false
	}
	return true
}
