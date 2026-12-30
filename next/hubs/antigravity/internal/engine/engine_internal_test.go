package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
)

func TestPersistedSettingsOnStart(t *testing.T) {
	newEngine := func() *Engine {
		pool := acp.NewPool(acp.PoolConfig{StateDir: t.TempDir()})
		t.Cleanup(func() { _ = pool.Close(context.Background()) })
		return &Engine{settings: DefaultSettings("/opt/agy"), acpPool: pool}
	}

	e := newEngine()
	if err := e.LoadPersistedSettings([]byte(`{"agy_bin":"/old/agy","require_proxy":true,"upstream_base_url":"https://cloudcode-pa.googleapis.com","upstream_engine":"utls","gzip_request_min_bytes":-5}`)); err != nil {
		t.Fatal(err)
	}
	if s := e.Settings(); s.AgyBin != "/opt/agy" || !s.RequireProxy {
		t.Fatalf("settings = %+v", s)
	}
	e = newEngine()
	if err := e.LoadPersistedSettings(nil); err != nil || e.Settings().RequireProxy || e.Settings().AgyBin != "/opt/agy" {
		t.Fatalf("without a document: %v, %+v", err, e.Settings())
	}
	for _, bad := range []string{`{"require_proxy":`, `[]`, `{"session_recycle_turns":1}`} {
		if err := newEngine().LoadPersistedSettings([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	for raw, ok := range map[string]bool{`{"agy_bin":""}`: true, `{"agy_bin":"/opt/agy"}`: true, `{"agy_bin":"/bin/sh"}`: false} {
		if err := newEngine().UpdateSettings([]byte(raw)); (err == nil) != ok {
			t.Errorf("UpdateSettings(%s) = %v", raw, err)
		}
	}
}

func TestAbandonedCall(t *testing.T) {
	live := context.Background()
	canceled, cancel := context.WithCancel(live)
	cancel()
	expired, cancelExpired := context.WithDeadline(live, time.Now().Add(-time.Second))
	defer cancelExpired()
	for name, tc := range map[string]struct {
		ctx  context.Context
		err  error
		want int
	}{
		"client gone":          {canceled, context.Canceled, 499},
		"write failed":         {live, fmt.Errorf("stream: %w", &clientWriteError{err: errors.New("broken pipe")}), 499},
		"out of time":          {expired, context.DeadlineExceeded, http.StatusGatewayTimeout},
		"upstream's own fault": {live, context.DeadlineExceeded, 0},
	} {
		got := 0
		if he := abandonedCall(tc.ctx, tc.err); he != nil {
			got = he.HTTPStatus
		}
		if got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}
