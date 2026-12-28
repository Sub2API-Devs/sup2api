package grpcruntime

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/registry"
)

// SendPluginAccountRequest makes fakeAccounts a core.PluginAccountRequester.
// The host rule is the account module's, which reads the account
// (account.TestSendPluginAccountRequestHosts); the fake records the
// manifest it is decided on.
func (f *fakeAccounts) SendPluginAccountRequest(_ context.Context, key string, m *manifest.Manifest, in *pluginv1.SendAccountRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
	f.calls = append(f.calls, "request:"+key)
	f.manifest = m
	for _, a := range f.rows[key] {
		if a.ID == in.GetAccountId() {
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte("ok")}, nil
		}
	}
	return nil, core.ErrNotFound.WithMessage("account not found")
}

// A plugin holding no grant sends for its own accounts (CONTRACTS §124).
func TestHostSendAccountRequestNeedsNoGrant(t *testing.T) {
	h, acc := accountsEnv(t, registry.Grants{})
	if out, err := h.SendAccountRequest(t.Context(), &pluginv1.SendAccountRequestRequest{AccountId: 1, Url: "https://chatgpt.com/reset"}); err != nil ||
		out.GetStatus() != 200 || len(acc.calls) != 1 {
		t.Fatalf("send: %v %v, calls %v", out, err, acc.calls)
	}
}

// Only an account and an http(s) URL with a host are required: the body,
// the URL and the method are not bounded.
func TestHostSendAccountRequestArguments(t *testing.T) {
	h, acc := accountsEnv(t, registry.Grants{})
	for name, in := range map[string]*pluginv1.SendAccountRequestRequest{
		"no account": {Url: "https://chatgpt.com/reset"},
		"no url":     {AccountId: 1},
		"bad url":    {AccountId: 1, Url: "https://chatgpt.com/%zz"},
	} {
		if _, err := h.SendAccountRequest(t.Context(), in); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for _, u := range []string{"ftp://chatgpt.com/x", "chatgpt.com/x", "https:///x"} {
		if _, err := h.SendAccountRequest(t.Context(), &pluginv1.SendAccountRequestRequest{AccountId: 1, Url: u}); status.Code(err) != codes.PermissionDenied {
			t.Fatalf("%s: %v", u, err)
		}
	}
	if len(acc.calls) != 0 {
		t.Fatalf("invalid requests reached accounts: %v", acc.calls)
	}
	in := &pluginv1.SendAccountRequestRequest{AccountId: 1, Url: "https://chatgpt.com/" + strings.Repeat("a", 64<<10),
		Method: strings.Repeat("P", 64), Body: make([]byte, 1<<20)}
	if _, err := h.SendAccountRequest(t.Context(), in); err != nil {
		t.Fatalf("large request: %v", err)
	}
	if acc.manifest != h.i.pkg.Manifest {
		t.Fatal("the account module did not get the plugin's manifest to decide the host on")
	}
}

func TestHostSendAccountRequestOwnAccountsOnly(t *testing.T) {
	h, acc := accountsEnv(t, registry.Grants{})
	if _, err := h.SendAccountRequest(t.Context(), &pluginv1.SendAccountRequestRequest{AccountId: 9, Url: "https://chatgpt.com/x"}); status.Code(err) != codes.NotFound {
		t.Fatalf("another plugin's account: %v", err)
	}
	if acc.calls[0] != "request:volc" {
		t.Fatalf("called as %v", acc.calls)
	}
	h.i.rt.o.Accounts = nil
	if _, err := h.SendAccountRequest(t.Context(), &pluginv1.SendAccountRequestRequest{AccountId: 1, Url: "https://chatgpt.com/x"}); status.Code(err) != codes.Unavailable {
		t.Fatalf("no account module: %v", err)
	}
}

// RefreshPluginAccountQuota makes fakeAccounts a core.PluginQuotaRefresher;
// the account module decides the ownership (account.TestRefreshPluginAccountQuota).
func (f *fakeAccounts) RefreshPluginAccountQuota(_ context.Context, key string, id int64) (string, error) {
	f.calls = append(f.calls, "quota:"+key)
	for _, a := range f.rows[key] {
		if a.ID == id {
			return "transient: usage endpoint status 503", nil
		}
	}
	return "", core.ErrNotFound.WithMessage("account not found")
}

// RefreshAccountQuota (CONTRACTS §159) needs no grant, is asked as the
// calling plugin and hands back the snapshot's error as data.
func TestHostRefreshAccountQuota(t *testing.T) {
	h, acc := accountsEnv(t, registry.Grants{})
	out, err := h.RefreshAccountQuota(t.Context(), &pluginv1.RefreshAccountQuotaRequest{AccountId: 1})
	if err != nil || out.GetError() != "transient: usage endpoint status 503" || len(acc.calls) != 1 || acc.calls[0] != "quota:volc" {
		t.Fatalf("refresh: %v %v, calls %v", out, err, acc.calls)
	}
	if _, err := h.RefreshAccountQuota(t.Context(), &pluginv1.RefreshAccountQuotaRequest{AccountId: 9}); status.Code(err) != codes.NotFound {
		t.Fatalf("another plugin's account: %v", err)
	}
	if _, err := h.RefreshAccountQuota(t.Context(), &pluginv1.RefreshAccountQuotaRequest{}); status.Code(err) != codes.InvalidArgument || len(acc.calls) != 2 {
		t.Fatalf("no account: %v, calls %v", err, acc.calls)
	}
	h.i.rt.o.Accounts = nil
	if _, err := h.RefreshAccountQuota(t.Context(), &pluginv1.RefreshAccountQuotaRequest{AccountId: 1}); status.Code(err) != codes.Unavailable {
		t.Fatalf("no account module: %v", err)
	}
}

func (f *fakeAccounts) SendPluginRequest(_ context.Context, key string, m *manifest.Manifest, configJSON string, in *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
	f.calls = append(f.calls, "plugin_req:"+key+":"+configJSON+":"+in.GetUrl())
	f.manifest = m
	return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte("ok")}, nil
}

