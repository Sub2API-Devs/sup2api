package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/bridge"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const (
	singleflightRefreshTimeout  = 30 * time.Second
	proactiveRefreshPassLockKey = "proactive-refresh-pass"
	proactiveRefreshPassLockTTL = 90 * time.Second
)

type refreshWireBody struct {
	ClientID      string `json:"client_id"`
	GrantType     string `json:"grant_type"`
	RefreshReason string `json:"refresh_reason"`
	RefreshToken  string `json:"refresh_token"`
}

// EnsureValidToken returns valid credentials for accountID, proactively refreshing via
// singleflight if the current access_token is missing or expires within 5 minutes,
// whatever the observed account status is.
func (e *Engine) EnsureValidToken(ctx context.Context, accountID int64) (*AccountCredentials, error) {
	if e == nil || e.accounts == nil {
		return nil, errors.New("engine: account backend is not configured")
	}
	info, err := e.accounts.GetAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	creds := info.ResolvedCredentials()
	exp := effectiveTokenExpiry(creds)
	expiring := exp > 0 && exp <= e.now().Add(e.ensureWindow).Unix() && creds.RefreshToken != ""
	if creds.AccessToken == "" || (expiring && !e.skipEarlyRefresh(accountID, creds)) {
		return e.RefreshToken(ctx, accountID, RefreshReasonProactive)
	}
	return &creds, nil
}

