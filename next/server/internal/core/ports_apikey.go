package core

import (
	"context"

	"github.com/shopspring/decimal"
)

// ============================================================ api keys & groups (owner: A)

type GroupInfo struct {
	ID              int64
	Name            string
	Status          string
	RateMultiplier  decimal.Decimal
	ModelAllowlist  []string // globs; empty = all
	ModelFilterMode string   // whitelist (default) or blacklist
	// Environment is the group layer of the environment variables (§74.3).
	Environment EnvironmentValues
	// ConversionLossPolicy is the group's conversion loss policy (§88), ""
	// to leave it to the accounts (default allow).
	ConversionLossPolicy string
}

// GroupIDs are the ids of the groups.
func GroupIDs(groups []GroupInfo) []int64 {
	ids := make([]int64, len(groups))
	for i, g := range groups {
		ids[i] = g.ID
	}
	return ids
}

// APIKeyPrincipal is the result of gateway authentication. Group.RateMultiplier
// is the group's base rate.
type APIKeyPrincipal struct {
	KeyID  int64
	UserID int64
	// SegmentID is the segment of the key's owner and RateOverride its own
	// rate in the key's group (nil = none).
	SegmentID    int64
	RateOverride *decimal.Decimal
	// KeyLimits and KeyQuota are the caps the key's owner set on it.
	KeyLimits RateLimits
	KeyQuota  KeyQuota
	// UserLimits are the caps an administrator set on the key's owner, over
	// all of its keys together (CONTRACTS §60.1).
	UserLimits RateLimits
	Group      GroupInfo
	// OverdraftLimit is the owner's users.overdraft_limit, nil for the
	// billing settings' default (BalanceGate).
	OverdraftLimit *decimal.Decimal
}

// Rates are the rate levels of the key's owner in the key's group, the
// model aside: Pricer.Resolve adds those of a model.
func (p *APIKeyPrincipal) Rates() RateLevels {
	return RateLevels{Segment: p.RateOverride, Group: p.Group.RateMultiplier}
}

// KeyQuota is an API key's spend cap in USD (Limit 0 = unlimited) and what
// its requests were charged so far (CONTRACTS §61).
type KeyQuota struct {
	Limit decimal.Decimal `json:"quota_limit"`
	Used  decimal.Decimal `json:"quota_used"`
}

// Exhausted reports whether a capped key has spent its quota.
func (q KeyQuota) Exhausted() bool { return q.Limit.IsPositive() && q.Used.GreaterThanOrEqual(q.Limit) }

// KeyUsageReporter answers GET /v1/usage for an authenticated API key: what
// it can still spend, its caps and what it used (CONTRACTS §62). The answer
// is written as JSON.
type KeyUsageReporter interface {
	KeyUsage(ctx context.Context, p *APIKeyPrincipal) (any, error)
}

// GroupModelLister lists the models an account group offers, by the rule of
// the console's group and price pages (group.Models.Offered): a model one of
// its accounts declares, or a priced model when one declares none, within
// the group's model policy. The gateway answers GET /v1/models with the
// models of the key's group.
type GroupModelLister interface {
	// OfferedModels returns the models of g (its ID and model policy),
	// sorted; never nil without an error.
	OfferedModels(ctx context.Context, g GroupInfo) ([]string, error)
}

// APIKeyAuthenticator resolves a raw client key. Errors: ErrUnauthenticated
// (unknown/disabled/expired key or disabled user), ErrPermissionDenied (user
// lacks gateway:use or the group is not available to the user).
type APIKeyAuthenticator interface {
	Authenticate(ctx context.Context, rawKey string) (*APIKeyPrincipal, error)
}

// APIKeyChange names the API keys whose authentication may have changed
// (ChannelAPIKeyChanged): those of the hashes and of the owners. A change
// naming neither is every key.
type APIKeyChange struct {
	KeyHashes []string `json:"key_hashes,omitempty"`
	UserIDs   []int64  `json:"user_ids,omitempty"`
}

// APIKeyInvalidator drops what the nodes keep of API key authentication
// (apikey.Service): at once on this node, and on the others through
// ChannelAPIKeyChanged. Call it after the commit of any write that changes
// what Authenticate reads: the key, its owner, its group, the owner's
// segment and its terms in the group.
type APIKeyInvalidator interface {
	InvalidateAPIKeys(ctx context.Context, c APIKeyChange)
}

// APIKeyQuotaWatcher drops an API key from the authentication caches once
// its spend cap is reached (apikey.Service): the biller calls it after it
// billed a row of a key with a cap, so the key is refused from the next
// request on, not only when its cached row expires (CONTRACTS §168).
type APIKeyQuotaWatcher interface {
	DropIfExhausted(ctx context.Context, keyID int64)
}

// InvalidateAPIKeys is inv.InvalidateAPIKeys; a nil inv does nothing.
func InvalidateAPIKeys(ctx context.Context, inv APIKeyInvalidator, c APIKeyChange) {
	if inv != nil {
		inv.InvalidateAPIKeys(ctx, c)
	}
}
