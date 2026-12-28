package grpcruntime

import (
	"context"
	"fmt"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// FetchWithProxyTicket makes fakeAccounts a core.ProxyTicketFetcher: it
// records the plugin, the user of the call's context and the ticket.
func (f *fakeAccounts) FetchWithProxyTicket(ctx context.Context, key string, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
	uid, _ := core.UserID(ctx)
	f.calls = append(f.calls, fmt.Sprintf("ticket:%s:%d:%s", key, uid, in.GetProxyTicket()))
	return &pluginv1.ExecutionHTTPResponse{Status: 200}, nil
}

// FetchDirectPluginRoute makes fakeAccounts a core.PluginRouteFetcher: it
// records direct route fetches admitted via ui.settings.upstreamFields.
func (f *fakeAccounts) FetchDirectPluginRoute(ctx context.Context, key string, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
	uid, _ := core.UserID(ctx)
	f.calls = append(f.calls, fmt.Sprintf("direct:%s:%d:%s", key, uid, in.GetUrl()))
	return &pluginv1.ExecutionHTTPResponse{Status: 200}, nil
}

// httpRPC plays the plugin's HTTPService.
type httpRPC struct {
	handle func(context.Context, *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error)
}

func (r httpRPC) HandleHTTP(ctx context.Context, in *pluginv1.HTTPRequest, _ ...grpc.CallOption) (*pluginv1.HTTPResponse, error) {
	return r.handle(ctx, in)
}

// A console route call of a user carries an execution token for the
// plugin's fetches (CONTRACTS §117): each must name a proxy ticket and an
// externalServices host, goes to the account module with the call's user,
// and the token is void once the call returns. A call without a user gets
// none; a fetch of an Execute call may not name a ticket.
func TestRouteCallFetch(t *testing.T) {
	h, acc := accountsEnv(t, nil)
	h.i.pkg.Manifest.ExternalServices = []string{"auth.example.com"}
	p := &proc{limits: limitsOf(h.i.launchSpec())}
	h.p = p
	h.i.proc.Store(p)
	ctx := core.WithUserID(context.Background(), 7)
	fetch := func(token, url, ticket string) error {
		_, err := h.ExecuteHTTP(ctx, &pluginv1.ExecutionHTTPRequest{ExecutionToken: token, Method: "POST", Url: url, ProxyTicket: ticket})
		return err
	}

	var token string
	got := map[string]codes.Code{}
	p.http = httpRPC{handle: func(ctx context.Context, in *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
		token = in.GetExecutionToken()
		got["ticket"] = status.Code(fetch(token, "https://auth.example.com/oauth/token", "T"))
		got["no ticket"] = status.Code(fetch(token, "https://auth.example.com/oauth/token", ""))
		got["other host"] = status.Code(fetch(token, "https://evil.example.net/x", "T"))
		_, err := h.RelayUpstream(ctx, &pluginv1.RelayUpstreamRequest{ExecutionToken: token, Request: &pluginv1.UpstreamRequest{Url: "https://auth.example.com/x"}})
		got["relay"] = status.Code(err)
		return &pluginv1.HTTPResponse{Status: 200}, nil
	}}
	if _, err := (httpAdapter{h.i}).HandleHTTP(ctx, &pluginv1.HTTPRequest{Caller: &pluginv1.Caller{UserId: 7}}); err != nil {
		t.Fatal(err)
	}
	want := map[string]codes.Code{"ticket": codes.OK, "no ticket": codes.PermissionDenied, "other host": codes.PermissionDenied, "relay": codes.PermissionDenied}
	if len(token) != 64 || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("token %q, fetches %v, want %v", token, got, want)
	}
	if fmt.Sprint(acc.calls) != "[ticket:volc:7:T]" {
		t.Fatalf("account module calls: %v", acc.calls)
	}
	if err := fetch(token, "https://auth.example.com/oauth/token", "T"); status.Code(err) != codes.PermissionDenied || len(acc.calls) != 1 {
		t.Fatalf("fetch after the call returned: %v", err)
	}

	p.http = httpRPC{handle: func(_ context.Context, in *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
		token = in.GetExecutionToken()
		return &pluginv1.HTTPResponse{Status: 200}, nil
	}}
	if _, err := (httpAdapter{h.i}).HandleHTTP(context.Background(), &pluginv1.HTTPRequest{Caller: &pluginv1.Caller{}}); err != nil || token != "" {
		t.Fatalf("a call without a user: token %q, %v", token, err)
	}
}

