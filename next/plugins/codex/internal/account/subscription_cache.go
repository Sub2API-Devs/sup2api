package account

import (
	"cmp"
	"context"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// KVSubscriptionNamespace stores per-account cached ChatGPT plan snapshots.
	KVSubscriptionNamespace = "subscription"
	// SubscriptionTTL bounds how long a cached snapshot lives without refresh.
	SubscriptionTTL = 30 * 24 * time.Hour
)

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

// StoreSubscription caches account id's plan snapshot in KV; an empty snapshot is skipped.
func (s *Service) StoreSubscription(ctx context.Context, id int64, sub Subscription) {
	if id <= 0 || !sub.known() || s.host() == nil {
		return
	}
	sub.UpdatedAt = s.now().Unix()
	if err := s.saveCached(ctx, KVSubscriptionNamespace, accountKey(id), sub, SubscriptionTTL); err != nil {
		s.log().Warn("codex: cache the subscription", "account_id", id, "error", err.Error())
	}
}

// LoadSubscriptions reads cached plan snapshots for ids in a single batch KV call.
func (s *Service) LoadSubscriptions(ctx context.Context, ids []int64) map[string]Subscription {
	return loadCachedMany[Subscription](ctx, s, KVSubscriptionNamespace, ids)
}

// HandleSubscriptionSummary returns cached plan snapshots for the requested
// accounts. It only reads KV: no upstream request and no credential read.
func (s *Service) HandleSubscriptionSummary(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	ids, bad := s.readSummaryIDs(req)
	if bad != nil {
		return bad, nil
	}
	return pluginsdk.DataResponse(SubscriptionSummaryResponse{Accounts: s.LoadSubscriptions(ctx, ids)}), nil
}
