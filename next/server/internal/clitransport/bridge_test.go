package clitransport

import (
	"context"
	"net/http"
	"net/http/httptrace"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

func TestChildEnvironmentStripsCoreSecretsAndPreservesAllowlist(t *testing.T) {
	hostEnv := []string{
		"PATH=/usr/bin",
		"SystemRoot=C:\\Windows",
		"SUB2API_MASTER_KEY=super-secret-master-key",
		"DATABASE_URL=postgres://secret",
		"REDIS_URL=redis://secret",
		"CODEX_CA_CERTIFICATE=/etc/ssl/custom.pem",
		"SUB2API_CODEX_BRIDGE_TOKEN=stale-token",
	}
	got := childEnvironment(hostEnv, []string{"CODEX_CA_CERTIFICATE"}, "SUB2API_CODEX_BRIDGE_TOKEN", "fresh-token")
	joined := strings.Join(got, "\n")
	require.Contains(t, joined, "PATH=/usr/bin")
	require.Contains(t, joined, "SystemRoot=C:\\Windows")
	require.Contains(t, joined, "CODEX_CA_CERTIFICATE=/etc/ssl/custom.pem")
	require.Contains(t, joined, "SUB2API_CODEX_BRIDGE_TOKEN=fresh-token")
	require.NotContains(t, joined, "SUB2API_MASTER_KEY")
	require.NotContains(t, joined, "DATABASE_URL")
	require.NotContains(t, joined, "REDIS_URL")
	require.NotContains(t, joined, "stale-token")
}

func TestEphemeralAndAccountCookieScopes(t *testing.T) {
	mgr := New(Config{PluginKey: "codex"})
	defer mgr.Close()

	rtZeroA := mgr.RoundTripper(nil).(*RoundTripper)
	rtZeroB := mgr.RoundTripper(nil).(*RoundTripper)
	require.True(t, rtZeroA.Ephemeral())
	require.True(t, rtZeroB.Ephemeral())
	require.True(t, strings.HasPrefix(rtZeroA.CookieScope(), "ephemeral:"))
	require.NotEqual(t, rtZeroA.CookieScope(), rtZeroB.CookieScope())

	rtAcct := mgr.RoundTripperForAccount(&core.ProxyRef{
		ID:           9,
		AllowPrivate: true,
		ProxySpec:    core.ProxySpec{Protocol: "socks5h", Host: "::1", Port: 1080},
	}, 42).(*RoundTripper)
	require.False(t, rtAcct.Ephemeral())
	require.Equal(t, "account:42", rtAcct.CookieScope())
	require.Equal(t, "socks5h://[::1]:1080", rtAcct.proxyURL)
	require.True(t, rtAcct.allowPrivateProxy)
}

func TestDetachTraceContextDropsHTTPTraceAndPropagatesCancel(t *testing.T) {
	wroteCalled := false
	traced := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) { wroteCalled = true },
	})
	parent, cancelParent := context.WithCancel(traced)
	detached, cleanup := detachTraceContext(parent)
	defer cleanup()

	require.Nil(t, httptrace.ContextClientTrace(detached))
	notifyWroteRequest(detached, nil)
	require.False(t, wroteCalled)

	cancelParent()
	<-detached.Done()
	require.Error(t, detached.Err())
}

func TestRegistryDispatchesByPluginKey(t *testing.T) {
	codexMgr := New(Config{PluginKey: "codex", EnableWebSocket: true})
	httpOnlyMgr := New(Config{PluginKey: "http_only_cli"})
	reg := NewRegistry(codexMgr, httpOnlyMgr)
	defer reg.Close()

	base := &http.Client{}
	require.Same(t, base, reg.WrapEgress("openai", core.Egress{Client: base}).Client)
	require.NotSame(t, base, reg.WrapEgress("codex", core.Egress{Client: base}).Client)
	require.NotSame(t, base, reg.WrapEgress("http_only_cli", core.Egress{Client: base}).Client)

	_, _, handled, err := reg.DialWebSocket(context.Background(), "http_only_cli", "wss://example.com", nil, core.Egress{})
	require.NoError(t, err)
	require.False(t, handled)
}
