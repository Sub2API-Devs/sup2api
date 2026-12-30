package engine

import (
	"context"
	"time"
)

const refreshReasonUnauthorizedRecovery = "unauthorized_recovery"

// accessTokenUnexpired reports whether creds hold an access token whose known expiry is still ahead.
func accessTokenUnexpired(creds AccountCredentials, now time.Time) bool {
	return creds.AccessToken != "" && effectiveTokenExpiry(creds) > now.Unix()
}

// syncRefreshOutcome passes a refresh answer to the client simulation. A refused early refresh leaves the
// access token in use, so it only re-evaluates background telemetry: purging the runtime state would
// give every following turn a new session.
func (e *Engine) syncRefreshOutcome(ctx context.Context, done *finishedRefresh) {
	sync := done.outcome.Sync
	keepSessions := sync.PermanentRejected && done.reason != refreshReasonUnauthorizedRecovery && accessTokenUnexpired(done.old, done.at)
	if keepSessions {
		sync.PermanentRejected = false
	}
	e.sim.OnRefreshSynced(ctx, done.account, done.old, sync)
	if svc := e.sim.Service(); keepSessions && svc != nil {
		svc.NotifyAccountChanged(ctx, done.account.GetId(), false)
	}
}
