package store

import (
	"context"
	"strings"
)

// GetOverviewStats aggregates account status, verification_required, and banned counters.
func (s *Store) GetOverviewStats(ctx context.Context) (*OverviewStats, error) {
	peers, err := s.ListAccountPeers(ctx)
	if err != nil {
		return nil, err
	}
	stats := &OverviewStats{
		TotalAccounts: int64(len(peers)),
	}
	for _, p := range peers {
		switch p.Status {
		case StatusActive:
			stats.ActiveAccounts++
		case StatusRateLimited:
			stats.RateLimitedAccounts++
		case StatusAuthExpired:
			stats.AuthExpiredAccounts++
		case StatusError:
			stats.ErrorAccounts++
		}
		if strings.TrimSpace(p.BanCode) != "" {
			stats.BannedAccounts++
		} else if strings.TrimSpace(p.VerifyURL) != "" || strings.HasPrefix(p.StatusReason, "verification_required") {
			stats.VerificationRequired++
		}
	}
	return stats, nil
}
