package account

import (
	"context"
	"strconv"
)

// KVResetCountNamespace stores per-account cached reset-credit counts.
const KVResetCountNamespace = "reset_count"

// ResetCount holds one account's cached available reset count and Unix-second timestamp.
type ResetCount struct {
	AvailableCount int   `json:"available_count"`
	UpdatedAt      int64 `json:"updated_at"`
}

func accountKey(id int64) string {
	return strconv.FormatInt(id, 10)
}

// StoreResetCount caches account id's available reset-credit count.
func (s *Service) StoreResetCount(ctx context.Context, id int64, n int) {
	s.resets.Store(ctx, id, ResetCount{AvailableCount: n, UpdatedAt: s.now().Unix()})
	if n > 0 {
		s.clearNoCreditAutoResetState(ctx, id)
	}
}

// DeleteResetCount evicts account id's cached reset-credit count after a consume attempt.
func (s *Service) DeleteResetCount(ctx context.Context, id int64) {
	s.resets.Delete(ctx, id)
}

// LoadResetCounts reads cached reset counts for ids in a single batch KV call.
func (s *Service) LoadResetCounts(ctx context.Context, ids []int64) (map[string]ResetCount, error) {
	return s.resets.LoadMany(ctx, ids)
}
