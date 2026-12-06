package grpcruntime

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/registry"
)

type fakePluginInitClient struct {
	pluginv1.PluginServiceClient
	resp *pluginv1.InitHostResponse
	err  error
}

func (f *fakePluginInitClient) InitHost(context.Context, *pluginv1.InitHostRequest, ...grpc.CallOption) (*pluginv1.InitHostResponse, error) {
	return f.resp, f.err
}

type fakeUpstreamRegistry struct {
	mu         sync.Mutex
	required   map[string]bool
	registered int
	last       *fakeTransportHandle
}

func (f *fakeUpstreamRegistry) SetRequired(pluginKey string, required bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.required == nil {
		f.required = make(map[string]bool)
	}
	if required {
		f.required[pluginKey] = true
	} else {
		delete(f.required, pluginKey)
	}
}

func (f *fakeUpstreamRegistry) RegisterUpstreamTransport(_ string, _ *pluginv1.UpstreamTransport) (core.UpstreamTransportHandle, error) {
	f.mu.Lock()
	f.registered++
	f.last = &fakeTransportHandle{}
	f.mu.Unlock()
	return f.last, nil
}

// fakeTransportHandle records the websocket bit the runtime sets.
type fakeTransportHandle struct {
	sets []bool
}

func (h *fakeTransportHandle) SetWebSocket(on bool) { h.sets = append(h.sets, on) }
func (h *fakeTransportHandle) Unregister()          {}

func (f *fakeUpstreamRegistry) UpstreamWebSocket(string) bool { return true }

type fakeNodeInfo struct{}

func (fakeNodeInfo) NodeID() string { return "n1" }
func (fakeNodeInfo) BootID() string { return "b1" }

func TestRequiresDirectBridgeAndFailClosedHandshake(t *testing.T) {
	if requiresDirectBridge(nil) {
		t.Fatal("nil manifest should not require direct bridge")
	}
	if requiresDirectBridge(&manifest.Manifest{
		Key:             "plain",
		HostPermissions: []manifest.HostPermission{{ID: "net"}},
		AccountTypes:    []manifest.AccountType{{ID: "apikey"}},
	}) {
		t.Fatal("ordinary net plugin should not require direct bridge")
	}
	bridgeManifest := &manifest.Manifest{
		Key: "codex",
		HostPermissions: []manifest.HostPermission{
			{ID: "exec"},
			{ID: "net.direct"},
		},
		AccountTypes: []manifest.AccountType{{ID: "oauth"}},
	}
	if !requiresDirectBridge(bridgeManifest) {
		t.Fatal("expected exec + net.direct manifest to require direct bridge")
	}

	reg := &fakeUpstreamRegistry{}
	rt := &Runtime{
		o: Options{
			Node:               fakeNodeInfo{},
			UpstreamTransports: reg,
			HostVersion:        "0.1.0",
		},
		log: slog.Default(),
	}
	pkg := &registry.Package{Key: "codex", Version: "1.0.0", Manifest: bridgeManifest}

	// newInstance must mark SetRequired(key, true) BEFORE starting any process.
	inst := newInstance(rt, pkg, "/bin/fake", "sum", &settings{
		grants: registry.Grants{
			"exec":       []byte(`{}`),
			"net.direct": []byte(`{}`),
		},
	})
	if !reg.required["codex"] {
		t.Fatal("expected SetRequired(codex, true) before starting process")
	}

	// 1. Missing upstream_transport in InitHostResponse -> refuses to start!
	pMissingUT := &proc{
		plugin: &fakePluginInitClient{resp: &pluginv1.InitHostResponse{Ready: true}},
	}
	err := inst.serveHostBroker(context.Background(), pMissingUT)
	if err == nil || !strings.Contains(err.Error(), "nil upstream_transport") {
		t.Fatalf("expected error on missing upstream_transport, got %v", err)
	}

	// 2. Missing net.direct grant -> refuses to start!
	inst.settings.Store(&settings{grants: registry.Grants{"exec": []byte(`{}`)}})
	pMissingGrant := &proc{
		plugin: &fakePluginInitClient{resp: &pluginv1.InitHostResponse{
			Ready:             true,
			UpstreamTransport: &pluginv1.UpstreamTransport{Network: "tcp", Address: "127.0.0.1:12345", Token: "tok"},
		}},
	}
	err = inst.serveHostBroker(context.Background(), pMissingGrant)
	if err == nil || !strings.Contains(err.Error(), "requires both exec and net.direct") {
		t.Fatalf("expected error on missing net.direct grant, got %v", err)
	}

	// 3. Both grants present + valid loopback TCP transport -> succeeds and registers!
	inst.settings.Store(&settings{grants: registry.Grants{"exec": []byte(`{}`), "net.direct": []byte(`{}`)}})
	pValid := &proc{
		plugin: &fakePluginInitClient{resp: &pluginv1.InitHostResponse{
			Ready:             true,
			UpstreamTransport: &pluginv1.UpstreamTransport{Network: "tcp", Address: "127.0.0.1:12345", Token: "tok"},
		}},
	}
	if err := inst.serveHostBroker(context.Background(), pValid); err != nil {
		t.Fatalf("expected valid direct bridge InitHost to succeed, got %v", err)
	}
	if reg.registered != 1 {
		t.Fatalf("expected 1 registered transport, got %d", reg.registered)
	}

	// Stopping the sole instance keeps SetRequired(codex, true) so it remains fail-closed while stopped/restarting.
	inst.Stop()
	if !reg.required["codex"] {
		t.Fatal("expected SetRequired(codex, true) to stay set when no non-bridge replacement is running")
	}
}