// RefreshToken refreshes accountID's OAuth credentials via POST {AuthBase}/oauth/token
// through the account's configured proxy, deduplicating concurrent callers per accountID.
func (e *Engine) RefreshToken(ctx context.Context, accountID int64, reason string) (*AccountCredentials, error) {
	if e == nil || e.accounts == nil {
		return nil, errors.New("engine: account backend is not configured")
	}
	if accountID <= 0 {
		return nil, errors.New("engine: accountID must be positive")
	}
	normReason := normalizeRefreshReason(reason)
	sfKey := strconv.FormatInt(accountID, 10)
	resCh := e.refreshGroup.DoChan(sfKey, func() (any, error) {
		rctx, cancel := context.WithTimeout(context.Background(), singleflightRefreshTimeout)
		defer cancel()
		return e.executeSingleRefresh(rctx, accountID, normReason)
	})

	select {
	case res := <-resCh:
		if res.Err != nil {
			return nil, res.Err
		}
		creds := *res.Val.(*AccountCredentials)
		return &creds, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *Engine) refreshAccountOn401(ctx context.Context, accountID int64, failedAccessToken string) (*AccountCredentials, error) {
	if e == nil || e.accounts == nil || accountID <= 0 {
		return nil, errors.New("engine: cannot refresh account without backend")
	}
	info, err := e.accounts.GetAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	cur := info.ResolvedCredentials()
	if cur.AccessToken != "" && failedAccessToken != "" && cur.AccessToken != failedAccessToken {
		return &cur, nil
	}
	return e.RefreshToken(ctx, accountID, refreshReasonUnauthorizedRecovery)
}

func (e *Engine) refreshRuntimeAccountOn401(ctx context.Context, acc *AccountRuntimeInfo, failedAccessToken string) (bool, error) {
	if acc == nil || acc.ID <= 0 || e.accounts == nil {
		return false, nil
	}
	fresh, err := e.refreshAccountOn401(ctx, acc.ID, failedAccessToken)
	if err != nil || fresh == nil || fresh.AccessToken == "" || fresh.AccessToken == failedAccessToken {
		return false, err
	}
	acc.Credentials = *fresh
	acc.Email = cmp.Or(fresh.Email, acc.Email)
	acc.ChatGPTAccountID = cmp.Or(fresh.ChatGPTAccountID, acc.ChatGPTAccountID)
	acc.PlanType = cmp.Or(fresh.PlanType, acc.PlanType)
	acc.SubscriptionActiveUntil = fresh.SubscriptionActiveUntil
	acc.InstallationID = cmp.Or(fresh.InstallationID, acc.InstallationID)
	return true, nil
}

func (e *Engine) shouldRetryAfter401Refresh(ctx context.Context, effAcc *AccountRuntimeInfo, usedToken string) (bool, error) {
	hasRefresh := effAcc.ResolvedCredentials().RefreshToken != ""
	refreshed, rErr := e.refreshRuntimeAccountOn401(ctx, effAcc, usedToken)
	if hasRefresh && IsTransientRefreshError(rErr) {
		return false, rErr
	}
	return refreshed, nil
}

func (e *Engine) executeSingleRefresh(ctx context.Context, accountID int64, normReason string) (*AccountCredentials, error) {
	if e.bridge == nil {
		return nil, errors.New("engine: bridge client is not started")
	}
	info, err := e.accounts.GetAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	oldCreds := info.ResolvedCredentials()
	if oldCreds.RefreshToken == "" {
		msg := "the account has no refresh_token; authorize it again / 账号没有 refresh_token，请重新授权"
		_ = e.accounts.MarkRefreshRejected(ctx, accountID, msg)
		return nil, &RefreshError{
			Kind:      RefreshFailureAuthRejected,
			AccountID: accountID,
			Message:   msg,
		}
	}

	protoAcc := info.ToProtoAccount()
	agent := oldCreds.ResolveAgent(e.Settings())
	bodyBytes, _ := json.Marshal(refreshWireBody{
		ClientID:      CodexClientID,
		GrantType:     "refresh_token",
		RefreshReason: normReason,
		RefreshToken:  oldCreds.RefreshToken,
	})
	headers := map[string]string{
		"Content-Type": "application/json",
		"Originator":   agent.Originator,
		"User-Agent":   agent.UserAgent,
	}
	if personaTLSProfile(agent.UserAgent, agent.Originator) == "native" {
		headers[codexprim.InternalTLSProfileHeader] = "native"
	}

	parseReq := &pluginv1.ParseRefreshResponseRequest{Account: protoAcc}
	httpResp, doErr := e.bridge.DoHTTP(ctx, bridge.CallSpec{
		AccountID: 0,
		Ephemeral: true,
		ProxyURL:  info.ProxyURL,
		Method:    http.MethodPost,
		URL:       e.ep.Auth + "/oauth/token",
		Headers:   headers,
		Body:      bodyBytes,
	})
	if doErr != nil {
		parseReq.TransportError = RedactRuntimeSecrets(doErr.Error(), info.ProxyURL, oldCreds)
	} else {
		defer httpResp.Body.Close()
		respBody, rErr := readBoundedBody(httpResp.Body, maxAuxResponseBodyBytes)
		if rErr != nil {
			parseReq.TransportError = RedactRuntimeSecrets(rErr.Error(), info.ProxyURL, oldCreds)
		} else {
			parseReq.Status = int32(httpResp.StatusCode)
			parseReq.Headers = flattenHTTPHeaders(httpResp.Header)
			parseReq.Body = respBody
		}
	}

	now := e.now()
	outcome, err := account.ParseRefreshResponse(parseReq, now)
	if err != nil {
		return nil, err
	}
	e.syncRefreshOutcome(ctx, protoAcc, oldCreds, outcome.Sync, normReason, now)

	if outcome.Result.GetErrorType() != pluginv1.RefreshResult_ERROR_TYPE_UNSPECIFIED {
		return nil, e.handleRefreshFailure(ctx, accountID, info.ProxyURL, oldCreds, parseReq, outcome.Result)
	}
	return e.commitRefreshSuccess(ctx, accountID, oldCreds, outcome, now)
}

func (e *Engine) handleRefreshFailure(
	ctx context.Context,
	accountID int64,
	proxyURL string,
	oldCreds AccountCredentials,
	parseReq *pluginv1.ParseRefreshResponseRequest,
	res *pluginv1.RefreshResult,
) error {
	kind := RefreshFailureTransient
	cleanMsg := RedactRuntimeSecrets(res.GetErrorMessage(), proxyURL, oldCreds)
	if res.GetErrorType() == pluginv1.RefreshResult_ERROR_TYPE_AUTH_REJECTED {
		kind = RefreshFailureAuthRejected
		e.rememberRejectedRefresh(accountID, oldCreds.RefreshToken)
		_ = e.accounts.MarkRefreshRejected(ctx, accountID, cleanMsg)
	}
	return &RefreshError{
		Kind:       kind,
		AccountID:  accountID,
		StatusCode: int(parseReq.GetStatus()),
		OAuthCode:  account.OAuthErrorCode(parseReq.GetBody()),
		Message:    cleanMsg,
	}
}

func (e *Engine) commitRefreshSuccess(
	ctx context.Context,
	accountID int64,
	oldCreds AccountCredentials,
	outcome account.RefreshOutcome,
	now time.Time,
) (*AccountCredentials, error) {
	newCreds, err := mergeCredentialsPatch(oldCreds, outcome.Result.GetCredentialsPatchJson(), accountID)
	if err != nil {
		return nil, fmt.Errorf("apply refresh credentials patch: %w", err)
	}
	e.forgetRejectedRefresh(accountID)
	e.acctSvc.StoreSubscription(ctx, accountID, outcome.Subscription)

	var expTime *time.Time
	if exp := effectiveTokenExpiry(newCreds); exp > 0 {
		t := time.Unix(exp, 0).UTC()
		expTime = &t
	}
	var verifiedTime *time.Time
	if outcome.Subscription.VerifiedAt > 0 {
		t := time.Unix(outcome.Subscription.VerifiedAt, 0).UTC()
		verifiedTime = &t
	} else if outcome.Subscription.Plan != "" || outcome.Subscription.ActiveUntil != "" {
		t := now.UTC()
		verifiedTime = &t
	}

	saveErr := e.accounts.SaveRefreshedCredentials(ctx, TokenRefreshUpdate{
		AccountID:               accountID,
		Credentials:             newCreds,
		TokenExpiresAt:          expTime,
		Email:                   newCreds.Email,
		ChatGPTAccountID:        newCreds.ChatGPTAccountID,
		PlanType:                newCreds.PlanType,
		SubscriptionActiveUntil: newCreds.SubscriptionActiveUntil,
		SubscriptionVerifiedAt:  verifiedTime,
		InstallationID:          newCreds.InstallationID,
	})
	if saveErr != nil {
		return nil, saveErr
	}
	return &newCreds, nil
}

func mergeCredentialsPatch(base AccountCredentials, patchJSON string, accountID int64) (AccountCredentials, error) {
	baseBytes, _ := json.Marshal(base)
	var merged map[string]any
	_ = json.Unmarshal(baseBytes, &merged)
	if merged == nil {
		merged = make(map[string]any)
	}
	var patch map[string]any
	if err := json.Unmarshal([]byte(patchJSON), &patch); err != nil {
		return AccountCredentials{}, err
	}
	for k, v := range patch {
		if v == nil {
			delete(merged, k)
		} else {
			merged[k] = v
		}
	}
	mergedBytes, _ := json.Marshal(merged)
	parsed, err := account.ParseCredentials(string(mergedBytes))
	if err != nil {
		return AccountCredentials{}, err
	}
	if parsed.InstallationID == "" && accountID > 0 {
		parsed.InstallationID = codexprim.AccountInstallationID(accountID)
	}
	return parsed, nil
}

func (e *Engine) runProactiveRefreshLoop() {
	ticker := time.NewTicker(e.refreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-e.bgCtx.Done():
			return
		case <-ticker.C:
			_ = e.RunProactiveRefreshPass(e.bgCtx)
		}
	}
}