func TestExecuteFetchRefusesProxyTicket(t *testing.T) {
	side := &pluginSide{}
	_, adapter := executionInstance(t, side)
	var code codes.Code
	side.execute = func(ctx context.Context, h *hostServer, in *pluginv1.ExecuteRequest) (*pluginv1.ExecuteResponse, error) {
		_, err := h.ExecuteHTTP(ctx, &pluginv1.ExecutionHTTPRequest{ExecutionToken: in.GetExecutionToken(), Url: "https://api.example.com/x", ProxyTicket: "T"})
		code = status.Code(err)
		return hostUsage, nil
	}
	if _, err := adapter.Execute(context.Background(), &pluginv1.ExecuteRequest{}, core.ExecutionClient{Fetch: ok200}); err != nil || code != codes.PermissionDenied {
		t.Fatalf("fetch with a ticket in Execute: %v, %v", code, err)
	}
}

func TestRouteCallDirectFetchToSettingsUpstreamFields(t *testing.T) {
	h, acc := accountsEnv(t, nil)
	h.i.pkg.Manifest.ExternalServices = []string{"auth.example.com"}
	h.i.pkg.Manifest.UI = &manifest.UI{
		Settings: &manifest.Form{
			Mode:           "native",
			Component:      "Settings",
			UpstreamFields: []string{"hub_base_url"},
		},
	}
	st := *h.i.settings.Load()
	st.configJSON = `{"hub_base_url":"https://hub.example.com:18900"}`
	h.i.settings.Store(&st)

	p := &proc{limits: limitsOf(h.i.launchSpec())}
	h.p = p
	h.i.proc.Store(p)
	ctx := core.WithUserID(context.Background(), 7)
	fetch := func(token, rawURL, ticket string) error {
		_, err := h.ExecuteHTTP(ctx, &pluginv1.ExecutionHTTPRequest{
			ExecutionToken: token,
			Method:         "GET",
			Url:            rawURL,
			ProxyTicket:    ticket,
		})
		return err
	}

	got := map[string]error{}
	p.http = httpRPC{handle: func(ctx context.Context, in *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
		tok := in.GetExecutionToken()
		got["hub direct"] = fetch(tok, "https://hub.example.com:18900/api/accounts", "")
		got["hub subdomain"] = fetch(tok, "https://sub.hub.example.com:18900/api/accounts", "")
		got["ext no ticket"] = fetch(tok, "https://auth.example.com/oauth/token", "")
		got["ext ticket"] = fetch(tok, "https://auth.example.com/oauth/token", "T")
		got["other host"] = fetch(tok, "https://evil.example.net/x", "")
		return &pluginv1.HTTPResponse{Status: 200}, nil
	}}
	if _, err := (httpAdapter{h.i}).HandleHTTP(ctx, &pluginv1.HTTPRequest{Caller: &pluginv1.Caller{UserId: 7}}); err != nil {
		t.Fatal(err)
	}
	if got["hub direct"] != nil {
		t.Fatalf("hub direct fetch failed: %v", got["hub direct"])
	}
	if got["ext ticket"] != nil {
		t.Fatalf("externalServices fetch with ticket failed: %v", got["ext ticket"])
	}
	if status.Code(got["ext no ticket"]) != codes.PermissionDenied ||
		status.Convert(got["ext no ticket"]).Message() != "a fetch carries a proxy ticket in a console route call, and only there" {
		t.Fatalf("externalServices without ticket = %v, want proxy-ticket refusal", got["ext no ticket"])
	}
	if status.Code(got["hub subdomain"]) != codes.PermissionDenied || status.Code(got["other host"]) != codes.PermissionDenied {
		t.Fatalf("unexpectedly allowed non-configured host: subdomain=%v other=%v", got["hub subdomain"], got["other host"])
	}
	wantCalls := "[direct:volc:7:https://hub.example.com:18900/api/accounts ticket:volc:7:T]"
	if fmt.Sprint(acc.calls) != wantCalls {
		t.Fatalf("account module calls = %v, want %s", acc.calls, wantCalls)
	}

	// NetworkAccess still governs direct route fetches to settings upstream hosts.
	h.i.rt.o.NetworkAccess = blockedHosts{"hub.example.com"}
	var blockedErr error
	p.http = httpRPC{handle: func(ctx context.Context, in *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
		blockedErr = fetch(in.GetExecutionToken(), "https://hub.example.com:18900/api/accounts", "")
		return &pluginv1.HTTPResponse{Status: 200}, nil
	}}
	if _, err := (httpAdapter{h.i}).HandleHTTP(ctx, &pluginv1.HTTPRequest{Caller: &pluginv1.Caller{UserId: 7}}); err != nil {
		t.Fatal(err)
	}
	if status.Code(blockedErr) != codes.PermissionDenied || len(acc.calls) != 2 {
		t.Fatalf("blocked settings host fetch: err=%v calls=%v", blockedErr, acc.calls)
	}

	// Execute calls also admit fetches to ui.settings.upstreamFields hosts.
	side := &pluginSide{}
	inst, adapter := executionInstance(t, side)
	inst.pkg.Manifest.UI = &manifest.UI{
		Settings: &manifest.Form{Mode: "native", Component: "Settings", UpstreamFields: []string{"hub_base_url"}},
	}
	execSt := *inst.settings.Load()
	execSt.configJSON = `{"hub_base_url":"https://hub.example.com:18900"}`
	inst.settings.Store(&execSt)
	var execFetchErr error
	side.execute = func(ctx context.Context, h *hostServer, in *pluginv1.ExecuteRequest) (*pluginv1.ExecuteResponse, error) {
		_, execFetchErr = h.ExecuteHTTP(ctx, &pluginv1.ExecutionHTTPRequest{
			ExecutionToken: in.GetExecutionToken(),
			Url:            "https://hub.example.com:18900/v1/responses",
		})
		return hostUsage, nil
	}
	if _, err := adapter.Execute(context.Background(), &pluginv1.ExecuteRequest{}, core.ExecutionClient{Fetch: ok200}); err != nil || execFetchErr != nil {
		t.Fatalf("Execute fetch to settings host: err=%v fetchErr=%v", err, execFetchErr)
	}
}

