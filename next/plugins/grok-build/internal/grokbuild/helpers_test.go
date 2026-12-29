package grokbuild

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	testHubURL   = "https://hub.grok.test"
	testAdminKey = "gkh_adm_test_management_key"
	testAcctKey  = "gkh_ak_test_account_key"
	testAgentID  = "11111111-1111-4111-8111-111111111111"
	thinCreds    = `{"account_api_key":"gkh_ak_test_account_key","remote_account_id":12}`
	legacyCreds  = `{"access_token":"xai-access","refresh_token":"xai-refresh","id_token":"xai-id","expires_at":1800003600,"email":"dev@example.com","user_id":"u-1","agent_id":"11111111-1111-4111-8111-111111111111"}`
)

var testNow = time.Unix(1_800_000_000, 0)

func readManifest(t testing.TB) []byte {
	t.Helper()
	b, err := os.ReadFile("../../manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type hubReply struct {
	status int32
	body   string
	err    error
}

func ok(data string) hubReply {
	return hubReply{status: 200, body: `{"code":0,"message":"success","data":` + data + `}`}
}

func refused(status int32, code string) hubReply {
	return hubReply{status: status, body: `{"error":{"code":"` + code + `","message":"hub says ` + code + `"}}`}
}

// fakeHub answers the plugin's calls by "METHOD path". Several replies for one
// call are given out in order, the last one for good.
type fakeHub struct {
	t       *testing.T
	mu      sync.Mutex
	replies map[string][]hubReply
	calls   []*pluginv1.SendPluginRequestRequest
}

func (f *fakeHub) on(call string, replies ...hubReply) { f.replies[call] = replies }

func (f *fakeHub) serve(_ context.Context, in *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, in)
	name := callName(in)
	queue := f.replies[name]
	if len(queue) == 0 {
		f.t.Errorf("unexpected call of the hub: %s", name)
		return &pluginv1.ExecutionHTTPResponse{Status: 500}, nil
	}
	if len(queue) > 1 {
		f.replies[name] = queue[1:]
	}
	r := queue[0]
	if r.err != nil {
		return nil, r.err
	}
	return &pluginv1.ExecutionHTTPResponse{Status: r.status, Body: []byte(r.body)}, nil
}

func callName(in *pluginv1.SendPluginRequestRequest) string {
	return in.GetMethod() + " " + strings.TrimPrefix(in.GetUrl(), testHubURL)
}

func (f *fakeHub) names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = callName(c)
	}
	return out
}

// last is the last call named, which must have been made.
func (f *fakeHub) last(name string) *pluginv1.SendPluginRequestRequest {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if callName(f.calls[i]) == name {
			return f.calls[i]
		}
	}
	f.t.Fatalf("the hub was not called: %s", name)
	return nil
}

type harness struct {
	*pluginsdktest.Harness
	t   *testing.T
	p   *Plugin
	hub *fakeHub
}

// start runs the plugin connected to a fake hub; config nil is the usual
// connection.
func start(t *testing.T, config map[string]any) *harness {
	t.Helper()
	manifestJSON := readManifest(t)
	p, err := New(manifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	p.now = func() time.Time { return testNow }
	if config == nil {
		config = map[string]any{"hub_base_url": testHubURL, "hub_api_key": testAdminKey}
	}
	h := &harness{t: t, p: p, hub: &fakeHub{t: t, replies: map[string][]hubReply{}}}
	h.Harness = pluginsdktest.Start(t, p, pluginsdktest.Options{Manifest: manifestJSON, Config: config})
	h.Host.SendPluginRequestFunc = h.hub.serve
	h.Host.Accounts = map[int64]*pluginv1.Account{}
	return h
}

func (h *harness) account(id int64, creds, settings string) *pluginv1.Account {
	a := &pluginv1.Account{Id: id, Name: "acct", Type: TypeOAuth, CredentialsJson: creds, SettingsJson: settings}
	h.Host.Accounts[id] = a
	return a
}

// post calls a route as user 1, with a proxy ticket when ticket is not "".
func (h *harness) post(path, ticket string, body any) *pluginv1.HTTPResponse {
	h.t.Helper()
	return h.postAs(1, path, ticket, body)
}

func (h *harness) postAs(user int64, path, ticket string, body any) *pluginv1.HTTPResponse {
	h.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		h.t.Fatal(err)
	}
	req := &pluginv1.HTTPRequest{Method: "POST", Path: path, RoutePath: path, Body: raw, Caller: &pluginv1.Caller{UserId: user}}
	if ticket != "" {
		req.Headers = map[string]*pluginv1.HeaderValues{subhubclient.HeaderProxyTicket: {Values: []string{ticket}}}
	}
	defer h.Host.Serve(user)()
	e := h.Host.BeginRoute()
	defer e.End()
	req.ExecutionToken = e.Token()
	resp, err := h.HTTP.HandleHTTP(context.Background(), req)
	if err != nil {
		h.t.Fatalf("%s: %v", path, err)
	}
	return resp
}

func (h *harness) validate(creds, settings string) *pluginv1.ValidateCredentialsResponse {
	h.t.Helper()
	out, err := h.p.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
		AccountType: TypeOAuth, CredentialsJson: creds, SettingsJson: settings,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

func wantStatus(t *testing.T, r *pluginv1.HTTPResponse, status int32, code string) {
	t.Helper()
	if got := gjson.GetBytes(r.GetBody(), "error.code").Str; r.GetStatus() != status || got != code {
		t.Fatalf("status %d code %q, want %d %q: %s", r.GetStatus(), got, status, code, r.GetBody())
	}
}

func data(t *testing.T, r *pluginv1.HTTPResponse) gjson.Result {
	t.Helper()
	if r.GetStatus() != 200 {
		t.Fatalf("status %d: %s", r.GetStatus(), r.GetBody())
	}
	return gjson.GetBytes(r.GetBody(), "data")
}

func wantJSON(t *testing.T, got []byte, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("%v: %s", err, got)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if string(gb) != string(wb) {
		t.Fatalf("got  %s\nwant %s", gb, wb)
	}
}