// RunProactiveRefreshPass queries expiring active accounts and refreshes any expiring within ProactiveRefreshWindow (10m).
func (e *Engine) RunProactiveRefreshPass(ctx context.Context) int {
	if e == nil || e.accounts == nil {
		return 0
	}
	if e.locker != nil {
		unlock, ok, err := e.locker.TryLock(ctx, proactiveRefreshPassLockKey, proactiveRefreshPassLockTTL)
		if err != nil || !ok {
			return 0
		}
		defer unlock(context.WithoutCancel(ctx))
	}
	before := e.now().Add(e.refreshWindow)
	list, err := e.accounts.ListExpiringAccounts(ctx, before)
	if err != nil {
		e.log.Warn("codex-hub: list expiring accounts for proactive refresh failed", "error", err.Error())
		return 0
	}
	threshold := before.Unix()
	refreshed := 0
	for _, acc := range list {
		if ctx.Err() != nil {
			break
		}
		if !acc.IsEnabled() {
			continue
		}
		creds := acc.ResolvedCredentials()
		exp := effectiveTokenExpiry(creds)
		if creds.RefreshToken == "" || exp <= 0 || exp > threshold || e.skipEarlyRefresh(acc.ID, creds) {
			continue
		}
		if _, rErr := e.RefreshToken(ctx, acc.ID, RefreshReasonProactive); rErr == nil {
			refreshed++
		}
	}
	return refreshed
}

func effectiveTokenExpiry(c AccountCredentials) int64 {
	if c.ExpiresAt > 0 {
		return c.ExpiresAt
	}
	return account.TokenExpiry(c.AccessToken)
}

func normalizeRefreshReason(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "proactive", "proactive_expiry", "scheduled", "saved":
		return RefreshReasonProactive
	case "401", "unauthorized", "unauthorized_recovery":
		return refreshReasonUnauthorizedRecovery
	case "forced":
		return "forced"
	default:
		return strings.TrimSpace(raw)
	}
}

func personaTLSProfile(userAgent, originator string) string {
	return persona.ResolvePersona(userAgent, originator, OfficialVersion).TLSProfile()
}
