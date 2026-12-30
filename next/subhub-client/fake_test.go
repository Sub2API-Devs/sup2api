package subhubclient

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

var testNow = time.Unix(1_800_000_000, 0)

// Two hubs: one with released versions that only know v1, one without.
var (
	legacyID = Identity{
		PluginKey: "codex", HubDisplayName: "Codex Hub", AdminKeyPrefix: "cxh_adm_", AccountKeyPrefix: "cxh_ak_",
		HeaderPrefix: "X-Codex-Hub-", GatewaySigV1Tag: "codex-hub-gw-v1", GatewaySigV2Tag: "codex-hub-gw-v2",
	}
	newID = Identity{
		PluginKey: "grok_build", HubDisplayName: "Grok Hub", AdminKeyPrefix: "gkh_adm_", AccountKeyPrefix: "gkh_ak_",
		HeaderPrefix: "X-Grok-Hub-", GatewaySigV2Tag: "grok-hub-gw-v2",
	}
)

// fakeKV is a KV shared by the nodes of a test. Its limits are the host's.
type fakeKV struct {
	mu    sync.Mutex
	items map[string][]byte
	ttls  map[string]time.Duration
	calls map[string]int
	keys  int // read
	err   error
	// onGet runs after a read took its values and before it returns.
	onGet func()
}

func newFakeKV() *fakeKV {
	return &fakeKV{items: map[string][]byte{}, ttls: map[string]time.Duration{}, calls: map[string]int{}}
}

func (k *fakeKV) begin(call string) error {
	k.calls[call]++
	return k.err
}

func (k *fakeKV) count(call string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.calls[call]
}

func (k *fakeKV) raw(ns, key string) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return string(k.items[ns+"\x00"+key])
}

func (k *fakeKV) Get(ctx context.Context, ns, key string) ([]byte, bool, error) {
	v, err := k.GetMany(ctx, ns, []string{key})
	if err != nil {
		return nil, false, err
	}
	return v[0].Value, v[0].Found, nil
}

func (k *fakeKV) Set(ctx context.Context, ns, key string, value []byte, ttl time.Duration) error {
	return k.SetMany(ctx, ns, []pluginsdk.KVItem{{Key: key, Value: value, TTL: ttl}})
}

func (k *fakeKV) Delete(ctx context.Context, ns, key string) error {
	return k.DeleteMany(ctx, ns, []string{key})
}