func (f *fakeAccounts) ResolveProxyTicket(ctx context.Context, key string, ticket string) (*pluginv1.AccountProxy, error) {
	uid, _ := core.UserID(ctx)
	f.calls = append(f.calls, fmt.Sprintf("resolve:%s:%d:%s", key, uid, ticket))
	if ticket == "" {
		return nil, nil
	}
	return &pluginv1.AccountProxy{Id: 5, Protocol: "socks5", Host: "res.proxy.test", Port: 1080}, nil
}

func TestHostResolveProxyTicket(t *testing.T) {
	h, acc := accountsEnv(t, nil)
	p := &proc{limits: limitsOf(h.i.launchSpec())}
	h.p = p
	h.i.proc.Store(p)
	ctx := core.WithUserID(context.Background(), 11)

	// 1. Plugin WITHOUT ui.settings.upstreamFields is refused even in a console route call.
	var noSettingsErr error
	p.http = httpRPC{handle: func(ctx context.Context, in *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
		_, noSettingsErr = h.ResolveProxyTicket(ctx, &pluginv1.ResolveProxyTicketRequest{
			ExecutionToken: in.GetExecutionToken(),
			ProxyTicket:    "T",
		})
		return &pluginv1.HTTPResponse{Status: 200}, nil
	}}
	if _, err := (httpAdapter{h.i}).HandleHTTP(ctx, &pluginv1.HTTPRequest{Caller: &pluginv1.Caller{UserId: 11}}); err != nil {
		t.Fatal(err)
	}
	if status.Code(noSettingsErr) != codes.PermissionDenied || len(acc.calls) != 0 {
		t.Fatalf("without ui.settings.upstreamFields: err=%v calls=%v", noSettingsErr, acc.calls)
	}

	// 2. Plugin WITH ui.settings.upstreamFields resolves empty and non-empty tickets in HandleHTTP.
	h.i.pkg.Manifest.UI = &manifest.UI{
		Settings: &manifest.Form{Mode: "native", Component: "Settings", UpstreamFields: []string{"hub_base_url"}},
	}
	var (
		tok      string
		emptyOut *pluginv1.ResolveProxyTicketResponse
		proxyOut *pluginv1.ResolveProxyTicketResponse
		err1     error
		err2     error
	)
	p.http = httpRPC{handle: func(ctx context.Context, in *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
		tok = in.GetExecutionToken()
		emptyOut, err1 = h.ResolveProxyTicket(ctx, &pluginv1.ResolveProxyTicketRequest{ExecutionToken: tok})
		proxyOut, err2 = h.ResolveProxyTicket(ctx, &pluginv1.ResolveProxyTicketRequest{ExecutionToken: tok, ProxyTicket: "T"})
		return &pluginv1.HTTPResponse{Status: 200}, nil
	}}
	if _, err := (httpAdapter{h.i}).HandleHTTP(ctx, &pluginv1.HTTPRequest{Caller: &pluginv1.Caller{UserId: 11}}); err != nil {
		t.Fatal(err)
	}
	if err1 != nil || emptyOut.GetProxy() != nil || err2 != nil || proxyOut.GetProxy().GetId() != 5 {
		t.Fatalf("resolve in HandleHTTP: empty=(%v,%v) proxy=(%v,%v)", emptyOut, err1, proxyOut, err2)
	}
	if fmt.Sprint(acc.calls) != "[resolve:volc:11: resolve:volc:11:T]" {
		t.Fatalf("calls = %v", acc.calls)
	}

	// Expired token after HandleHTTP returned -> PermissionDenied.
	if _, err := h.ResolveProxyTicket(ctx, &pluginv1.ResolveProxyTicketRequest{ExecutionToken: tok, ProxyTicket: "T"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expired token: %v", err)
	}

	// 3. Execute call (sc.route == false) is refused even with ui.settings.upstreamFields.
	side := &pluginSide{}
	inst, adapter := executionInstance(t, side)
	inst.pkg.Manifest.UI = &manifest.UI{
		Settings: &manifest.Form{Mode: "native", Component: "Settings", UpstreamFields: []string{"hub_base_url"}},
	}
	var execErr error
	side.execute = func(ctx context.Context, h *hostServer, in *pluginv1.ExecuteRequest) (*pluginv1.ExecuteResponse, error) {
		_, execErr = h.ResolveProxyTicket(ctx, &pluginv1.ResolveProxyTicketRequest{
			ExecutionToken: in.GetExecutionToken(),
			ProxyTicket:    "T",
		})
		return hostUsage, nil
	}
	if _, err := adapter.Execute(context.Background(), &pluginv1.ExecuteRequest{}, core.ExecutionClient{}); err != nil || status.Code(execErr) != codes.PermissionDenied {
		t.Fatalf("Execute ResolveProxyTicket: err=%v execErr=%v", err, execErr)
	}
}
