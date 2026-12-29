package store

import (
	"cmp"
	"context"
	"fmt"
)

// GetOverviewStats aggregates account and API key metrics for the dashboard.
func (s *Store) GetOverviewStats(ctx context.Context) (*OverviewStats, error) {
	base, err := s.GetAccountStats(ctx)
	if err != nil {
		return nil, err
	}
	var plans []struct {
		PlanType     string
		Count        int64
		ResetCredits int64
	}
	err = s.db.WithContext(ctx).
		Model(&GPTAccount{}).
		Select("plan_type, COUNT(*) AS count, COALESCE(SUM(reset_credits_available), 0) AS reset_credits").
		Group("plan_type").
		Scan(&plans).Error
	if err != nil {
		return nil, fmt.Errorf("store: aggregate account plans: %w", err)
	}
	stats := &OverviewStats{
		TotalAccounts:       base.TotalAccounts,
		ActiveAccounts:      base.ByStatus[StatusActive],
		RateLimitedAccounts: base.ByStatus[StatusRateLimited],
		AuthExpiredAccounts: base.ByStatus[StatusAuthExpired],
		ErrorAccounts:       base.ByStatus[StatusError],
		ByStatus:            base.ByStatus,
		ByPlanType:          make(map[string]int64, len(plans)),
		TotalRequests:       base.TotalRequests,
		AdminAPIKeys:        base.AdminAPIKeys,
	}
	for _, p := range plans {
		stats.ByPlanType[cmp.Or(p.PlanType, "unknown")] += p.Count
		stats.TotalResetCredits += p.ResetCredits
	}
	return stats, nil
}
