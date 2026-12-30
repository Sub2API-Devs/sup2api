package account

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	testHubURL = "https://hub.antigravity.test"
	testAdmin  = "agh_adm_test"
)

var testNow = time.Unix(1_800_000_000, 0)

type fakeKV struct {
	pluginsdk.KV
	mu    sync.Mutex
	items map[string][]byte
	err   error // of every read
}

func (k *fakeKV) Get(_ context.Context, ns, key string) ([]byte, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, ok := k.items[ns+"/"+key]
	return v, ok, k.err
}

func (k *fakeKV) Set(_ context.Context, ns, key string, v []byte, _ time.Duration) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.items[ns+"/"+key] = v
	return nil
}

func (k *fakeKV) Delete(_ context.Context, ns, key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.items, ns+"/"+key)
	return nil
}

func (k *fakeKV) List(_ context.Context, ns, prefix, _ string, _ int) ([]string, string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var keys []string
	for full := range k.items {
		if key, ok := strings.CutPrefix(full, ns+"/"); ok && strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys, "", nil
}

func (k *fakeKV) snapshot() map[string]string {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := map[string]string{}
	for key, v := range k.items {
		out[key] = string(v)
	}
	return out
}

type hubCall struct {
	method, path, auth string
	body               map[string]any
}

// fakeHost is the core: accounts with their state, and a hub answering calls.
type fakeHost struct {
	pluginsdk.Host
	kv       *fakeKV
	accounts map[int64]*pluginv1.Account
	reasons  map[int64]string // why an account is auto_disabled
	cleared  []string
	hub      func(hubCall) (int32, string)
	calls    []hubCall
	scopeErr error
}

func (h *fakeHost) KV() pluginsdk.KV                   { return h.kv }
func (h *fakeHost) Logger() *slog.Logger               { return slog.New(slog.DiscardHandler) }
func (h *fakeHost) Client() pluginv1.HostServiceClient { return fakeClient{h: h} }

func (h *fakeHost) Account(_ context.Context, id int64) (*pluginv1.Account, error) {
	if a := h.accounts[id]; a != nil {
		return a, nil
	}
	return nil, status.Error(codes.NotFound, "no such account")
}

func (h *fakeHost) status(id int64) string { return h.accounts[id].GetProperties().GetStatus() }

type fakeClient struct {
	pluginv1.HostServiceClient
	h *fakeHost
}

func (c fakeClient) AccountScopeCheck(context.Context, *pluginv1.AccountScopeCheckRequest, ...grpc.CallOption) (*pluginv1.AccountScopeCheckResponse, error) {
	if c.h.scopeErr != nil {
		return nil, c.h.scopeErr
	}
	return &pluginv1.AccountScopeCheckResponse{All: true}, nil
}

func (c fakeClient) SetAccountAutomaticState(_ context.Context, in *pluginv1.SetAccountAutomaticStateRequest, _ ...grpc.CallOption) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	id, prefix := in.GetAccountId(), in.GetState().GetClearReasonPrefix()
	c.h.cleared = append(c.h.cleared, prefix)
	if c.h.status(id) == "auto_disabled" && strings.HasPrefix(c.h.reasons[id], prefix) {
		c.h.accounts[id].Properties.Status = "active"
	}
	return &pluginv1.SetAccountAutomaticStateResponse{Status: c.h.status(id)}, nil
}

func (c fakeClient) SendPluginRequest(_ context.Context, in *pluginv1.SendPluginRequestRequest, _ ...grpc.CallOption) (*pluginv1.ExecutionHTTPResponse, error) {
	u, err := url.Parse(in.GetUrl())
	if err != nil {
		return nil, err
	}
	call := hubCall{
		method: in.GetMethod(), path: u.Path,
		auth: strings.TrimPrefix(hubcfg.LookupHeaderCI(in.GetHeaders(), "Authorization"), "Bearer "),
	}
	_ = json.Unmarshal(in.GetBody(), &call.body)
	c.h.calls = append(c.h.calls, call)
	st, body := c.h.hub(call)
	return &pluginv1.ExecutionHTTPResponse{Status: st, Body: []byte(body)}, nil
}

func newFixture(t *testing.T) (*Service, *fakeHost) {
	t.Helper()
	h := &fakeHost{
		kv:       &fakeKV{items: map[string][]byte{}},
		accounts: map[int64]*pluginv1.Account{},
		reasons:  map[int64]string{},
	}
	h.hub = func(c hubCall) (int32, string) {
		t.Errorf("unexpected hub call %s %s", c.method, c.path)
		return http.StatusNotFound, `{}`
	}
	s := NewService(ServiceConfig{
		Settings: func() *hubcfg.Settings { return &hubcfg.Settings{HubBaseURL: testHubURL, HubAPIKey: testAdmin} },
		Now:      func() time.Time { return testNow },
	})
	s.SetHost(h)
	return s, h
}

// saved adds a saved account that is auto_disabled for reason ("" is active),
// with its binding, a summary, an issue and a model cooldown.
func (h *fakeHost) saved(t *testing.T, s *Service, id, remoteID int64, key, reason string) {
	t.Helper()
	creds, _ := json.Marshal(Credentials{AccountAPIKey: key, RemoteAccountID: remoteID})
	st := "active"
	if reason != "" {
		st = "auto_disabled"
	}
	h.accounts[id] = &pluginv1.Account{
		Id: id, Name: "local-name", Type: TypeOAuth, CredentialsJson: string(creds),
		Properties: &pluginv1.AccountProperties{Status: st},
	}
	h.reasons[id] = reason
	ctx := t.Context()
	s.StoreHubBinding(ctx, id, remoteID, key)
	s.StoreSummary(ctx, id, AccountSummary{RemoteAccountID: remoteID, Email: "old@example.com"})
	if err := s.hub.Issues.SaveIssue(ctx, id, subhubclient.AccountIssue{Code: subhubclient.CodeVerificationRequired, VerifyURL: "https://accounts.google.com/old"}); err != nil {
		t.Fatal(err)
	}
	s.hub.Gate.RecordCooldown(ctx, id, "gemini-x", testNow.Add(time.Hour), "exhausted")
}

func routeRequest(body string) *pluginv1.HTTPRequest {
	return &pluginv1.HTTPRequest{Method: http.MethodPost, Caller: &pluginv1.Caller{UserId: 1}, Body: []byte(body)}
}

// mustNotChange runs f and fails when it stored anything or touched a state.
func mustNotChange(t *testing.T, h *fakeHost, f func()) {
	t.Helper()
	before := h.kv.snapshot()
	f()
	if after := h.kv.snapshot(); !maps.Equal(before, after) {
		t.Errorf("the stored state changed:\nbefore %v\nafter  %v", before, after)
	}
	if len(h.cleared) != 0 {
		t.Errorf("automatic state cleared: %v", h.cleared)
	}
}
