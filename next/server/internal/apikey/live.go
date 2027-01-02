package apikey

import (
	"context"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/ratelimit"
)

// fill adds the keys' platforms and, when the service counts them, their use.
func (s *Service) fill(ctx context.Context, keys []*APIKey) error {
	if err := s.fillPlatforms(ctx, keys); err != nil {
		return err
	}
	s.fillLive(ctx, keys)
	return nil
}

// fillLive is best effort: without the counters the keys are still listed,
// only without Live.
func (s *Service) fillLive(ctx context.Context, keys []*APIKey) {
	ids := make([]int64, len(keys))
	for i, k := range keys {
		ids[i] = k.ID
	}
	live := ratelimit.ReadLive(ctx, s.Slots, s.Windows, core.KeySlots, ids)
	for _, k := range keys {
		k.Live = live[k.ID]
	}
}