// fakeConfigureClient answers Configure with resp.
type fakeConfigureClient struct {
	fakePluginInitClient
	resp *pluginv1.ConfigureResponse
}

func (f *fakeConfigureClient) Configure(context.Context, *pluginv1.ConfigureRequest, ...grpc.CallOption) (*pluginv1.ConfigureResponse, error) {
	return f.resp, nil
}

// Every accepted Configure sets the bridge's websocket bit: its
// upstream_websocket when set, else InitHost's; a rejected one leaves it
// (CONTRACTS §157.1).
func TestConfigureRefreshesTheTransportWebSocket(t *testing.T) {
	reg := &fakeUpstreamRegistry{}
	rt := &Runtime{o: Options{UpstreamTransports: reg, Node: fakeNodeInfo{}}, log: slog.Default()}
	pkg := &registry.Package{Key: "codex", Version: "1.0.0", Manifest: &manifest.Manifest{Key: "codex"}}
	st := &settings{grants: registry.Grants{"exec": []byte(`{}`), "net.direct": []byte(`{}`)}}
	inst := newInstance(rt, pkg, "/bin/fake", "sum", st)
	client := &fakeConfigureClient{fakePluginInitClient: fakePluginInitClient{resp: &pluginv1.InitHostResponse{Ready: true,
		UpstreamTransport: &pluginv1.UpstreamTransport{Network: "tcp", Address: "127.0.0.1:12345", Token: "tok", Websocket: true}}}}
	p := &proc{plugin: client}
	if err := inst.serveHostBroker(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	off, on := false, true
	for _, resp := range []*pluginv1.ConfigureResponse{
		{UpstreamWebsocket: &off},
		{UpstreamWebsocket: &on},
		{UpstreamWebsocket: &off},
		{}, // unset: back to InitHost's true
		{Errors: []*pluginv1.FieldError{{Field: "x", Message: "bad"}}, UpstreamWebsocket: &off},
	} {
		client.resp = resp
		_ = inst.configure(context.Background(), p, st)
	}
	if got, want := reg.last.sets, []bool{false, true, false, true}; !slices.Equal(got, want) {
		t.Fatalf("websocket bits set %v, want %v", got, want)
	}
	// A process without a bridge has nothing to switch.
	(&proc{}).applyUpstreamWebSocket(&pluginv1.ConfigureResponse{UpstreamWebsocket: &on})
}
