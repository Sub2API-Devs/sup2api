package core

import (
	"context"
	"strconv"
	"time"
)

// ============================================================ caller limits (CONTRACTS §60.5)

// The scopes requests are counted and limited by: the Slots kind of their
// requests in flight (slot:<scope>:<id>) and the scope of their minute
// windows (rl:<scope>:<id>:…).
const (
	UserSlots = "user"
	KeySlots  = "apikey"
	// GlobalSlots is the whole site, whose one subject is GlobalSubjectID. It
	// has no caps: it is counted for the dashboard only.
	GlobalSlots = "global"
)

// GlobalSubjectID is the only subject of GlobalSlots.
const GlobalSubjectID int64 = 1

// RateLimits cap one subject, an API key or a user (0 = unlimited): requests
// and tokens per minute and requests in flight, all counted across the nodes.
type RateLimits struct {
	RPM         int   `json:"rpm_limit"`
	TPM         int64 `json:"tpm_limit"`
	Concurrency int   `json:"max_concurrency"`
}

// KeyLimits are the RateLimits the owner of an API key set on it.
type KeyLimits = RateLimits

// LiveLimits is the current use of a subject's RateLimits: requests and
// tokens of the last minute and requests in flight, across the nodes.
type LiveLimits struct {
	RPM         int64 `json:"rpm"`
	TPM         int64 `json:"tpm"`
	Concurrency int   `json:"concurrency"`
}

// Upper bounds of RateLimits: far above any real use, they only keep the
// numbers sane.
const (
	MaxRPMLimit         = 1_000_000
	MaxTPMLimit         = 1_000_000_000_000
	MaxConcurrencyLimit = 100_000
)

// Check returns the field errors of the caps out of bounds.
func (l RateLimits) Check(ctx context.Context) []FieldError {
	var bad []FieldError
	for _, c := range []struct {
		field  string
		v, max int64
	}{{"rpm_limit", int64(l.RPM), MaxRPMLimit}, {"tpm_limit", l.TPM, MaxTPMLimit}, {"max_concurrency", int64(l.Concurrency), MaxConcurrencyLimit}} {
		if c.v < 0 || c.v > c.max {
			n := strconv.FormatInt(c.max, 10)
			bad = append(bad, FieldError{Field: c.field, Code: "invalid",
				Message: Text(ctx, "must be between 0 (unlimited) and "+n, "须在 0（不限）到 "+n+" 之间")})
		}
	}
	return bad
}

// RateTarget is one subject a request is counted for: ID in Scope under its
// RPM and TPM caps.
type RateTarget struct {
	Scope string
	ID    int64
	RateLimits
}

// RateHold is one admitted request in the rate windows: what it reserved in
// each set of counters, until Settle replaces that by what the request really
// used. At is the Redis time it was admitted at: the reservations sit in the
// window's segment of that time (CONTRACTS §68.3). A hold never settled
// returns by itself when that segment leaves the window.
type RateHold struct {
	Subject int64
	At      time.Time
	Items   []RateHoldItem
}

// RateHoldItem is what a hold reserved in the counters Sub ("" = the
// subject's own) of ID in Scope, whose sessions are counted over SPMWindow
// seconds. Scope "" is the scope of the windows, ID 0 the hold's Subject.
type RateHoldItem struct {
	Scope     string
	ID        int64
	Sub       string
	SPMWindow int
	Tokens    int64
}

// RateWindows counts requests and tokens over the last 60 seconds, shared by
// every node. ReserveTargets counts one request for every target and reserves
// tokens where a TPM cap applies until Settle, or counts nothing when one of
// them is at a cap and returns the time until all of them would pass. Usage
// reads the windows of ids in the scope these windows are of.
type RateWindows interface {
	Admitter
	ReserveTargets(ctx context.Context, targets []RateTarget, tokens int64) (hold RateHold, ok bool, retry time.Duration, err error)
	Settle(ctx context.Context, hold RateHold, actual int64)
	Usage(ctx context.Context, ids []int64) (map[int64]RateUsage, error)
}