func (k *fakeKV) List(_ context.Context, ns, prefix, cursor string, limit int) ([]string, string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.begin("List"); err != nil {
		return nil, "", err
	}
	var keys []string
	for full := range k.items {
		if key, ok := strings.CutPrefix(full, ns+"\x00"); ok && strings.HasPrefix(key, prefix) && key > cursor {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	if len(keys) > limit {
		return keys[:limit], keys[limit-1], nil
	}
	return keys, "", nil
}

func (k *fakeKV) GetMany(ctx context.Context, ns string, keys []string) ([]pluginsdk.KVValue, error) {
	if err := cmp.Or(ctx.Err(), protocol.CheckKVBatchKeys(ns, keys)); err != nil {
		return nil, err
	}
	k.mu.Lock()
	k.keys += len(keys)
	err, hook := k.begin("Get"), k.onGet
	out := make([]pluginsdk.KVValue, len(keys))
	size := 0
	for i, key := range keys {
		v, ok := k.items[ns+"\x00"+key]
		out[i] = pluginsdk.KVValue{Value: v, Found: ok}
		size += len(v)
	}
	k.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err == nil && size > protocol.KVBatchMaxBytes {
		err = status.Error(codes.ResourceExhausted, "too large")
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (k *fakeKV) SetMany(_ context.Context, ns string, items []pluginsdk.KVItem) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.begin("Set"); err != nil {
		return err
	}
	for _, it := range items {
		if err := cmp.Or(protocol.CheckKVNamespace(ns), protocol.CheckKVKey(it.Key), protocol.CheckKVValue(len(it.Value))); err != nil {
			return err
		}
		k.items[ns+"\x00"+it.Key], k.ttls[ns+"\x00"+it.Key] = it.Value, it.TTL
	}
	return nil
}

func (k *fakeKV) DeleteMany(_ context.Context, ns string, keys []string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.begin("Delete"); err != nil {
		return err
	}
	for _, key := range keys {
		delete(k.items, ns+"\x00"+key)
	}
	return nil
}

func (k *fakeKV) CompareAndSwap(_ context.Context, ns, key string, r pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.begin("CompareAndSwap"); err != nil {
		return pluginsdk.KVCASResult{}, err
	}
	full := ns + "\x00" + key
	cur, found := k.items[full]
	if found != r.ExpectFound || found && string(cur) != string(r.Expect) {
		return pluginsdk.KVCASResult{Found: found, Current: cur}, nil
	}
	k.items[full], k.ttls[full] = r.Value, r.TTL
	return pluginsdk.KVCASResult{Swapped: true, Found: true, Current: r.Value}, nil
}

// fakeHost is one node: a KV, the accounts, and a hub that answers through
// hub.
type fakeHost struct {
	pluginsdk.Host

	kv       *fakeKV
	accounts map[int64]*pluginv1.Account
	hub      func(*pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error)

	mu       sync.Mutex
	requests []*pluginv1.SendPluginRequestRequest
	states   []*pluginv1.SetAccountAutomaticStateRequest
	stateErr error
	status   string // the accounts', after a state was set; "" is active
	logs     strings.Builder
}

func newFakeHost() *fakeHost {
	return &fakeHost{kv: newFakeKV(), accounts: map[int64]*pluginv1.Account{}}
}

func (h *fakeHost) fn() HostFunc                       { return func() pluginsdk.Host { return h } }
func (h *fakeHost) KV() pluginsdk.KV                   { return h.kv }
func (h *fakeHost) Client() pluginv1.HostServiceClient { return fakeClient{h: h} }
func (h *fakeHost) Logger() *slog.Logger               { return slog.New(slog.NewTextHandler(h, nil)) }

func (h *fakeHost) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return io.WriteString(&h.logs, string(p))
}

func (h *fakeHost) Account(_ context.Context, id int64) (*pluginv1.Account, error) {
	if a := h.accounts[id]; a != nil {
		return a, nil
	}
	return nil, status.Error(codes.NotFound, "no such account")
}

type fakeClient struct {
	pluginv1.HostServiceClient
	h *fakeHost
}

func (c fakeClient) SendPluginRequest(_ context.Context, in *pluginv1.SendPluginRequestRequest, _ ...grpc.CallOption) (*pluginv1.ExecutionHTTPResponse, error) {
	c.h.mu.Lock()
	c.h.requests = append(c.h.requests, in)
	c.h.mu.Unlock()
	return c.h.hub(in)
}

func (c fakeClient) SetAccountAutomaticState(_ context.Context, in *pluginv1.SetAccountAutomaticStateRequest, _ ...grpc.CallOption) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	c.h.states = append(c.h.states, in)
	return &pluginv1.SetAccountAutomaticStateResponse{Changed: true, Status: cmp.Or(c.h.status, "active")}, c.h.stateErr
}

// answer is a hub's answer with a JSON body.
func answer(st int, body string) (*pluginv1.ExecutionHTTPResponse, error) {
	return &pluginv1.ExecutionHTTPResponse{Status: int32(st), Body: []byte(body)}, nil
}

func errorBody(code, message string) string {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"code": code, "message": message}})
	return string(b)
}

// decodeError is the code and message of a console route's answer.
func decodeError(t *testing.T, r *pluginv1.HTTPResponse) (code, message string) {
	t.Helper()
	if r == nil {
		t.Fatal("no answer")
	}
	return ExtractError(r.GetBody())
}

func consoleRequest(body string) *pluginv1.HTTPRequest {
	return &pluginv1.HTTPRequest{Method: http.MethodPost, Caller: &pluginv1.Caller{UserId: 1}, Body: []byte(body)}
}
