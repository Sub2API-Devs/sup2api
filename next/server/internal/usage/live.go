package usage

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/ratelimit"
)

// Live is GET /usage/live (CONTRACTS §66.6): the whole site's live
// concurrency, RPM and TPM; absent when the counters cannot be read.
type Live struct {
	Live *core.LiveLimits `json:"live,omitempty"`
}

// GET /usage/live (usage:all:read): what the console's top bar polls. It
// reads the counters alone, never PostgreSQL or the snapshot cache.
func (s *Service) allLive(c *gin.Context) {
	httpapi.NoStore(c)
	httpapi.OK(c, Live{Live: s.globalLive(c.Request.Context())})
}

// globalLive is the whole site's use of the last minute and now, nil when
// it cannot be read.
func (s *Service) globalLive(ctx context.Context) *core.LiveLimits {
	return s.readLive(ctx, s.GlobalWindows, core.GlobalSlots, core.GlobalSubjectID)
}

// readLive is the live use of the one subject id of scope, nil when it
// cannot be read.
func (s *Service) readLive(ctx context.Context, windows core.RateWindows, scope string, id int64) *core.LiveLimits {
	return ratelimit.ReadLive(ctx, s.Slots, windows, scope, []int64{id})[id]
}