type configureCallbackClient struct {
	pluginv1.PluginServiceClient
	onConfigure func(context.Context, *pluginv1.ConfigureRequest) (*pluginv1.ConfigureResponse, error)
}

func (c configureCallbackClient) Configure(ctx context.Context, in *pluginv1.ConfigureRequest, _ ...grpc.CallOption) (*pluginv1.ConfigureResponse, error) {
	return c.onConfigure(ctx, in)
}

func TestHostSendPluginRequestAndConfigureVisibility(t *testing.T) {
	h, acc := accountsEnv(t, registry.Grants{})
	for name, u := range map[string]string{
		"empty":   "",
		"bad url": "https://hub.example.com/%zz",
	} {
		if _, err := h.SendPluginRequest(t.Context(), &pluginv1.SendPluginRequestRequest{Url: u}); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for _, u := range []string{"ftp://hub.example.com/x", "hub.example.com/x", "https:///x"} {
		if _, err := h.SendPluginRequest(t.Context(), &pluginv1.SendPluginRequestRequest{Url: u}); status.Code(err) != codes.PermissionDenied {
			t.Fatalf("%s: %v", u, err)
		}
	}
	if len(acc.calls) != 0 {
		t.Fatalf("invalid requests reached accounts: %v", acc.calls)
	}

	// During Instance.configure (even before settings are stored or published in Registry),
	// HostService.SendPluginRequest sees the newly applied configJSON immediately.
	const newCfg = `{"hub_base_url":"https://hub.example.com:18900"}`
	p := &proc{
		plugin: configureCallbackClient{
			onConfigure: func(ctx context.Context, in *pluginv1.ConfigureRequest) (*pluginv1.ConfigureResponse, error) {
				if in.GetConfigJson() != newCfg {
					t.Fatalf("Configure got %q, want %q", in.GetConfigJson(), newCfg)
				}
				_, err := h.SendPluginRequest(ctx, &pluginv1.SendPluginRequestRequest{
					Method: "PUT",
					Url:    "https://hub.example.com:18900/api/v1/settings",
				})
				return &pluginv1.ConfigureResponse{}, err
			},
		},
	}
	if err := h.i.configure(t.Context(), p, &settings{configJSON: newCfg}); err != nil {
		t.Fatalf("configure calling SendPluginRequest: %v", err)
	}
	wantCall := "plugin_req:volc:" + newCfg + ":https://hub.example.com:18900/api/v1/settings"
	if len(acc.calls) != 1 || acc.calls[0] != wantCall || acc.manifest != h.i.pkg.Manifest {
		t.Fatalf("calls = %v, want [%s]", acc.calls, wantCall)
	}

	h.i.rt.o.Accounts = nil
	if _, err := h.SendPluginRequest(t.Context(), &pluginv1.SendPluginRequestRequest{Url: "https://hub.example.com:18900/x"}); status.Code(err) != codes.Unavailable {
		t.Fatalf("no account module: %v", err)
	}
}
