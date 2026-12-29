package engine

import (
	"context"
	"crypto/sha256"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/account"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const refreshReasonUnauthorizedRecovery = "unauthorized_recovery"

// accessTokenUnexpired reports whether creds hold an access token whose known expiry is still ahead.
func accessTokenUnexpired(creds AccountCredentials, now time.Time) bool {
	return creds.AccessToken != "" && effectiveTokenExpiry(creds) > now.Unix()
}

// rememberRejectedRefresh records the refresh token OpenAI just refused for accountID.
func (e *Engine) rememberRejectedRefresh(accountID int64, refreshToken string) {
	e.proactiveRejected.Store(accountID, sha256.Sum256([]byte(refreshToken)))
}

func (e *Engine) forgetRejectedRefresh(accountID int64) {
	e.proactiveRejected.Delete(accountID)
}

// skipEarlyRefresh reports whether an early refresh is pointless: OpenAI already refused this refresh token
// and the access token still works. Once the access token expires or is refused, every call refreshes for real.
func (e *Engine) skipEarlyRefresh(accountID int64, creds AccountCredentials) bool {
	if !accessTokenUnexpired(creds, e.now()) {
		return false
	}
	rejected, ok := e.proactiveRejected.Load(accountID)
	return ok && rejected == sha256.Sum256([]byte(creds.RefreshToken))
}

// syncRefreshOutcome passes a refresh answer to the client simulation. A refused early refresh leaves the
// access token in use, so it only re-evaluates background telemetry: purging the runtime state would
// give every following turn a new session.
func (e *Engine) syncRefreshOutcome(
	ctx context.Context,
	acc *pluginv1.Account,
	oldCreds AccountCredentials,
	sync account.SyncInfo,
	normReason string,
	now time.Time,
) {
	keepSessions := sync.PermanentRejected && normReason != refreshReasonUnauthorizedRecovery && accessTokenUnexpired(oldCreds, now)
	if keepSessions {
		sync.PermanentRejected = false
	}
	e.sim.OnRefreshSynced(ctx, acc, oldCreds, sync)
	if svc := e.sim.Service(); keepSessions && svc != nil {
		svc.NotifyAccountChanged(ctx, acc.GetId(), false)
	}
}
