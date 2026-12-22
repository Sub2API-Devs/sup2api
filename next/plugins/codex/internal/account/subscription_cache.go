package account

import (
	"cmp"
	"context"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// KVSubscriptionNamespace stores per-account cached ChatGPT plan snapshots
// (accountCache: no expiry, filled from the account's stored credentials).
const KVSubscriptionNamespace = "subscription"

// Subscription is one account's ChatGPT plan, billing-period end, and most
// recent upstream verification timestamp. ActiveUntil is RFC 3339 UTC; empty
// fields are unknown.
type Subscription struct {
	Plan        string `json:"plan,omitempty"`
	ActiveUntil string `json:"active_until,omitempty"`
	VerifiedAt  int64  `json:"verified_at,omitempty"`
	UpdatedAt   int64  `json:"updated_at,omitempty"`
}

func (s Subscription) known() bool { return s.Plan != "" || s.ActiveUntil != "" }

// SubscriptionSummaryResponse answers POST /subscription/summary, keyed by account ID string.
type SubscriptionSummaryResponse struct {
	Accounts map[string]Subscription `json:"accounts"`
}

// Subscription returns c's plan snapshot from readable id_token and access_token
// JWT claims first, falling back to stored plan_type, subscription_active_until,
// and conservative expires_at-10d verification lower bound when tokens are masked.
func (c Credentials) Subscription() Subscription {
	var idTok, accTok string
	if c.IDToken != MaskedSecret {
		idTok = c.IDToken
	}
	if c.AccessToken != MaskedSecret {
		accTok = c.AccessToken
	}
	id := ParseJWTIdentity(idTok, accTok)
	sub := Subscription{
		Plan:        cmp.Or(id.PlanType, c.PlanType),
		ActiveUntil: newerSubscriptionTime(id.SubscriptionActiveUntil, c.SubscriptionActiveUntil),
	}
	if sub.known() {
		sub.VerifiedAt = id.IssuedAt
		if sub.VerifiedAt <= 0 && c.ExpiresAt > 0 {
			sub.VerifiedAt = max(c.ExpiresAt-tokenMaxTTLSeconds, 0)
		}
	}
	return sub
}

// StoreSubscription caches account id's plan snapshot; an empty snapshot is skipped.
func (s *Service) StoreSubscription(ctx context.Context, id int64, sub Subscription) {
	if !sub.known() {
		return
	}
	sub.UpdatedAt = s.now().Unix()
	s.subs.Store(ctx, id, sub)
}

func (s *Service) peekCachedSubscription(ctx context.Context, id int64) (Subscription, bool) {
	if id <= 0 {
		return Subscription{}, false
	}
	kv, err := s.kv()
	if err != nil {
		return Subscription{}, false
	}
	raw, found, err := kv.Get(ctx, KVSubscriptionNamespace, accountKey(id))
	if err != nil || !found {
		return Subscription{}, false
	}
	sub, _, ok := s.subs.decode(id, raw)
	return sub, ok
}

// RecordVerifiedPlan records a real-time plan_type confirmed by background
// wham/accounts/check, preserving any known ActiveUntil and bumping VerifiedAt.
func (s *Service) RecordVerifiedPlan(ctx context.Context, id int64, planType string) {
	clean := codexprim.NormalizePlanType(planType)
	if s == nil || id <= 0 || clean == "" {
		return
	}
	sub, ok := s.peekCachedSubscription(ctx, id)
	if !ok {
		if subs, err := s.subs.LoadMany(ctx, []int64{id}); err == nil {
			sub = subs[accountKey(id)]
		}
	}
	sub.Plan = clean
	sub.VerifiedAt = max(sub.VerifiedAt, s.now().Unix())
	s.StoreSubscription(ctx, id, sub)
}

// LoadSubscriptions returns the known plan snapshots of ids, filling the
// accounts the cache has never seen from their stored credentials. Accounts
// checked without plan data are cached as such and left out.
func (s *Service) LoadSubscriptions(ctx context.Context, ids []int64) (map[string]Subscription, error) {
	subs, err := s.subs.LoadMany(ctx, ids)
	for k, sub := range subs {
		if !sub.known() {
			delete(subs, k)
		}
	}
	return subs, err
}

// readSubscription is the subscription cache's fill: the plan snapshot of the
// account's stored credentials (no upstream request; the host audits the
// read). Credentials without plan data give an empty snapshot, which is
// cached so the account is not read again until its credentials change.
func (s *Service) readSubscription(ctx context.Context, id int64) (Subscription, error) {
	h := s.host()
	if h == nil {
		return Subscription{}, pluginsdk.ErrHostNotReady
	}
	acc, err := h.Account(ctx, id)
	if err != nil {
		return Subscription{}, err
	}
	creds, _ := ParseCredentials(acc.GetCredentialsJson())
	sub := creds.Subscription()
	sub.UpdatedAt = s.now().Unix()
	return sub, nil
}

// HandleSubscriptionSummary returns the plan snapshots of the requested
// accounts from the cache (filling missing ones from stored credentials,
// never from OpenAI); 503 when the cache cannot be read.
func (s *Service) HandleSubscriptionSummary(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	return s.serveSummary(req, func(ids []int64) (any, error) {
		subs, err := s.LoadSubscriptions(ctx, ids)
		return SubscriptionSummaryResponse{Accounts: subs}, err
	})
}
