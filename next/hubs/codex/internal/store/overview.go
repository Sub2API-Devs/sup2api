package store

import (
	"cmp"
	"context"
	"fmt"
)

// GetOverviewStats aggregates account and API key metrics for the dashboard.
func (s *Store) GetOverviewStats(ctx context.Context) (*OverviewStats, error) {
	type statusAgg struct {
		Status       string
		Count        int64
		Requests     int64
		ResetCredits int64
	}
	var statusRows []statusAgg
	err := s.db.WithContext(ctx).
		Model(&GPTAccount{}).
		Select("status, COUNT(*) AS count, COALESCE(SUM(total_requests), 0) AS requests, COALESCE(SUM(reset_credits_available), 0) AS reset_credits").
		Group("status").
		Scan(&statusRows).Error
	if err != nil {
		return nil, fmt.Errorf("store: aggregate account status: %w", err)
	}

	type planAgg struct {
		PlanType string
		Count    int64
	}
	var planRows []planAgg
	err = s.db.WithContext(ctx).
		Model(&GPTAccount{}).
		Select("plan_type, COUNT(*) AS count").
		Group("plan_type").
		Scan(&planRows).Error
	if err != nil {
		return nil, fmt.Errorf("store: aggregate account plans: %w", err)
	}

	adminKeys, err := s.CountActiveAdminKeys(ctx)
	if err != nil {
		return nil, err
	}

	stats := &OverviewStats{
		ByStatus:     make(map[string]int64, len(statusRows)),
		ByPlanType:   make(map[string]int64, len(planRows)),
		AdminAPIKeys: adminKeys,
	}
	for _, r := range statusRows {
		stats.TotalAccounts += r.Count
		stats.TotalRequests += r.Requests
		stats.TotalResetCredits += r.ResetCredits
		stats.ByStatus[r.Status] = r.Count
		switch r.Status {
		case StatusActive:
			stats.ActiveAccounts += r.Count
		case StatusRateLimited:
			stats.RateLimitedAccounts += r.Count
		case StatusAuthExpired:
			stats.AuthExpiredAccounts += r.Count
		case StatusError:
			stats.ErrorAccounts += r.Count
		}
	}
	for _, p := range planRows {
		stats.ByPlanType[cmp.Or(p.PlanType, "unknown")] += p.Count
	}
	return stats, nil
}
