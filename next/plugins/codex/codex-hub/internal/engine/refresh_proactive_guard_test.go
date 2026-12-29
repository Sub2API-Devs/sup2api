package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/bridge"
)

func TestRejectedEarlyRefreshIsNotRepeatedUntilExpiry(t *testing.T) {
	ctx := context.Background()
	start := time.Unix(1_770_500_000, 0).UTC()
	var clock atomic.Int64
	clock.Store(start.Unix())
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			hits.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
		}
	}))
	defer srv.Close()

	mem := NewMemoryAccountBackend()
	put := func(creds AccountCredentials) {
		mem.Put(AccountRuntimeInfo{ID: 1, Status: "active", Credentials: creds})
	}
	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: srv.URL, ChatGPT: srv.URL},
		BridgeConfig:         bridge.Config{ForceDirect: true, AllowPrivate: true},
		Accounts:             mem,
		DisableProactiveLoop: true,
		Clock:                func() time.Time { return time.Unix(clock.Load(), 0).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(ctx)
	expect := func(step string, want int32) {
		t.Helper()
		if got := hits.Swap(0); got != want {
			t.Fatalf("%s: %d refresh requests, want %d", step, got, want)
		}
	}
	early := AccountCredentials{AccessToken: "at-1", RefreshToken: "rt-1", ExpiresAt: start.Add(time.Minute).Unix()}

	put(early)
	eng.RunProactiveRefreshPass(ctx)
	expect("first pass", 1)
	put(early) // a successful call brings the observed status back to active
	eng.RunProactiveRefreshPass(ctx)
	if creds, err := eng.EnsureValidToken(ctx, 1); err != nil || creds.AccessToken != "at-1" {
		t.Fatalf("EnsureValidToken = %+v, %v; want the unexpired token", creds, err)
	}
	expect("same refused token before expiry", 0)

	if _, err := eng.refreshAccountOn401(ctx, 1, "at-1"); !IsAuthRejected(err) {
		t.Fatalf("401 recovery err = %v, want auth rejected", err)
	}
	expect("401 recovery", 1)

	put(AccountCredentials{AccessToken: "at-1", RefreshToken: "rt-2", ExpiresAt: early.ExpiresAt})
	_, _ = eng.EnsureValidToken(ctx, 1)
	expect("another refresh token", 1)
	eng.OnAccountUpdated(ctx, 1)
	_, _ = eng.EnsureValidToken(ctx, 1)
	expect("after an account edit", 1)

	clock.Store(early.ExpiresAt)
	for range 2 {
		if _, err := eng.EnsureValidToken(ctx, 1); !IsAuthRejected(err) {
			t.Fatalf("expired token err = %v, want auth rejected", err)
		}
	}
	expect("expired token", 2)
}

func TestAccountWithoutAnyTokenIsRejectedLocally(t *testing.T) {
	ctx := context.Background()
	var upstream atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { upstream.Add(1) }))
	defer srv.Close()
	mem := NewMemoryAccountBackend()
	acc := AccountRuntimeInfo{ID: 1, Status: "active"}
	mem.Put(acc)
	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: srv.URL, ChatGPT: srv.URL},
		BridgeConfig:         bridge.Config{ForceDirect: true, AllowPrivate: true},
		Accounts:             mem,
		DisableProactiveLoop: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(ctx)
	if _, err := eng.EnsureValidToken(ctx, 1); !IsAuthRejected(err) {
		t.Fatalf("EnsureValidToken err = %v, want auth rejected", err)
	}
	if _, err := eng.prepareAccountForExecution(ctx, acc); !IsAuthRejected(err) {
		t.Fatalf("prepareAccountForExecution err = %v, want auth rejected", err)
	}
	if upstream.Load() != 0 {
		t.Fatalf("%d requests left without a credential", upstream.Load())
	}
}
