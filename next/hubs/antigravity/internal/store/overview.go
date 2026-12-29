package store

import (
	"context"
	"strings"
)

// GetOverviewStats aggregates mutually exclusive account status, verification_required, and banned counters.
func (s *Store) GetOverviewStats(ctx context.Context) (*OverviewStats, error) {
	peers, err := s.ListAccountPeers(ctx)
	if err != nil {
		return nil, err
	}
	stats := &OverviewStats{
		TotalAccounts: int64(len(peers)),
	}
	for _, p := range peers {
		switch {
		case strings.TrimSpace(p.BanCode) != "":
			stats.BannedAccounts++
		case strings.TrimSpace(p.VerifyURL) != "" || strings.HasPrefix(p.StatusReason, "verification_required"):
			stats.VerificationRequired++
		default:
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
		}
	}
	return stats, nil
}
