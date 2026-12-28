package account

import (
	"cmp"
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// KVSubscriptionNamespace stores per-account cached ChatGPT plan snapshots
// (accountCache: 15-minute TTL so cross-month renewals propagate automatically).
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

// StoreSubscription caches account id's plan snapshot with a 15-minute TTL.
func (s *Service) StoreSubscription(ctx context.Context, id int64, sub Subscription) {
	if !sub.known() {
		return
	}
	sub.UpdatedAt = s.now().Unix()
	s.subs.Store(ctx, id, sub)
}

// DeleteSubscription evicts account id's cached subscription and negative memo.
func (s *Service) DeleteSubscription(ctx context.Context, id int64) {
	if s == nil || id <= 0 {
		return
	}
	s.subs.Delete(ctx, id)
}

// ClearSubscriptionNegativeMemos clears in-memory negative subscription memos.
func (s *Service) ClearSubscriptionNegativeMemos() {
	if s == nil || s.subs == nil {
		return
	}
	s.subs.ClearNegativeMemos()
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
	return sub, ok && sub.known()
}

// LoadSubscriptions returns the known plan snapshots of ids, querying
// POST /api/v1/accounts/summaries on KV misses so cross-month renewals and
// refreshed token_expires_at propagate automatically.
func (s *Service) LoadSubscriptions(ctx context.Context, ids []int64) (map[string]Subscription, error) {
	subs, err := s.subs.LoadMany(ctx, ids)
	for k, sub := range subs {
		if !sub.known() {
			delete(subs, k)
		}
	}
	return subs, err
}

func (s *Service) fillSubscriptionsBatch(ctx context.Context, ids []int64) map[int64]cacheFillResult[Subscription] {
	out := make(map[int64]cacheFillResult[Subscription], len(ids))
	h := s.host()
	if h == nil || len(ids) == 0 {
		return out
	}
	nowUnix := s.now().Unix()
	bindings := s.LoadHubBindingsMany(ctx, ids)
	targets := make([]subBatchTarget, 0, len(ids))

	for _, id := range ids {
		acc, err := h.Account(ctx, id)
		if err != nil {
			s.log().Warn("codex: fill the account cache", "namespace", KVSubscriptionNamespace, "account_id", id, "error", err.Error())
			continue
		}
		creds, _ := ParseCredentials(acc.GetCredentialsJson())
		bind := bindings[id]
		var rawKey, kh string
		if creds.AccountAPIKey != "" && creds.AccountAPIKey != MaskedSecret {
			rawKey = creds.AccountAPIKey
			kh = hashAccountKey(rawKey)
		} else {
			kh = bind.KeyHash
		}
		targets = append(targets, subBatchTarget{
			localID:     id,
			remoteID:    cmp.Or(creds.RemoteAccountID, bind.RemoteAccountID),
			rawKey:      rawKey,
			keyHash:     kh,
			fallbackSub: creds.Subscription(),
		})
	}
	if len(targets) > 0 {
		s.applyHubBatchSummaries(ctx, targets, nowUnix, out)
	}
	return out
}

func (s *Service) applyHubBatchSummaries(
	ctx context.Context,
	targets []subBatchTarget,
	nowUnix int64,
	out map[int64]cacheFillResult[Subscription],
) {
	applyFallback := func(t subBatchTarget) {
		if t.fallbackSub.known() {
			fb := t.fallbackSub
			if fb.VerifiedAt <= 0 {
				fb.VerifiedAt = nowUnix
			}
			fb.UpdatedAt = nowUnix
			out[t.localID] = cacheFillResult[Subscription]{val: fb, persist: true}
			return
		}
		out[t.localID] = cacheFillResult[Subscription]{negMemo: true}
	}

	hubBase, hubKey, ok := validHubAdminConfig(s.settings())
	reqPayload, hasKeys := buildSummariesQueryPayload(targets, false)
	if !ok || !hasKeys {
		for _, t := range targets {
			applyFallback(t)
		}
		return
	}
	r, err := s.sendHubJSON(ctx, http.MethodPost, hubBase+HubAccountsSummariesPath, hubKey, reqPayload, true)
	if err != nil || r == nil || r.GetStatus() < 200 || r.GetStatus() > 299 {
		for _, t := range targets {
			applyFallback(t)
		}
		return
	}
	data := unwrapHubData(r.GetBody())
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
	out map[int64]cacheFillResult[Subscription],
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
	out[t.localID] = cacheFillResult[Subscription]{val: sub, persist: true}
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
