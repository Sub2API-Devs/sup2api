package ratelimit

import (
	"context"
	"log/slog"
	"sync"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// ReadLive returns the current use of each of ids, subjects of scope: windows
// (of that scope) and slots are read at the same time. It is best effort, for
// lists that show it beside what they list: nil when there is nothing to read
// it from or a read fails (logged).
func ReadLive(ctx context.Context, slots core.Slots, windows core.RateWindows, scope string, ids []int64) map[int64]*core.LiveLimits {
	if slots == nil || windows == nil || len(ids) == 0 {
		return nil
	}
	var usage map[int64]core.RateUsage
	var inFlight map[int64]int
	var usageErr, slotsErr error
	var reads sync.WaitGroup
	reads.Go(func() { usage, usageErr = windows.Usage(ctx, ids) })
	reads.Go(func() { inFlight, slotsErr = slots.InUseMany(ctx, scope, ids) })
	reads.Wait()
	if usageErr != nil || slotsErr != nil {
		slog.WarnContext(ctx, "ratelimit: read live use", "scope", scope, "windows_err", usageErr, "slots_err", slotsErr)
		return nil
	}
	live := make(map[int64]*core.LiveLimits, len(ids))
	for _, id := range ids {
		live[id] = &core.LiveLimits{RPM: usage[id].RPM, TPM: usage[id].TPM, Concurrency: inFlight[id]}
	}
	return live
}
