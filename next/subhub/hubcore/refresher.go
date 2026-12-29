package hubcore

import (
	"context"
	"crypto/sha256"
	"errors"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	defaultEnsureWindow   = 5 * time.Minute
	defaultRefreshTimeout = 30 * time.Second
)

// TokenRefresherConfig wires a TokenRefresher. Backend and Refresh are required.
type TokenRefresherConfig struct {
	Backend TokenBackend
	Refresh func(ctx context.Context, in RefreshInput) (RefreshOutput, error)
	// EnsureWindow is how long before expiry EnsureValid refreshes (default 5 minutes).
	EnsureWindow time.Duration
	// Timeout bounds one refresh, independently of the callers waiting for it (default 30 seconds).
	Timeout time.Duration
	Now     func() time.Time
	// OnAccessLost is called when a refusal leaves the account without a working access token; runtime session
	// state may be purged then. It is not called when an early refresh is refused: the current token still works,
	// and dropping the sessions would make every following turn look like a new client.
	OnAccessLost func(ctx context.Context, accountID int64)
}

// TokenRefresher refreshes account tokens, one refresh per account at a time.
type TokenRefresher struct {
	cfg      TokenRefresherConfig
	group    singleflight.Group
	rejected sync.Map // account ID -> SHA-256 of the refresh token the upstream refused
}

// NewTokenRefresher returns a coordinator for cfg.
func NewTokenRefresher(cfg TokenRefresherConfig) (*TokenRefresher, error) {
	if cfg.Backend == nil || cfg.Refresh == nil {
		return nil, errors.New("hubcore: TokenRefresher needs a Backend and a Refresh function")
	}
	if cfg.EnsureWindow <= 0 {
		cfg.EnsureWindow = defaultEnsureWindow
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultRefreshTimeout
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &TokenRefresher{cfg: cfg}, nil
}

// EnsureValid returns a token for an upstream call, refreshing it first when it is missing or about to expire.
// A failed early refresh is not an error: the current token is returned as long as it has not expired.
func (r *TokenRefresher) EnsureValid(ctx context.Context, accountID int64) (TokenState, error) {
	_, cur, err := r.cfg.Backend.LoadTokens(ctx, accountID)
	if err != nil {
		return TokenState{}, err
	}
	if !r.NeedsRefresh(accountID, cur, r.cfg.EnsureWindow) {
		return cur, nil
	}
	next, err := r.refresh(ctx, accountID, RefreshProactive, cur.AccessToken)
	if err != nil && ctx.Err() == nil && cur.usableAt(r.cfg.Now()) {
		return cur, nil
	}
	return next, err
}

// NeedsRefresh reports whether cur is missing or expires within window and a refresh could help. An unexpired
// token whose refresh token was already refused is left alone until it really expires.
func (r *TokenRefresher) NeedsRefresh(accountID int64, cur TokenState, window time.Duration) bool {
	if cur.AccessToken == "" {
		return true
	}
	now := r.cfg.Now()
	if cur.RefreshToken == "" || cur.ExpiresAt.IsZero() || cur.ExpiresAt.After(now.Add(window)) {
		return false
	}
	return !cur.usableAt(now) || !r.wasRejected(accountID, cur.RefreshToken)
}

// Recover handles an upstream 401 for failedToken: it returns a token somebody else already refreshed, or
// refreshes now. The refusal memory does not apply, because the access token no longer works.
func (r *TokenRefresher) Recover(ctx context.Context, accountID int64, failedToken string) (TokenState, error) {
	// A joined proactive flight may answer with failedToken itself; the second round then refreshes for real.
	for range 2 {
		_, cur, err := r.cfg.Backend.LoadTokens(ctx, accountID)
		if err != nil {
			return TokenState{}, err
		}
		if cur.AccessToken != "" && failedToken != "" && cur.AccessToken != failedToken {
			return cur, nil
		}
		next, err := r.refresh(ctx, accountID, RefreshUnauthorized, failedToken)
		if err != nil || next.AccessToken != failedToken {
			return next, err
		}
	}
	return TokenState{}, &RefreshError{Kind: RefreshTransient, AccountID: accountID, Message: "the refresh returned the rejected access token"}
}

// Refresh refreshes accountID's token now. Concurrent calls for one account share a single upstream request,
// which outlives a caller that gives up.
func (r *TokenRefresher) Refresh(ctx context.Context, accountID int64, reason RefreshReason) (TokenState, error) {
	return r.refresh(ctx, accountID, reason, "")
}

// refresh is Refresh for a caller that wants stale replaced: when another flight has already done so, its token is
// returned without a second upstream request.
func (r *TokenRefresher) refresh(ctx context.Context, accountID int64, reason RefreshReason, stale string) (TokenState, error) {
	if accountID <= 0 {
		return TokenState{}, errors.New("hubcore: account ID must be positive")
	}
	ch := r.group.DoChan(strconv.FormatInt(accountID, 10), func() (any, error) {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.cfg.Timeout)
		defer cancel()
		return r.refreshOnce(rctx, accountID, reason, stale)
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return TokenState{}, res.Err
		}
		return res.Val.(TokenState), nil
	case <-ctx.Done():
		return TokenState{}, ctx.Err()
	}
}

