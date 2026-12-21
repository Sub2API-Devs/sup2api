package bgtelemetry

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// TTLPendingInitialBoot bounds how long an account.created / re-authorization event
	// waits for the first credential-bearing quota read (or traffic) to wake the owner.
	TTLPendingInitialBoot = 15 * time.Minute
	// TTLPendingBootAuth bounds how long a quota read that raced ahead of its
	// account.created / account.updated event keeps its credentials for that event.
	TTLPendingBootAuth = 2 * time.Minute
	// pendingBootAuthSkew tolerates node clock skew between the core's event timestamp
	// and the plugin node that stashed the post-save quota credentials.
	pendingBootAuthSkew = 2 * time.Second
)

// KeyPendingInitialBoot formats `cli:initboot:<acct_id>`.
func KeyPendingInitialBoot(accountID int64) string {
	return "cli:initboot:" + strconv.FormatInt(accountID, 10)
}

// KeyPendingBootAuth formats the BackendOnly credential stash `cli:bootauth:<acct_id>`.
func KeyPendingBootAuth(accountID int64) string {
	return "cli:bootauth:" + strconv.FormatInt(accountID, 10)
}

// pendingBootAuth is the BackendOnly credential stash a quota read leaves for a
// just-created or re-authorized account whose lifecycle event has not arrived yet.
type pendingBootAuth struct {
	Auth      TurnAuthInput `json:"auth"`
	ProxyURL  string        `json:"proxy_url,omitempty"`
	SavedAtMs int64         `json:"saved_at_ms"`
}

// ArmInitialAccountBoot coordinates the official CLI's first launch after an account is
// created or re-authorized (occurredAtMs is the event time, 0 when unknown): a quota read
// that already stashed fresh credentials wakes the owner at once; otherwise the account
// is armed so the next quota read or request wakes it. Quota reads never wake unarmed
// idle accounts.
func (s *Service) ArmInitialAccountBoot(ctx context.Context, accountID, occurredAtMs int64) {
	if accountID <= 0 || s.shuttingDown.Load() {
		return
	}
	if s.consumePendingBootAuth(ctx, accountID, occurredAtMs) {
		return
	}
	err := s.store.WriteBackendOnly(ctx, pluginsdk.KVItem{
		Key: KeyPendingInitialBoot(accountID), Value: []byte("1"), TTL: TTLPendingInitialBoot,
	})
	if err == nil {
		// Re-check after publishing the flag: a concurrent quota read either sees the
		// flag or left its stash for us (write-then-read on both sides).
		s.consumePendingBootAuth(ctx, accountID, occurredAtMs)
	}
}

// ClearPendingInitialBoot drops the armed flag and any stashed credentials, so a
// disabled or deleted account is never cold-booted by a later quota read.
func (s *Service) ClearPendingInitialBoot(ctx context.Context, accountID int64) {
	if accountID > 0 {
		_ = s.store.DeleteBackendOnly(ctx, KeyPendingInitialBoot(accountID), KeyPendingBootAuth(accountID))
	}
}

// WakeAccountProcess starts (or keeps alive) the account's background client process for
// a request the official CLI can only send from a running process (connection test,
// modelcheck probe). It never takes owner locks on the calling goroutine ([P1] F-06).
func (s *Service) WakeAccountProcess(ctx context.Context, accountID int64, auth TurnAuthInput, proxyURL string) {
	if accountID <= 0 || strings.TrimSpace(auth.AccessToken) == "" || s.shuttingDown.Load() {
		return
	}
	s.ClearPendingInitialBoot(ctx, accountID)
	s.touchAccount(ctx, accountID, auth, proxyURL)
}

// OnQuotaAccountTouch is called with the credentials of a successful (or about to be sent)
// wham/usage read. It wakes armed accounts; for accounts without client state, local owner
// or with unseen credentials it only stashes them briefly for a racing lifecycle event.
func (s *Service) OnQuotaAccountTouch(ctx context.Context, accountID int64, auth TurnAuthInput, proxyURL string) {
	if accountID <= 0 || strings.TrimSpace(auth.AccessToken) == "" || s.shuttingDown.Load() {
		return
	}
	if s.consumeInitialBootFlag(ctx, accountID, auth, proxyURL) || !s.needsBootAuthStash(ctx, accountID, auth.AccessToken) {
		return
	}
	raw, err := json.Marshal(pendingBootAuth{Auth: auth, ProxyURL: strings.TrimSpace(proxyURL), SavedAtMs: s.store.NowMs()})
	if err != nil {
		return
	}
	if s.store.WriteBackendOnly(ctx, pluginsdk.KVItem{Key: KeyPendingBootAuth(accountID), Value: raw, TTL: TTLPendingBootAuth}) == nil {
		s.consumeInitialBootFlag(ctx, accountID, auth, proxyURL)
	}
}

func (s *Service) consumeInitialBootFlag(ctx context.Context, accountID int64, auth TurnAuthInput, proxyURL string) bool {
	if _, ok := s.store.ReadBackendOnly(ctx, KeyPendingInitialBoot(accountID)); !ok {
		return false
	}
	s.WakeAccountProcess(ctx, accountID, auth, proxyURL)
	return true
}

func (s *Service) consumePendingBootAuth(ctx context.Context, accountID, occurredAtMs int64) bool {
	raw, ok := s.store.ReadBackendOnly(ctx, KeyPendingBootAuth(accountID))
	if !ok {
		return false
	}
	var p pendingBootAuth
	fresh := json.Unmarshal(raw, &p) == nil && strings.TrimSpace(p.Auth.AccessToken) != "" &&
		(occurredAtMs <= 0 || p.SavedAtMs >= occurredAtMs-pendingBootAuthSkew.Milliseconds())
	if !fresh {
		// A stash older than the event carries the pre-save credentials: never boot with it.
		_ = s.store.DeleteBackendOnly(ctx, KeyPendingBootAuth(accountID))
		return false
	}
	s.ClearPendingInitialBoot(ctx, accountID)
	if !s.shuttingDown.Load() {
		s.touchAccount(ctx, accountID, p.Auth, p.ProxyURL)
	}
	return true
}

// needsBootAuthStash reports whether a quota read may belong to a just-saved account:
// no local owner and either no client state or credentials the client state never saw.
func (s *Service) needsBootAuthStash(ctx context.Context, accountID int64, accessToken string) bool {
	if s.owners.HasLocalOwner(accountID) {
		return false
	}
	key := simstate.KeyClientState(accountID)
	raw, ok := s.store.PeekL1(key)
	if !ok {
		raw, ok = s.store.GetFresh(ctx, key, simstate.TTLClientState)
	}
	var st ClientState
	if !ok || len(raw) == 0 || json.Unmarshal(raw, &st) != nil {
		return true
	}
	return st.LastTokenHash != tokenShortHash(accessToken)
}

func (s *Service) touchAccount(ctx context.Context, accountID int64, auth TurnAuthInput, proxyURL string) {
	s.TouchAccountOnRequest(ctx, accountID, auth.AccessToken, auth.ChatGPTAccountID, auth.InstallationID,
		auth.PlanType, proxyURL, auth.UserAgent, auth.Originator, auth.FedRAMP, false)
}
