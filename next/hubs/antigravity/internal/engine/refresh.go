package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// usedTokenPatch travels in RefreshOutput.CredentialsPatch from the refresh to its write. It is never stored.
type usedTokenPatch struct {
	UsedRefreshToken string `json:"used_refresh_token"`
}

// refreshBackend is the hubcore.TokenBackend of an Engine: writes only apply to the refresh token they came from, and
// Shutdown waits for a refresh until it is written, for the upstream may have rotated the token.
type refreshBackend struct {
	e        *Engine
	rejected sync.Map // account ID -> refresh token the upstream has just refused
	running  tracker
}

func (b *refreshBackend) LoadTokens(ctx context.Context, accountID int64) (hubcore.AccountView, hubcore.TokenState, error) {
	return b.e.accounts.LoadTokens(ctx, accountID)
}

// SaveTokens stores a refresh. When the account was authorized again meanwhile, its new tokens stay and the refreshed
// one only serves the calls waiting for it.
func (b *refreshBackend) SaveTokens(ctx context.Context, accountID int64, next hubcore.TokenState, out hubcore.RefreshOutput) error {
	defer b.running.done()
	var patch usedTokenPatch
	if err := json.Unmarshal(out.CredentialsPatch, &patch); err != nil {
		return err
	}
	err := b.e.accounts.SaveRefreshedTokens(ctx, accountID, patch.UsedRefreshToken, next)
	if errors.Is(err, ErrCredentialsChanged) {
		return nil
	}
	if err != nil {
		b.e.log.Warn("antigravity: refreshed tokens not saved", "account_id", accountID,
			"error", b.e.Redact(err.Error(), "", next.AccessToken, next.RefreshToken, patch.UsedRefreshToken))
	}
	return err
}

func (b *refreshBackend) MarkRefreshRejected(ctx context.Context, accountID int64, reason string) error {
	used := "" // the account has no refresh token
	if token, ok := b.rejected.LoadAndDelete(accountID); ok {
		defer b.running.done()
		used = token.(string)
	}
	err := b.e.accounts.MarkRefreshRejected(ctx, accountID, used, reason)
	if err != nil && !errors.Is(err, ErrCredentialsChanged) {
		b.e.log.Warn("antigravity: auth_expired not saved", "account_id", accountID, "error", b.e.Redact(err.Error(), "", used))
	}
	return err
}

// refresh is the Refresh callback. On success and on a refusal the write that always follows ends the tracking.
func (b *refreshBackend) refresh(ctx context.Context, in hubcore.RefreshInput) (hubcore.RefreshOutput, error) {
	id := in.Account.ID
	if !b.running.start() {
		return hubcore.RefreshOutput{}, &hubcore.RefreshError{Kind: hubcore.RefreshTransient, AccountID: id, Message: "the Hub is shutting down / 服务正在停止"}
	}
	toks, err := b.e.refreshGoogleToken(ctx, id, in.Account.ProxyURL, in.RefreshToken)
	if hubcore.IsAuthRejected(err) && !b.holds(ctx, id, in.RefreshToken) {
		err = staleAccountError(id)
	}
	if hubcore.IsAuthRejected(err) {
		b.rejected.Store(id, in.RefreshToken)
		return hubcore.RefreshOutput{}, err
	}
	if err != nil {
		b.running.done()
		return hubcore.RefreshOutput{}, err
	}
	out := hubcore.RefreshOutput{AccessToken: toks.AccessToken, ExpiresAt: toks.ExpiresAt}
	if toks.RefreshToken != in.RefreshToken {
		out.NewRefreshToken = toks.RefreshToken
	}
	out.CredentialsPatch, _ = json.Marshal(usedTokenPatch{UsedRefreshToken: in.RefreshToken})
	return out, nil
}

// holds reports whether the account still has refreshToken, or whether that cannot be told.
func (b *refreshBackend) holds(ctx context.Context, accountID int64, refreshToken string) bool {
	_, cur, err := b.e.accounts.LoadTokens(ctx, accountID)
	return err != nil || strings.TrimSpace(cur.RefreshToken) == strings.TrimSpace(refreshToken)
}

// tracker counts running work until it is closed. A WaitGroup alone does not allow Add while Wait runs.
type tracker struct {
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

func (t *tracker) start() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	t.wg.Add(1)
	return true
}

func (t *tracker) done() { t.wg.Done() }

// close refuses new work and waits for the running one, or for ctx.
func (t *tracker) close(ctx context.Context) error {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	idle := make(chan struct{})
	go func() {
		t.wg.Wait()
		close(idle)
	}()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