// Forget drops the refusal memory of an account whose credentials an operator changed, or that was deleted.
func (r *TokenRefresher) Forget(accountID int64) { r.rejected.Delete(accountID) }

func (r *TokenRefresher) refreshOnce(ctx context.Context, accountID int64, reason RefreshReason, stale string) (TokenState, error) {
	acc, cur, err := r.cfg.Backend.LoadTokens(ctx, accountID)
	if err != nil {
		return TokenState{}, err
	}
	if stale != "" && cur.AccessToken != stale && cur.usableAt(r.cfg.Now()) {
		return cur, nil
	}
	if cur.RefreshToken == "" {
		return TokenState{}, r.reject(ctx, accountID, cur, reason, &RefreshError{
			Kind: RefreshAuthRejected, AccountID: accountID,
			Message: "the account has no refresh_token; authorize it again / 账号没有 refresh_token，请重新授权",
		})
	}
	out, err := r.cfg.Refresh(ctx, RefreshInput{Account: acc, RefreshToken: cur.RefreshToken, Reason: reason})
	if err != nil {
		return TokenState{}, r.fail(ctx, cur, reason, accountID, err)
	}
	if out.AccessToken == "" {
		return TokenState{}, &RefreshError{Kind: RefreshTransient, AccountID: accountID, Message: "the refresh answer has no access token"}
	}
	next := TokenState{AccessToken: out.AccessToken, RefreshToken: out.NewRefreshToken, ExpiresAt: out.ExpiresAt}
	if next.RefreshToken == "" {
		next.RefreshToken = cur.RefreshToken
	}
	if err := r.cfg.Backend.SaveTokens(ctx, accountID, next, out); err != nil {
		return TokenState{}, err
	}
	r.rejected.Delete(accountID)
	return next, nil
}

func (r *TokenRefresher) fail(ctx context.Context, cur TokenState, reason RefreshReason, accountID int64, err error) error {
	var re *RefreshError
	if !errors.As(err, &re) {
		return &RefreshError{Kind: RefreshTransient, AccountID: accountID, Message: err.Error(), Err: err}
	}
	if re.Kind != RefreshAuthRejected {
		return err
	}
	r.rejected.Store(accountID, sha256.Sum256([]byte(cur.RefreshToken)))
	return r.reject(ctx, accountID, cur, reason, re)
}

func (r *TokenRefresher) reject(ctx context.Context, accountID int64, cur TokenState, reason RefreshReason, re *RefreshError) error {
	_ = r.cfg.Backend.MarkRefreshRejected(ctx, accountID, re.Message)
	stillWorks := reason != RefreshUnauthorized && cur.usableAt(r.cfg.Now())
	if !stillWorks && r.cfg.OnAccessLost != nil {
		r.cfg.OnAccessLost(ctx, accountID)
	}
	return re
}

func (r *TokenRefresher) wasRejected(accountID int64, refreshToken string) bool {
	sum, ok := r.rejected.Load(accountID)
	return ok && sum == sha256.Sum256([]byte(refreshToken))
}
