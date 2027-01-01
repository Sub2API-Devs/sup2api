package iam

import (
	"context"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/ratelimit"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/x"
)

// The caps of a user over all of its API keys together (CONTRACTS §60.5).

// limits are the caps in sets, 0 for those it keeps.
func (in UpdateUserInput) limits() core.RateLimits {
	return core.RateLimits{RPM: x.Deref(in.RPMLimit), TPM: x.Deref(in.TPMLimit), Concurrency: x.Deref(in.MaxConcurrency)}
}

// setLimits adds the caps in sets to m, by their column names, which are also
// their names in the audit log.
func (in UpdateUserInput) setLimits(m map[string]any) {
	store.SetIf(m, "rpm_limit", in.RPMLimit)
	store.SetIf(m, "tpm_limit", in.TPMLimit)
	store.SetIf(m, "max_concurrency", in.MaxConcurrency)
}

// auditLimits adds the caps a user was created with to detail, those not 0.
func auditLimits(detail map[string]any, l core.RateLimits) {
	if l.RPM != 0 {
		detail["rpm_limit"] = l.RPM
	}
	if l.TPM != 0 {
		detail["tpm_limit"] = l.TPM
	}
	if l.Concurrency != 0 {
		detail["max_concurrency"] = l.Concurrency
	}
}

// fillLive sets the users' current use of their caps; without the counters
// they are still returned, only without it.
func (s *Service) fillLive(ctx context.Context, users ...*User) {
	ids := make([]int64, len(users))
	for i, u := range users {
		ids[i] = u.ID
	}
	live := ratelimit.ReadLive(ctx, s.slots, s.userWindows, core.UserSlots, ids)
	for _, u := range users {
		u.Live = live[u.ID]
	}
}
