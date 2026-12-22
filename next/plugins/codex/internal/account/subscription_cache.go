package account

import (
	"cmp"
	"context"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// KVSubscriptionNamespace stores per-account cached ChatGPT plan snapshots
// (accountCache: no expiry, filled from the account's stored credentials).
const KVSubscriptionNamespace = "subscription"

// Subscription is one account's ChatGPT plan and billing-period end as last
// seen in its id_token (or, for Plan, a newer usage answer). ActiveUntil is
// RFC 3339 UTC; empty fields are unknown.
type Subscription struct {
	Plan        string `json:"plan,omitempty"`
	ActiveUntil string `json:"active_until,omitempty"`
	UpdatedAt   int64  `json:"updated_at,omitempty"`
}

func (s Subscription) known() bool { return s.Plan != "" || s.ActiveUntil != "" }

// SubscriptionSummaryResponse answers POST /subscription/summary, keyed by account ID string.
type SubscriptionSummaryResponse struct {
	Accounts map[string]Subscription `json:"accounts"`
}

// Subscription returns c's plan snapshot: the claims of a readable id_token
// first, then the stored plan_type and subscription_active_until.
func (c Credentials) Subscription() Subscription {
	var id JWTIdentity
	if c.IDToken != MaskedSecret {
		id = ParseJWTIdentity(c.IDToken, "")
	}
	return Subscription{
		Plan:        cmp.Or(id.PlanType, c.PlanType),
		ActiveUntil: cmp.Or(id.SubscriptionActiveUntil, c.SubscriptionActiveUntil),
	}
}

// StoreSubscription caches account id's plan snapshot; an empty snapshot is skipped.
func (s *Service) StoreSubscription(ctx context.Context, id int64, sub Subscription) {
	if !sub.known() {
		return
	}
	sub.UpdatedAt = s.now().Unix()
	s.subs.Store(ctx, id, sub)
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
