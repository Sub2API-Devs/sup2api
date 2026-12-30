package engine

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// tokenBackend connects the shared refresh coordinator to the store.
type tokenBackend struct{ e *Engine }

func tokenState(t store.Tokens) hubcore.TokenState {
	state := hubcore.TokenState{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken}
	if t.ExpiresAt > 0 {
		state.ExpiresAt = time.Unix(t.ExpiresAt, 0)
	}
	return state
}

// LoadTokens implements hubcore.TokenBackend.
func (b tokenBackend) LoadTokens(ctx context.Context, accountID int64) (hubcore.AccountView, hubcore.TokenState, error) {
	acc, err := b.e.cfg.Store.GetAccountRuntime(ctx, accountID)
	if err != nil {
		return hubcore.AccountView{}, hubcore.TokenState{}, err
	}
	return hubcore.AccountView{ID: acc.ID}, tokenState(acc.Tokens), nil
}

// refreshed is what refreshToken passes on to SaveTokens besides the tokens themselves.
type refreshed struct {
	idToken  string
	identity grok.Identity
}

// SaveTokens implements hubcore.TokenBackend.
func (b tokenBackend) SaveTokens(ctx context.Context, accountID int64, usedRefreshToken string, next hubcore.TokenState, out hubcore.RefreshOutput) error {
	more, _ := out.Platform.(refreshed)
	tokens := store.Tokens{AccessToken: next.AccessToken, RefreshToken: next.RefreshToken, IDToken: more.idToken}
	if !next.ExpiresAt.IsZero() {
		tokens.ExpiresAt = next.ExpiresAt.Unix()
	}
	return b.e.cfg.Store.SaveRefreshedTokens(ctx, accountID, usedRefreshToken, tokens, more.identity.Email, profileOf(more.identity))
}

// MarkRefreshRejected implements hubcore.TokenBackend.
func (b tokenBackend) MarkRefreshRejected(ctx context.Context, accountID int64, usedRefreshToken, reason string) error {
	return b.e.cfg.Store.MarkRefreshRejected(ctx, accountID, usedRefreshToken, reason)
}

func profileOf(id grok.Identity) store.Profile {
	return store.Profile{UserID: id.UserID, PrincipalType: id.PrincipalType, PrincipalID: id.PrincipalID, TeamID: id.TeamID}
}

// validToken returns the token acc was loaded with, or a refreshed one when that is about to expire.
func (e *Engine) validToken(ctx context.Context, acc *store.AccountRuntime) (string, error) {
	state := tokenState(acc.Tokens)
	if !e.tokens.NeedsRefresh(acc.ID, state, proactiveWindow/3) {
		return state.AccessToken, nil
	}
	state, err := e.tokens.EnsureValid(ctx, acc.ID)
	return state.AccessToken, err
}

// refreshToken is one request to the token endpoint.
func (e *Engine) refreshToken(ctx context.Context, in hubcore.RefreshInput) (hubcore.RefreshOutput, error) {
	acc, err := e.LoadAccount(ctx, in.Account.ID)
	if err != nil {
		return hubcore.RefreshOutput{}, err
	}
	fail := func(kind hubcore.RefreshErrorKind, status int, msg string) (hubcore.RefreshOutput, error) {
		return hubcore.RefreshOutput{}, &hubcore.RefreshError{Kind: kind, AccountID: acc.ID, StatusCode: status, Message: e.redact(acc, msg)}
	}
	status, body, err := e.postForm(ctx, acc, acc.ProxyURL, "/oauth2/token", grok.RefreshHeaders(e.clientOf(acc.ClientOverrides)),
		grok.RefreshForm(in.RefreshToken, acc.PrincipalType, acc.PrincipalID))
	if err != nil {
		return fail(hubcore.RefreshTransient, 0, "cannot reach the xAI token endpoint / 无法连接 xAI 令牌端点: "+err.Error())
	}
	if status/100 != 2 {
		kind := hubcore.RefreshTransient
		if grok.RefreshRejected(status, body) {
			kind = hubcore.RefreshAuthRejected
		}
		return fail(kind, status, fmt.Sprintf("xAI refused the token refresh / xAI 拒绝刷新令牌: %s", grok.DescribeOAuthError(status, body)))
	}
	t, err := grok.ParseTokenAnswer(body, e.cfg.Now())
	if err != nil {
		return fail(hubcore.RefreshTransient, status, err.Error())
	}
	out := hubcore.RefreshOutput{AccessToken: t.AccessToken, NewRefreshToken: t.RefreshToken, Platform: refreshed{t.IDToken, t.Identity}}
	if t.ExpiresAt > 0 {
		out.ExpiresAt = time.Unix(t.ExpiresAt, 0)
	}
	return out, nil
}

// postForm sends a form to the authorization server. acc may be nil.
func (e *Engine) postForm(ctx context.Context, acc *store.AccountRuntime, proxyURL, path string, headers grok.Headers, form grok.Form) (int, []byte, error) {
	resp, err := e.send(ctx, outbound{account: acc, proxyURL: proxyURL, method: http.MethodPost,
		target: e.cfg.Endpoints.Auth + path, headers: headers, body: []byte(form.Encode())})
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	return resp.StatusCode, body, err
}

// refreshExpiring renews the tokens that expire soon, so that no caller has to wait for it.
func (e *Engine) refreshExpiring(ctx context.Context) {
	if !e.Settings().proactiveRefresh() {
		return
	}
	ids, err := e.cfg.Store.ListRefreshCandidates(ctx, e.cfg.Now().Add(proactiveWindow+proactiveJitter))
	if err != nil {
		e.log.Warn("grok-hub: list expiring accounts", "error", err.Error())
		return
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, proactiveParallel)
	for _, id := range ids {
		select {
		case <-ctx.Done():
			return
		case slots <- struct{}{}:
		}
		wg.Go(func() {
			defer func() { <-slots }()
			e.refreshOne(ctx, id)
		})
	}
}

func (e *Engine) refreshOne(ctx context.Context, id int64) {
	acc, err := e.cfg.Store.GetAccountRuntime(ctx, id)
	if err == nil && e.checkProxy(acc.ProxyURL) != nil {
		return // the account waits for a proxy; nothing is wrong with its login
	}
	if err != nil || acc.Tokens.RefreshToken == "" || !e.tokens.NeedsRefresh(id, tokenState(acc.Tokens), proactiveWindow+rand.N(proactiveJitter)) {
		return
	}
	if _, err := e.tokens.Refresh(ctx, id, hubcore.RefreshProactive); err != nil {
		e.log.Warn("grok-hub: proactive token refresh failed", "account_id", id, "error", err.Error())
	}
}
