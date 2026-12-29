package valkey

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// AcquireSingletonLeaseIfEnabled takes the single-instance lease for this process and keeps it renewed. It returns
// a nil guard when ignore is set. onLost, if given, must stop the process: another instance may already be running.
func (c *Client) AcquireSingletonLeaseIfEnabled(
	ctx context.Context,
	ignore bool,
	log *slog.Logger,
	onLost ...func(error),
) (*SingletonLeaseGuard, error) {
	if c == nil || ignore {
		return nil, nil
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	host, _ := os.Hostname()
	instanceID := fmt.Sprintf("%s:%d:%s", cmp.Or(strings.TrimSpace(host), c.opts.ServiceName), os.Getpid(), hubcore.NewUUIDv4())
	warn := func(err error) {
		log.Warn(c.opts.ServiceName+" singleton lease renewal warning", "error", err.Error())
	}
	lost := func(err error) {
		log.Error(c.opts.ServiceName+" lost singleton lease; self-fencing", "error", err.Error())
		for _, fn := range onLost {
			if fn != nil {
				fn(err)
			}
		}
	}
	return c.StartSingletonLeaseGuard(ctx, instanceID, DefaultSingletonLeaseTTL, warn, lost)
}
