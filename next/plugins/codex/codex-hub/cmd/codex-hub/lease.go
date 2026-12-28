package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/valkey"
)

func acquireSingletonLeaseIfEnabled(
	ctx context.Context,
	vk *valkey.Client,
	cfg *config.Config,
	log *slog.Logger,
	onLost ...func(error),
) (*valkey.SingletonLeaseGuard, error) {
	if vk == nil || (cfg != nil && cfg.IgnoreSingletonLease) {
		return nil, nil
	}
	host, _ := os.Hostname()
	instanceID := fmt.Sprintf("%s:%d:%s", cmp.Or(strings.TrimSpace(host), "codex-hub"), os.Getpid(), engine.NewUUIDv4())
	warnFn := func(warnErr error) {
		if log != nil && warnErr != nil {
			log.Warn("codex-hub singleton lease renewal warning", "error", warnErr.Error())
		}
	}
	lostFn := wrapLeaseLostCallback(log, onLost)
	return vk.StartSingletonLeaseGuard(ctx, instanceID, valkey.DefaultSingletonLeaseTTL, warnFn, lostFn)
}

func wrapLeaseLostCallback(log *slog.Logger, onLost []func(error)) func(error) {
	var downstream func(error)
	if len(onLost) > 0 {
		downstream = onLost[0]
	}
	return func(lostErr error) {
		if log != nil && lostErr != nil {
			log.Error("codex-hub lost singleton lease; self-fencing", "error", lostErr.Error())
		}
		if downstream != nil {
			downstream(lostErr)
		}
	}
}
