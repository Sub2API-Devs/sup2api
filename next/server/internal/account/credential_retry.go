package account

import (
	"context"
	"log/slog"
	"net/http"
)

// Renewal after an upstream 401 outside the gateway (CONTRACTS §175): a
// console test, a probe and a quota query renew the refused credentials
// (RecoverCredentials) and run once more, as a gateway attempt does
// (gateway/recovery.go).

// credentialCall is one upstream call on account a, whose credentials
// decrypt to plain. It returns the credentials the upstream itself answered
// 401, nil after any other outcome (refusedCredentials).
type credentialCall func(a *row, plain []byte) (refused []byte)

// refusedCredentials is plain when upstreamStatus, the status the upstream
// itself answered them with, is 401, else nil.
func refusedCredentials(upstreamStatus int, plain []byte) []byte {
	if upstreamStatus != http.StatusUnauthorized {
		return nil
	}
	return plain
}

// withCredentialRetry runs call on a and, when the upstream refused its
// credentials and they were renewed, once more on the account read afresh.
// The outcome of the last run is the call's: without a second run the first
// one stands. A disabled account is renewed like any other.
func (s *Service) withCredentialRetry(ctx context.Context, a *row, plain []byte, call credentialCall) {
	refused := call(a, plain)
	if refused == nil || !s.renewRefused(ctx, a, refused) {
		return
	}
	fresh, err := s.loadLive(ctx, a.ID)
	if err == nil {
		plain, err = s.decrypt(fresh.PluginKey, fresh.CredEnc)
	}
	if err != nil {
		slog.WarnContext(ctx, "account: read renewed credentials", "account", a.ID, "err", err)
		return
	}
	call(fresh, plain)
}

// renewRefused has RecoverCredentials renew the credentials an upstream
// refused, when a's type declares refresh, and reports whether the call may
// run again. It waits no longer than ctx; a renewal under way finishes
// without it (renewalContext).
func (s *Service) renewRefused(ctx context.Context, a *row, refused []byte) bool {
	if decl, _ := s.refreshDecl(a.PluginKey, a.Type); decl == nil {
		return false
	}
	renewed, done := false, make(chan struct{})
	go runRecovered(ctx, func() {
		defer close(done)
		ok, err := s.RecoverCredentials(ctx, a.ID, refused)
		if err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "account: renew credentials after 401", "account", a.ID, "err", err)
		}
		renewed = ok
	})
	select {
	case <-done:
		return renewed && ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}
