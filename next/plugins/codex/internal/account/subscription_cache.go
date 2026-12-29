package account

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// KVSubscriptionNamespace stores per-account cached ChatGPT plan snapshots, for 15 minutes
// so that cross-month renewals propagate automatically.
const KVSubscriptionNamespace = "subscription"

// Subscription is one account's ChatGPT plan, billing-period end, token expiry,
// and most recent upstream verification timestamp. ActiveUntil is RFC 3339 UTC.
type Subscription struct {
	Plan        string `json:"plan,omitempty"`
	ActiveUntil string `json:"active_until,omitempty"`
	ExpiresAt   int64  `json:"expires_at,omitempty"`
	VerifiedAt  int64  `json:"verified_at,omitempty"`
	UpdatedAt   int64  `json:"updated_at,omitempty"`
}

func (s Subscription) known() bool { return s.Plan != "" || s.ActiveUntil != "" }

// SubscriptionSummaryResponse answers POST /subscription/summary, keyed by account ID string.
type SubscriptionSummaryResponse struct {
	Accounts map[string]Subscription `json:"accounts"`
}

// Subscription returns c's plan snapshot from stored credential metadata.
func (c Credentials) Subscription() Subscription {
	plan := codexprim.NormalizePlanType(c.PlanType)
	until := NormalizeSubscriptionTime(c.SubscriptionActiveUntil)
	if plan == "free" {
		until = ""
	}
	sub := Subscription{
		Plan:        plan,
		ActiveUntil: until,
		ExpiresAt:   c.ExpiresAt,
	}
	if sub.known() && c.SubscriptionVerifiedAt > 0 {
		sub.VerifiedAt = c.SubscriptionVerifiedAt
	}
	return sub
}

func (s *Service) newSubscriptionCache() *subhubclient.AccountCache[Subscription] {
	return subhubclient.NewAccountCache(subhubclient.AccountCacheConfig[Subscription]{
		Host:      s.host,
		Namespace: KVSubscriptionNamespace,
		TTL:       SubscriptionCacheTTL,
		Fill:      s.fillSubscriptions,
	})
}

// StoreSubscription caches account id's plan snapshot with a 15-minute TTL.
func (s *Service) StoreSubscription(ctx context.Context, id int64, sub Subscription) {
	if !sub.known() {
		return
	}
	sub.UpdatedAt = s.now().Unix()
	s.logCacheError(KVSubscriptionNamespace, id, s.subs.Load().Store(ctx, id, sub))
}

// DeleteSubscription evicts account id's cached subscription.
func (s *Service) DeleteSubscription(ctx context.Context, id int64) {
	s.logCacheError(KVSubscriptionNamespace, id, s.subs.Load().Delete(ctx, id))
}

// ClearSubscriptionNegativeMemos lets the accounts nothing was known of be asked about again,
// after the hub settings changed.
func (s *Service) ClearSubscriptionNegativeMemos() {
	s.subs.Store(s.newSubscriptionCache())
}

// peekCachedSubscription is the stored snapshot of id. Unlike the cache it never asks the hub.
func (s *Service) peekCachedSubscription(ctx context.Context, id int64) (Subscription, bool) {
	kv, err := s.kv()
	if err != nil || id <= 0 {
		return Subscription{}, false
	}
	raw, found, err := kv.Get(ctx, KVSubscriptionNamespace, accountKey(id))
	var sub Subscription
	if err != nil || !found || json.Unmarshal(raw, &sub) != nil {
		return Subscription{}, false
	}
	return sub, sub.known()
}

// LoadSubscriptions returns the known plan snapshots of ids, querying
// POST /api/v1/accounts/summaries on KV misses so cross-month renewals and
// refreshed token_expires_at propagate automatically.
func (s *Service) LoadSubscriptions(ctx context.Context, ids []int64) (map[string]Subscription, error) {
	subs, err := loadCached(ctx, s.subs.Load(), ids)
	maps.DeleteFunc(subs, func(_ string, sub Subscription) bool { return !sub.known() })
	return subs, err
}

// loadCached returns the entries of ids keyed by account id string, as the summary routes
// answer them.
func loadCached[T any](ctx context.Context, c *subhubclient.AccountCache[T], ids []int64) (map[string]T, error) {
	values, err := c.GetMany(ctx, ids)
	out := make(map[string]T, len(values))
	for id, v := range values {
		out[accountKey(id)] = v
	}
	return out, err
}

func (s *Service) logCacheError(ns string, id int64, err error) {
	if err != nil {
		s.log().Warn("codex: write the account cache", "namespace", ns, "account_id", id, "error", err.Error())
	}
}

// fillSubscriptions reads the plans of ids from codex-hub. An account nothing is known of is
// left out, and asked about again after a while.
func (s *Service) fillSubscriptions(ctx context.Context, ids []int64) (map[int64]Subscription, error) {
	out := make(map[int64]Subscription, len(ids))
	h := s.host()
	if h == nil {
		return out, nil
	}
	bindings := s.LoadHubBindingsMany(ctx, ids)
	targets := make([]subBatchTarget, 0, len(ids))
	for _, id := range ids {
		acc, err := h.Account(ctx, id)
		if err != nil {
			// Its binding may still tell the hub which account is meant.
			s.log().Warn("codex: read the account of a plan", "account_id", id, "error", err.Error())
		}
		creds, _ := ParseCredentials(acc.GetCredentialsJson())
		bind := bindings[id]
		rawKey := subhubclient.CleanSecret(creds.AccountAPIKey)
		targets = append(targets, subBatchTarget{
			localID:     id,
			remoteID:    cmp.Or(creds.RemoteAccountID, bind.RemoteAccountID),
			rawKey:      rawKey,
			keyHash:     cmp.Or(subhubclient.NormalizeKeyHash(rawKey), bind.KeyHash),
			fallbackSub: creds.Subscription(),
		})
	}
	s.applyHubBatchSummaries(ctx, targets, s.now().Unix(), out)
	return out, nil
}

func (s *Service) applyHubBatchSummaries(
	ctx context.Context,
	targets []subBatchTarget,
	nowUnix int64,
	out map[int64]Subscription,
) {
	applyFallback := func(t subBatchTarget) {
		if t.fallbackSub.known() {
			fb := t.fallbackSub
			if fb.VerifiedAt <= 0 {
				fb.VerifiedAt = nowUnix
			}
			fb.UpdatedAt = nowUnix
			out[t.localID] = fb
		}
	}

	hubBase, hubKey, ok := validHubAdminConfig(s.settings())
	reqPayload, hasKeys := buildSummariesQueryPayload(targets, false)
	if !ok || !hasKeys {
		for _, t := range targets {
			applyFallback(t)
		}
		return
	}
	r, err := s.sendHub(ctx, subhubclient.Request{
		Method: http.MethodPost, URL: hubBase + subhubclient.HubAccountsSummariesPath, Bearer: hubKey, Payload: reqPayload, Background: true,
	})
	if !hubSucceeded(r, err) {
		for _, t := range targets {
			applyFallback(t)
		}
		return
	}
	data := hubData(r.GetBody())
	byID := data.Get("by_id")
	byKey := data.Get("by_key")
	for _, t := range targets {
		item := lookupSummaryItem(byID, byKey, t.remoteID, t.keyHash)
		if !item.IsObject() {
			applyFallback(t)
			continue
		}
		s.applyOneSummaryTarget(ctx, t, item, nowUnix, out, applyFallback)
	}
}

func (s *Service) applyOneSummaryTarget(
	ctx context.Context,
	t subBatchTarget,
	item gjson.Result,
	nowUnix int64,
	out map[int64]Subscription,
	applyFallback func(subBatchTarget),
) {
	if itemID := item.Get("account_id").Int(); itemID > 0 {
		s.StoreHubBinding(ctx, t.localID, itemID, t.rawKey)
	}
	s.cacheSummaryExtras(ctx, t.localID, item)

	plan := codexprim.NormalizePlanType(cmp.Or(item.Get("plan_type").Str, item.Get("plan").Str))
	until := NormalizeSubscriptionTime(cmp.Or(item.Get("subscription_active_until").Str, item.Get("active_until").Str))
	if plan == "free" {
		until = ""
	}
	expMs, _ := parseTimestampStringMillis(item.Get("token_expires_at").Str)
	if expMs <= 0 {
		expMs = t.fallbackSub.ExpiresAt
	}
	verAt := max(item.Get("verified_at").Int(), 0)
	if verAt <= 0 {
		if parsedVer, ok := parseFlexibleUnixSeconds(
			[]byte(strconv.Quote(strings.TrimSpace(item.Get("subscription_verified_at").Str))),
		); ok {
			verAt = parsedVer
		}
	}
	sub := Subscription{
		Plan:        plan,
		ActiveUntil: until,
		ExpiresAt:   expMs,
		VerifiedAt:  verAt,
		UpdatedAt:   nowUnix,
	}
	if !sub.known() {
		applyFallback(t)
		return
	}
	if sub.VerifiedAt <= 0 {
		sub.VerifiedAt = nowUnix
	}
	out[t.localID] = sub
}

// NormalizeSubscriptionTime canonicalizes an RFC 3339 timestamp to UTC RFC3339, or "" if invalid.
func NormalizeSubscriptionTime(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().Format(time.RFC3339)
		}
	}
	return ""
}

func newerSubscriptionTime(a, b string) string {
	na, nb := NormalizeSubscriptionTime(a), NormalizeSubscriptionTime(b)
	switch {
	case na == "":
		return nb
	case nb == "":
		return na
	}
	ta, _ := time.Parse(time.RFC3339, na)
	tb, _ := time.Parse(time.RFC3339, nb)
	if tb.After(ta) {
		return nb
	}
	return na
}

// HandleSubscriptionSummary returns the plan snapshots of the requested
// accounts from the cache; 503 when the cache cannot be read.
func (s *Service) HandleSubscriptionSummary(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	return s.serveSummary(req, func(ids []int64) (any, error) {
		subs, err := s.LoadSubscriptions(ctx, ids)
		return SubscriptionSummaryResponse{Accounts: subs}, err
	})
}

func (s *Service) cacheSummaryExtras(ctx context.Context, localAccountID int64, item gjson.Result) {
	if localAccountID <= 0 {
		return
	}
	if item.Get("reset_credits_available").Int() > 0 || hasHubResetCreditsTimestamp(item.Get("reset_credits_updated_at")) {
		s.StoreResetCount(ctx, localAccountID, int(item.Get("reset_credits_available").Int()))
	}
	if snap, ok := extractHubCreditsSnapshot(item, s.now().Unix()); ok {
		s.StoreCredits(ctx, localAccountID, snap)
	}
}
