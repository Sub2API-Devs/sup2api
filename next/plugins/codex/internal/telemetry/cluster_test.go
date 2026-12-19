package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

const testClusterUA = "codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)"

type clusterStubPlugin struct {
	host pluginsdk.Host
}

func (p *clusterStubPlugin) Init(_ context.Context, h pluginsdk.Host) error {
	p.host = h
	return nil
}

type capturedAccountRequest struct {
	NodeID     string
	AccountID  int64
	Background bool
	Method     string
	RawURL     string
	Host       string
	Path       string
	RawQuery   string
	Headers    map[string]string
	Body       []byte
}

func (r capturedAccountRequest) headerCI(key string) (string, bool) {
	for k, v := range r.Headers {
		if strings.EqualFold(k, key) {
			return v, true
		}
	}
	return "", false
}

type testCluster struct {
	t        *testing.T
	fakeHost *pluginsdktest.FakeHost

	clockMu sync.RWMutex
	now     time.Time

	mu             sync.Mutex
	accounts       map[int64]pluginsdk.AccountSummary
	sent           []capturedAccountRequest
	fetchCalls     []*pluginv1.ExecutionHTTPRequest
	broadcastCount int64
	handler        func(req capturedAccountRequest) (*pluginv1.ExecutionHTTPResponse, error)
	fetchHandler   func(req *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error)

	nodes []*testClusterNode
}

type testClusterNode struct {
	cluster        *testCluster
	nodeID         string
	host           *clusterNodeHost
	engine         *Engine
	alive          atomic.Bool
	forbidOutbound atomic.Bool
	outboundCount  atomic.Int64
}

type inBroadcastCtxKey struct{}

type clusterNodeKV struct {
	pluginsdk.KV
	node        *testClusterNode
	casMu       sync.Mutex
	casOverride func(ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error, bool)
}

func (k *clusterNodeKV) checkNoBroadcast(ctx context.Context, op string) {
	if ctx != nil && ctx.Value(inBroadcastCtxKey{}) != nil {
		k.node.cluster.t.Errorf("node %s HandleBroadcast made forbidden Host.KV.%s RPC", k.node.nodeID, op)
	}
}

func (k *clusterNodeKV) Get(ctx context.Context, ns, key string) ([]byte, bool, error) {
	k.checkNoBroadcast(ctx, "Get")
	return k.KV.Get(ctx, ns, key)
}

func (k *clusterNodeKV) Set(ctx context.Context, ns, key string, val []byte, ttl time.Duration) error {
	k.checkNoBroadcast(ctx, "Set")
	return k.KV.Set(ctx, ns, key, val, ttl)
}

func (k *clusterNodeKV) Delete(ctx context.Context, ns, key string) error {
	k.checkNoBroadcast(ctx, "Delete")
	return k.KV.Delete(ctx, ns, key)
}

func (k *clusterNodeKV) List(ctx context.Context, ns, prefix, cursor string, limit int) ([]string, string, error) {
	k.checkNoBroadcast(ctx, "List")
	return k.KV.List(ctx, ns, prefix, cursor, limit)
}

func (k *clusterNodeKV) GetMany(ctx context.Context, ns string, keys []string) ([]pluginsdk.KVValue, error) {
	k.checkNoBroadcast(ctx, "GetMany")
	if b, ok := k.KV.(pluginsdk.KVBatch); ok {
		return b.GetMany(ctx, ns, keys)
	}
	return pluginsdk.KVGetMany(ctx, k.KV, ns, keys)
}

func (k *clusterNodeKV) SetMany(ctx context.Context, ns string, items []pluginsdk.KVItem) error {
	k.checkNoBroadcast(ctx, "SetMany")
	if b, ok := k.KV.(pluginsdk.KVBatch); ok {
		return b.SetMany(ctx, ns, items)
	}
	return pluginsdk.KVSetMany(ctx, k.KV, ns, items)
}

func (k *clusterNodeKV) DeleteMany(ctx context.Context, ns string, keys []string) error {
	k.checkNoBroadcast(ctx, "DeleteMany")
	if b, ok := k.KV.(pluginsdk.KVBatch); ok {
		return b.DeleteMany(ctx, ns, keys)
	}
	return pluginsdk.KVDeleteMany(ctx, k.KV, ns, keys)
}

func (k *clusterNodeKV) CompareAndSwap(ctx context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	k.checkNoBroadcast(ctx, "CompareAndSwap")
	k.casMu.Lock()
	fn := k.casOverride
	k.casMu.Unlock()
	if fn != nil {
		if res, err, handled := fn(ns, key, req); handled {
			return res, err
		}
	}
	return pluginsdk.KVCompareAndSwap(ctx, k.KV, ns, key, req)
}

type clusterNodeHost struct {
	pluginsdk.Host
	node   *testClusterNode
	info   pluginsdk.HostInfo
	kv     *clusterNodeKV
	client *clusterHostClient
}

func (h *clusterNodeHost) Info() pluginsdk.HostInfo           { return h.info }
func (h *clusterNodeHost) KV() pluginsdk.KV                   { return h.kv }
func (h *clusterNodeHost) Client() pluginv1.HostServiceClient { return h.client }

func (h *clusterNodeHost) ListAccounts(_ context.Context, q pluginsdk.AccountQuery) ([]pluginsdk.AccountSummary, string, error) {
	h.node.cluster.mu.Lock()
	defer h.node.cluster.mu.Unlock()
	var ids []int64
	for id := range h.node.cluster.accounts {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var out []pluginsdk.AccountSummary
	for _, id := range ids {
		a := h.node.cluster.accounts[id]
		if !q.IncludeInactive && (!a.Enabled || (a.Status != "" && a.Status != "active")) {
			continue
		}
		out = append(out, a)
	}
	return out, "", nil
}

func (h *clusterNodeHost) Publish(ctx context.Context, topic string, payload []byte) error {
	if ctx != nil && ctx.Value(inBroadcastCtxKey{}) != nil {
		h.node.cluster.t.Errorf("node %s HandleBroadcast triggered forbidden re-publish loop on %q", h.node.nodeID, topic)
		return nil
	}
	// Validate through FakeHost first (enforces topic regex and 64 KiB cap).
	if err := h.Host.Publish(ctx, topic, payload); err != nil {
		return err
	}
	c := h.node.cluster
	atomic.AddInt64(&c.broadcastCount, 1)

	bctx := context.WithValue(ctx, inBroadcastCtxKey{}, true)
	for _, peer := range c.nodes {
		if peer.nodeID == h.node.nodeID || !peer.alive.Load() {
			continue
		}
		if err := peer.engine.HandleBroadcast(bctx, topic, append([]byte(nil), payload...)); err != nil {
			c.t.Errorf("peer %s HandleBroadcast(%q) failed: %v", peer.nodeID, topic, err)
		}
	}
	return nil
}

type clusterHostClient struct {
	pluginv1.HostServiceClient
	node *testClusterNode
}

func (c *clusterHostClient) SendAccountRequest(ctx context.Context, in *pluginv1.SendAccountRequestRequest, _ ...grpc.CallOption) (*pluginv1.ExecutionHTTPResponse, error) {
	c.node.outboundCount.Add(1)
	if c.node.forbidOutbound.Load() {
		c.node.cluster.t.Errorf("node %s made forbidden SendAccountRequest during/after Shutdown: %s %s", c.node.nodeID, in.GetMethod(), in.GetUrl())
		return nil, status.Error(codes.FailedPrecondition, "outbound forbidden during Shutdown")
	}
	if !in.GetBackground() {
		c.node.cluster.t.Errorf("node %s SendAccountRequest MUST set Background=true: %s %s", c.node.nodeID, in.GetMethod(), in.GetUrl())
	}
	u, err := url.Parse(in.GetUrl())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	rec := capturedAccountRequest{
		NodeID:     c.node.nodeID,
		AccountID:  in.GetAccountId(),
		Background: in.GetBackground(),
		Method:     in.GetMethod(),
		RawURL:     in.GetUrl(),
		Host:       u.Host,
		Path:       u.Path,
		RawQuery:   u.RawQuery,
		Headers:    maps.Clone(in.GetHeaders()),
		Body:       append([]byte(nil), in.GetBody()...),
	}
	cl := c.node.cluster
	cl.mu.Lock()
	cl.sent = append(cl.sent, rec)
	fn := cl.handler
	cl.mu.Unlock()

	if fn != nil {
		return fn(rec)
	}
	return defaultClusterUpstreamHandler(rec), nil
}

func defaultClusterUpstreamHandler(rec capturedAccountRequest) *pluginv1.ExecutionHTTPResponse {
	switch rec.Path {
	case "/backend-api/wham/statsig/bootstrap":
		return &pluginv1.ExecutionHTTPResponse{
			Status:  200,
			Headers: map[string]string{"Content-Type": "application/json"},
			Body:    []byte(`{"evaluated_keys":{"userID":"acct-user-1"},"feature_gates":{},"dynamic_configs":{},"layer_configs":{}}`),
		}
	case "/backend-api/codex/models":
		return &pluginv1.ExecutionHTTPResponse{
			Status:  200,
			Headers: map[string]string{"Content-Type": "application/json", "ETag": `"models-etag-v1"`},
			Body:    []byte(`{"models":[{"slug":"gpt-5.3-codex"}]}`),
		}
	case "/backend-api/wham/settings/user":
		return &pluginv1.ExecutionHTTPResponse{
			Status:  200,
			Headers: map[string]string{"Content-Type": "application/json"},
			Body:    []byte(`{"personality":"default"}`),
		}
	case "/backend-api/wham/config/bundle":
		return &pluginv1.ExecutionHTTPResponse{
			Status:  200,
			Headers: map[string]string{"Content-Type": "application/json"},
			Body:    []byte(`{"config_toml":""}`),
		}
	case "/backend-api/codex/analytics-events/events":
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"ok":true}`)}
	case "/otlp/v1/metrics":
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"partialSuccess":{}}`)}
	case "/v1/rgstr":
		return &pluginv1.ExecutionHTTPResponse{Status: 202, Body: []byte(`{"success":true}`)}
	default:
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{}`)}
	}
}

func newThreeNodeCluster(t *testing.T, start time.Time) *testCluster {
	t.Helper()
	fh := pluginsdktest.NewFakeHost()
	cl := &testCluster{
		t:        t,
		fakeHost: fh,
		now:      start.UTC(),
		accounts: map[int64]pluginsdk.AccountSummary{},
	}

	nodeIDs := []string{"node-1", "node-2", "node-3"}
	for _, nid := range nodeIDs {
		stub := &clusterStubPlugin{}
		_ = pluginsdktest.Start(t, stub, pluginsdktest.Options{
			Host: fh,
			SDK:  []pluginsdk.Option{pluginsdk.WithInfo("codex", "0.7.7")},
		})
		n := &testClusterNode{
			cluster: cl,
			nodeID:  nid,
		}
		n.alive.Store(true)
		nh := &clusterNodeHost{
			Host: stub.host,
			node: n,
			info: pluginsdk.HostInfo{
				NodeID:         nid,
				BootID:         "boot-" + nid,
				HostVersion:    "0.3.0-test",
				HostAPIVersion: protocol.HostAPIVersion,
			},
			kv: &clusterNodeKV{
				KV:   stub.host.KV(),
				node: n,
			},
			client: &clusterHostClient{
				HostServiceClient: stub.host.Client(),
				node:              n,
			},
		}
		n.host = nh
		n.engine = NewEngine(EngineConfig{
			Host:            nh,
			OfficialVersion: "0.179.0",
			Clock:           cl.Clock,
			NodeID:          nid,
			Endpoints: Endpoints{
				ChatGPT:     "https://chatgpt.com",
				StatsigOTLP: "https://ab.chatgpt.com/otlp/v1/metrics",
				StatsigAPI:  "https://ab.chatgpt.com/v1/rgstr",
			},
		})
		cl.nodes = append(cl.nodes, n)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		for _, n := range cl.nodes {
			if n.alive.Swap(false) {
				_ = n.engine.Shutdown(ctx)
			}
		}
	})
	return cl
}

func (c *testCluster) Clock() time.Time {
	c.clockMu.RLock()
	defer c.clockMu.RUnlock()
	return c.now
}

func (c *testCluster) Advance(d time.Duration) time.Time {
	c.clockMu.Lock()
	c.now = c.now.Add(d)
	cur := c.now
	c.clockMu.Unlock()
	return cur
}

func (c *testCluster) SetAccount(id int64, enabled bool, statusStr string) {
	c.mu.Lock()
	c.accounts[id] = pluginsdk.AccountSummary{
		ID:      id,
		Name:    "acct",
		Type:    "codex_oauth",
		Status:  statusStr,
		Enabled: enabled,
	}
	c.mu.Unlock()
}

func (c *testCluster) FetchFunc(planType string, setCookies ...string) func(context.Context, *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
	return func(_ context.Context, req *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		c.mu.Lock()
		c.fetchCalls = append(c.fetchCalls, req)
		fn := c.fetchHandler
		c.mu.Unlock()
		if fn != nil {
			return fn(req)
		}
		hdrs := map[string]string{"Content-Type": "application/json"}
		if len(setCookies) > 0 {
			hdrs["Set-Cookie"] = strings.Join(setCookies, "\n")
		}
		body := `{"accounts":[{"account_id":"org-test-1","plan_type":"` + planType + `"}]}`
		return &pluginv1.ExecutionHTTPResponse{
			Status:  200,
			Headers: hdrs,
			Body:    []byte(body),
		}, nil
	}
}

func (c *testCluster) FetchCalls() []*pluginv1.ExecutionHTTPRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*pluginv1.ExecutionHTTPRequest(nil), c.fetchCalls...)
}

func (c *testCluster) SentRequests() []capturedAccountRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]capturedAccountRequest(nil), c.sent...)
}

func (c *testCluster) ClearSentRequests() {
	c.mu.Lock()
	c.sent = nil
	c.mu.Unlock()
}

func (c *testCluster) FlushAll(ctx context.Context) {
	c.t.Helper()
	c.WaitAllAsync(ctx)
	for _, n := range c.nodes {
		if n.alive.Load() {
			if err := n.engine.Flush(ctx); err != nil {
				c.t.Fatalf("Flush(%s): %v", n.nodeID, err)
			}
		}
	}
}

func (c *testCluster) WaitAllAsync(ctx context.Context) {
	c.t.Helper()
	for _, n := range c.nodes {
		if n.alive.Load() {
			if err := n.engine.WaitAsync(ctx); err != nil {
				c.t.Fatalf("WaitAsync(%s): %v", n.nodeID, err)
			}
		}
	}
}

func (c *testCluster) TickAllOwners(ctx context.Context) {
	c.t.Helper()
	for _, n := range c.nodes {
		if n.alive.Load() {
			n.engine.TriggerOwnerTick(ctx)
		}
	}
}

func TestClusterThreeNodesCookiesAnd529Eviction(t *testing.T) {
	ctx := context.Background()
	cl := newThreeNodeCluster(t, time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC))
	const acctID int64 = 11
	const proxyA = "http://user:pass@127.0.0.1:18080"
	const proxyB = "http://user:pass@127.0.0.1:18081"
	proxyFPA := ProxyFingerprint(proxyA)

	// 1. Node 1 observes upstream response headers carrying Cloudflare + LB affinity cookies + non-whitelisted cookie.
	headersLine, err := json.Marshal(map[string]any{
		"kind":       "headers",
		"transport":  "http",
		"url":        "https://chatgpt.com/backend-api/codex/responses",
		"status":     200,
		"account_id": acctID,
		"proxy_fp":   proxyFPA,
		"thread_id":  "0195f2e0-7c40-7b00-8000-000000000001",
		"turn_id":    "0195f2e0-7c40-7b00-8000-000000000002",
		"set_cookies": []string{
			"__cf_bm=bm-token-1; Path=/; HttpOnly; Secure",
			"cf_clearance=clr-token-1; Path=/; Secure",
			"__oailb=oai-route-a; Path=/; HttpOnly",
			"__cflb=cf-route-a; Path=/",
			"cf_chl_rc_m=2; Path=/",
			"_puid=forbidden-cookie; Path=/",
		},
	})
	if err != nil {
		t.Fatalf("marshal headers observation: %v", err)
	}
	cl.nodes[0].engine.OnStdoutLine(headersLine)
	cl.WaitAllAsync(ctx)

	// 2. Node 2 PrepareRequest & Node 3 CookieHeaderForAccount immediately see the broadcast whitelisted cookies!
	prep2, err := cl.nodes[1].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:        acctID,
		ProxyURL:         proxyA,
		UserAgent:        testClusterUA,
		TelemetryEnabled: false,
		LogicalThreadID:  "0195f2e0-7c40-7b00-8000-000000000001",
		TurnID:           "0195f2e0-7c40-7b00-8000-000000000003",
		TargetURL:        "https://chatgpt.com/backend-api/codex/responses",
	})
	if err != nil {
		t.Fatalf("Node 2 PrepareRequest: %v", err)
	}
	for _, want := range []string{"__cf_bm=bm-token-1", "cf_clearance=clr-token-1", "__oailb=oai-route-a", "__cflb=cf-route-a", "cf_chl_rc_m=2"} {
		if !strings.Contains(prep2.CookieHeader, want) {
			t.Fatalf("Node 2 CookieHeader missing %q: got %q", want, prep2.CookieHeader)
		}
	}
	if strings.Contains(prep2.CookieHeader, "_puid") {
		t.Fatalf("Node 2 CookieHeader leaked non-whitelisted cookie _puid: %q", prep2.CookieHeader)
	}

	cookie3, obs3 := cl.nodes[2].engine.CookieHeaderForAccount(ctx, acctID, proxyA, "https://chatgpt.com/backend-api/wham/usage")
	if cookie3 != prep2.CookieHeader {
		t.Fatalf("Node 3 CookieHeaderForAccount mismatch: got %q want %q", cookie3, prep2.CookieHeader)
	}
	if obs3 == "" {
		t.Fatalf("Node 3 CookieHeaderForAccount expected non-empty ObsHeaderValue")
	}

	// 3. Strict domain & proxy isolation: NEVER inject cookies onto ab.chatgpt.com or a different proxy!
	if leakCookie, _ := cl.nodes[2].engine.CookieHeaderForAccount(ctx, acctID, proxyA, "https://ab.chatgpt.com/otlp/v1/metrics"); leakCookie != "" {
		t.Fatalf("Cookie leaked to ab.chatgpt.com/otlp/v1/metrics: %q", leakCookie)
	}
	if leakRgstr, _ := cl.nodes[1].engine.CookieHeaderForAccount(ctx, acctID, proxyA, "https://ab.chatgpt.com/v1/rgstr"); leakRgstr != "" {
		t.Fatalf("Cookie leaked to ab.chatgpt.com/v1/rgstr: %q", leakRgstr)
	}
	if otherProxyCookie, _ := cl.nodes[2].engine.CookieHeaderForAccount(ctx, acctID, proxyB, "https://chatgpt.com/backend-api/wham/usage"); otherProxyCookie != "" {
		t.Fatalf("Cookie leaked across distinct proxy fingerprints: %q", otherProxyCookie)
	}

	// Also verify cookies returned from ab.chatgpt.com are strictly ignored.
	abLine, _ := json.Marshal(map[string]any{
		"kind":        "headers",
		"transport":   "http",
		"url":         "https://ab.chatgpt.com/v1/rgstr",
		"status":      200,
		"account_id":  acctID,
		"proxy_fp":    proxyFPA,
		"set_cookies": []string{"__cf_bm=poisoned-from-ab; Path=/"},
	})
	cl.nodes[0].engine.OnStdoutLine(abLine)
	cl.WaitAllAsync(ctx)
	if afterAB, _ := cl.nodes[1].engine.CookieHeaderForAccount(ctx, acctID, proxyA, "https://chatgpt.com/backend-api/wham/usage"); strings.Contains(afterAB, "poisoned-from-ab") {
		t.Fatalf("ab.chatgpt.com Set-Cookie poisoned chatgpt.com cookie jar: %q", afterAB)
	}

	// 4. Node 2 receives HTTP 529 overloaded -> EvictRoutingAffinity immediately drops __oailb & __cflb across all 3 nodes while keeping __cf_bm & cf_clearance!
	err529Line, _ := json.Marshal(map[string]any{
		"kind":       "headers",
		"transport":  "http",
		"url":        "https://chatgpt.com/backend-api/codex/responses",
		"status":     529,
		"account_id": acctID,
		"proxy_fp":   proxyFPA,
	})
	cl.nodes[1].engine.OnStdoutLine(err529Line)
	cl.WaitAllAsync(ctx)

	for _, n := range cl.nodes {
		got, _ := n.engine.CookieHeaderForAccount(ctx, acctID, proxyA, "https://chatgpt.com/backend-api/codex/responses")
		if strings.Contains(got, "__oailb") || strings.Contains(got, "__cflb") {
			t.Fatalf("%s retained sticky LB cookies after 529 eviction: %q", n.nodeID, got)
		}
		if !strings.Contains(got, "__cf_bm=bm-token-1") || !strings.Contains(got, "cf_clearance=clr-token-1") {
			t.Fatalf("%s lost Cloudflare anti-bot cookies after 529 eviction: %q", n.nodeID, got)
		}
	}
}

func TestClusterCrossNodeTurnStateWSLineageFailoverAndReasoningBackfill(t *testing.T) {
	ctx := context.Background()
	cl := newThreeNodeCluster(t, time.Date(2026, 8, 1, 11, 0, 0, 0, time.UTC))

	const acctA int64 = 101
	const acctB int64 = 202
	const clientThreadUUID = "019865d4-1234-7abc-8def-0123456789ab"
	const clientTurnUUID = "019865d4-1234-7abc-9def-fedcba987654"
	validFernetCall := "gAAAAABm1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-"
	validFernetMsg := "gAAAAABn9876543210zyxwvutsrqponmlkjihgfedcbaZYXWVUTSRQPONMLKJIHGFEDCBA9876543210_-"

	// 1. Turn 1 lands on Node 1 with canonical client UUIDv7 -> free slot adopts raw UUIDv7 directly!
	prep1, err := cl.nodes[0].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctA,
		UserAgent:           testClusterUA,
		TelemetryEnabled:    false,
		LogicalThreadID:     clientThreadUUID,
		RawClientThreadUUID: clientThreadUUID,
		TurnID:              clientTurnUUID,
		ActiveTurnAnchor:    "anchor-u1",
		SessionPoolSize:     4,
		SessionTTLMinutes:   240,
		TurnPoolSize:        5,
		TurnTTLMinutes:      10,
	})
	if err != nil {
		t.Fatalf("Node 1 PrepareRequest: %v", err)
	}
	if prep1.CrossAccountFailover {
		t.Fatalf("unexpected CrossAccountFailover on initial thread owner bind")
	}
	if prep1.PoolDecision.ThreadID != clientThreadUUID {
		t.Fatalf("expected free session slot to adopt client UUIDv7 %q, got %q", clientThreadUUID, prep1.PoolDecision.ThreadID)
	}
	if prep1.PoolDecision.TurnID != clientTurnUUID || prep1.PoolDecision.RootTurnID != clientTurnUUID {
		t.Fatalf("expected free turn slot to adopt client UUIDv7 %q (root=%q), got turn=%q root=%q",
			clientTurnUUID, clientTurnUUID, prep1.PoolDecision.TurnID, prep1.PoolDecision.RootTurnID)
	}

	// Node 1 receives x-codex-turn-state header + turn_done with response_id and encrypted reasoning items.
	hdrObs, _ := json.Marshal(map[string]any{
		"kind":       "headers",
		"transport":  "ws",
		"url":        "wss://chatgpt.com/backend-api/codex/responses",
		"status":     101,
		"account_id": acctA,
		"proxy_fp":   "direct",
		"thread_id":  prep1.PoolDecision.ThreadID,
		"turn_id":    prep1.PoolDecision.TurnID,
		"turn_state": "ts-sticky-token-v1",
	})
	cl.nodes[0].engine.OnStdoutLine(hdrObs)

	const assistantReply = "Let me run the test command first."
	assistantItemJSON := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + assistantReply + `"}]}`
	msgHash, ok := AssistantMessageHash([]byte(assistantItemJSON))
	if !ok {
		t.Fatalf("AssistantMessageHash failed on assistantItemJSON")
	}
	rawRS1 := `{"id":"rs_strip_me_1","type":"reasoning","summary":[{"type":"summary_text","text":"plan"}],"encrypted_content":"` + validFernetMsg + `"}`
	rawRS2 := `{"id":"rs_strip_me_2","type":"reasoning","summary":[],"encrypted_content":"` + validFernetCall + `"}`

	doneObs, _ := json.Marshal(map[string]any{
		"kind":             "turn_done",
		"transport":        "ws",
		"url":              "wss://chatgpt.com/backend-api/codex/responses",
		"status":           101,
		"account_id":       acctA,
		"proxy_fp":         "direct",
		"thread_id":        prep1.PoolDecision.ThreadID,
		"turn_id":          prep1.PoolDecision.TurnID,
		"turn_state":       "ts-sticky-token-v1",
		"response_id":      "resp_ws_001",
		"completed_status": "completed",
		"duration_ms":      420,
		"reasoning_items": []map[string]any{
			{"anchor_kind": "msg_hash", "anchor": msgHash, "raw_json": rawRS1},
			{"anchor_kind": "call_id", "anchor": "call_abc_1", "raw_json": rawRS2},
		},
	})
	cl.nodes[0].engine.OnStdoutLine(doneObs)
	cl.FlushAll(ctx)

	// 2. WebSocket incremental tool continuation (PreviousResponseID="resp_ws_001", no user msg, empty TurnID) lands on Node 2!
	prep2, err := cl.nodes[1].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:          acctA,
		UserAgent:          testClusterUA,
		TelemetryEnabled:   false,
		LogicalThreadID:    clientThreadUUID,
		PreviousResponseID: "resp_ws_001",
		IsToolContinuation: true,
		SessionPoolSize:    4,
		TurnPoolSize:       5,
	})
	if err != nil {
		t.Fatalf("Node 2 WS continuation PrepareRequest: %v", err)
	}
	if prep2.LookupPrevTurn == nil {
		t.Fatalf("Node 2 failed to recover ResponseLineage for resp_ws_001")
	}
	if prep2.LookupPrevTurn.TurnID != clientTurnUUID || prep2.PoolDecision.TurnID != clientTurnUUID {
		t.Fatalf("Node 2 WS continuation turn lineage mismatch: lookup=%+v decision=%+v", prep2.LookupPrevTurn, prep2.PoolDecision)
	}
	if prep2.PoolDecision.TurnSlotNew {
		t.Fatalf("WS tool continuation must NOT allocate a new RootTurnPool slot")
	}
	if prep2.ReplayTurnState != "ts-sticky-token-v1" {
		t.Fatalf("Node 2 expected ReplayTurnState=%q, got %q", "ts-sticky-token-v1", prep2.ReplayTurnState)
	}

	// 3. HTTP stateless tool continuation lands on Node 3 -> replays TurnState & idempotently backfills Reasoning!
	prep3, err := cl.nodes[2].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:          acctA,
		UserAgent:          testClusterUA,
		TelemetryEnabled:   false,
		LogicalThreadID:    clientThreadUUID,
		TurnID:             clientTurnUUID,
		ActiveTurnAnchor:   "anchor-u1",
		IsToolContinuation: true,
		SessionPoolSize:    4,
		TurnPoolSize:       5,
	})
	if err != nil {
		t.Fatalf("Node 3 HTTP continuation PrepareRequest: %v", err)
	}
	if prep3.ReplayTurnState != "ts-sticky-token-v1" {
		t.Fatalf("Node 3 expected ReplayTurnState=%q, got %q", "ts-sticky-token-v1", prep3.ReplayTurnState)
	}

	reqBody := []byte(`{"model":"gpt-5.3-codex","input":[` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"run tests"}]},` +
		`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + assistantReply + `"}]},` +
		`{"type":"function_call","call_id":"call_abc_1","name":"shell","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"call_abc_1","output":"ok"}` +
		`]}`)
	spliced1 := cl.nodes[2].engine.BackfillReasoning(reqBody, acctA, clientThreadUUID)
	if !strings.Contains(string(spliced1), validFernetMsg) || !strings.Contains(string(spliced1), validFernetCall) {
		t.Fatalf("Node 3 BackfillReasoning did not splice cached encrypted_content: %s", string(spliced1))
	}
	if strings.Contains(string(spliced1), "rs_strip_me_") {
		t.Fatalf("Node 3 BackfillReasoning failed to strip outer rs_* id: %s", string(spliced1))
	}
	// Second pass on already-backfilled body MUST be 100% idempotent (no duplicate reasoning blocks!).
	spliced2 := cl.nodes[1].engine.BackfillReasoning(spliced1, acctA, clientThreadUUID)
	if strings.Count(string(spliced2), validFernetMsg) != 1 || strings.Count(string(spliced2), validFernetCall) != 1 {
		t.Fatalf("BackfillReasoning duplicated existing encrypted_content across nodes: %s", string(spliced2))
	}

	// 4. Cross-account failover detection on Node 3: Account B receives Account A's canonical 36-byte UUID!
	failoverPrep, err := cl.nodes[2].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctB,
		UserAgent:           testClusterUA,
		TelemetryEnabled:    false,
		LogicalThreadID:     clientThreadUUID,
		RawClientThreadUUID: clientThreadUUID,
		TurnID:              clientTurnUUID,
		SessionPoolSize:     4,
		TurnPoolSize:        5,
	})
	if err != nil {
		t.Fatalf("Account B failover PrepareRequest: %v", err)
	}
	if !failoverPrep.CrossAccountFailover {
		t.Fatalf("expected CrossAccountFailover=true when Account B receives Account A's thread UUID")
	}
	if failoverPrep.PoolDecision.ThreadID == clientThreadUUID {
		t.Fatalf("Account B MUST NOT pass through Account A's raw thread UUID on failover")
	}
	// Original thr:owner:<uuid36> binding to Account A MUST remain intact!
	stillOwnerPrep, err := cl.nodes[1].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctA,
		UserAgent:           testClusterUA,
		TelemetryEnabled:    false,
		LogicalThreadID:     clientThreadUUID,
		RawClientThreadUUID: clientThreadUUID,
		TurnID:              clientTurnUUID,
		SessionPoolSize:     4,
		TurnPoolSize:        5,
	})
	if err != nil {
		t.Fatalf("Account A re-check PrepareRequest: %v", err)
	}
	if stillOwnerPrep.CrossAccountFailover {
		t.Fatalf("Account A's thr:owner:<uuid36> binding was erroneously overwritten during failover check")
	}
}

func TestClusterColdStartHandshakeSingleThreadInitAndManagedBundleGating(t *testing.T) {
	ctx := context.Background()
	cl := newThreeNodeCluster(t, time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))

	const bizAcctID int64 = 301
	const teamAcctID int64 = 302
	cl.SetAccount(bizAcctID, true, "active")
	cl.SetAccount(teamAcctID, true, "active")

	const sharedThreadUUID = "019865e0-1111-7222-8333-444455556666"
	const sharedTurnUUID = "019865e0-1111-7222-9333-777788889999"

	// Fire 3 concurrent cold-start requests across Node 1, Node 2, Node 3 for Business Account 301!
	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i := range 3 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = cl.nodes[idx].engine.PrepareRequest(ctx, PrepareInput{
				AccountID:           bizAcctID,
				AccountType:         "codex_oauth",
				AccessToken:         "tok-biz-301",
				ChatGPTAccountID:    "org-biz-301",
				UserAgent:           testClusterUA,
				Originator:          "codex-tui",
				TelemetryEnabled:    true,
				LogicalThreadID:     sharedThreadUUID,
				RawClientThreadUUID: sharedThreadUUID,
				TurnID:              sharedTurnUUID,
				Model:               "gpt-5.3-codex",
				ThreadSource:        "cli",
				Fetch:               cl.FetchFunc("business", "__cf_bm=from-check; Path=/; Secure"),
			})
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent PrepareRequest[%d] error: %v", i, err)
		}
	}
	cl.FlushAll(ctx)

	// 1. Verify synchronous preflight GET /backend-api/wham/accounts/check ran ONCE via Fetch (zero audit logs!).
	fetches := cl.FetchCalls()
	if len(fetches) != 1 {
		t.Fatalf("expected exactly 1 accounts/check preflight across 3 nodes, got %d", len(fetches))
	}
	checkReq := fetches[0]
	if !strings.HasSuffix(checkReq.GetUrl(), "/backend-api/wham/accounts/check") {
		t.Fatalf("unexpected preflight URL: %s", checkReq.GetUrl())
	}
	for k, val := range checkReq.GetHeaders() {
		lk := strings.ToLower(k)
		if lk == "originator" || strings.HasPrefix(lk, "x-codex-") {
			t.Fatalf("accounts/check MUST NOT carry %q header: %v", k, val)
		}
		if lk == "user-agent" && !strings.HasPrefix(val, "codex_cli_rs/0.179.0") {
			t.Fatalf("accounts/check expected WhamUserAgent codex_cli_rs/0.179.0..., got %q", val)
		}
	}
	if len(cl.fakeHost.AccountReads) != 0 {
		t.Fatalf("expected ZERO audited Host.Account reads, got %v", cl.fakeHost.AccountReads)
	}

	// 2. Verify cold-boot companion requests and single-fire codex_thread_initialized for Account 301 ("business").
	var (
		statsigBootCount int
		modelsCount      int
		settingsCount    int
		bundleBizCount   int
		threadInitEvents []map[string]any
	)
	for _, r := range cl.SentRequests() {
		if r.AccountID != bizAcctID {
			continue
		}
		switch r.Path {
		case "/backend-api/wham/statsig/bootstrap":
			statsigBootCount++
			if _, hasOrig := r.headerCI("originator"); hasOrig {
				t.Fatalf("wham/statsig/bootstrap MUST NOT send originator header")
			}
		case "/backend-api/codex/models":
			modelsCount++
			if r.RawQuery != "client_version=0.179.0" {
				t.Fatalf("codex/models query mismatch: %q", r.RawQuery)
			}
			if orig, ok := r.headerCI("originator"); !ok || orig != "codex-tui" {
				t.Fatalf("codex/models expected originator=codex-tui, got %q", orig)
			}
			if ver, ok := r.headerCI("version"); !ok || ver != "0.179.0" {
				t.Fatalf("codex/models expected version=0.179.0 (ModelProviderInfo::to_api_provider), got %q", ver)
			}
			for hk := range r.Headers {
				if strings.HasPrefix(strings.ToLower(hk), "x-codex-") {
					t.Fatalf("codex/models MUST NOT carry %s header", hk)
				}
			}
		case "/backend-api/wham/settings/user":
			settingsCount++
			if _, hasOrig := r.headerCI("originator"); hasOrig {
				t.Fatalf("wham/settings/user MUST NOT send originator header")
			}
			if cc, _ := r.headerCI("cache-control"); cc != "no-cache, no-store" {
				t.Fatalf("wham/settings/user expected cache-control='no-cache, no-store', got %q", cc)
			}
		case "/backend-api/wham/config/bundle":
			bundleBizCount++
		case "/backend-api/codex/analytics-events/events":
			var batch struct {
				Events []map[string]any `json:"events"`
			}
			if err := json.Unmarshal(r.Body, &batch); err != nil {
				t.Fatalf("unmarshal analytics batch: %v", err)
			}
			for _, ev := range batch.Events {
				if ev["event_type"] == "codex_thread_initialized" {
					threadInitEvents = append(threadInitEvents, ev)
				}
			}
		}
	}

	if statsigBootCount != 1 || modelsCount != 1 || settingsCount != 1 || bundleBizCount != 1 {
		t.Fatalf("business cold-boot counts mismatch: statsig=%d models=%d settings=%d bundle=%d",
			statsigBootCount, modelsCount, settingsCount, bundleBizCount)
	}
	if len(threadInitEvents) != 1 {
		t.Fatalf("expected exactly 1 codex_thread_initialized across 3 concurrent nodes, got %d", len(threadInitEvents))
	}
	initParams, _ := threadInitEvents[0]["event_params"].(map[string]any)
	if initParams["thread_id"] == "" || initParams["session_id"] == "" {
		t.Fatalf("codex_thread_initialized missing thread_id/session_id: %v", initParams)
	}
	if _, hasSubType := initParams["submission_type"]; hasSubType {
		t.Fatalf("rust-v0.179.0 ThreadInitializedEventParams MUST NOT contain submission_type: %v", initParams)
	}
	if initParams["initialization_mode"] != "new" || initParams["ephemeral"] != false {
		t.Fatalf("unexpected initialization_mode/ephemeral: %v", initParams)
	}
	createdSec, _ := initParams["created_at"].(float64)
	if int64(createdSec) != cl.Clock().Unix() {
		t.Fatalf("created_at MUST be Unix seconds (%d), got %v", cl.Clock().Unix(), initParams["created_at"])
	}

	// 3. Account 302 with plan_type="team" MUST NOT trigger wham/config/bundle!
	_, err := cl.nodes[0].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:        teamAcctID,
		AccountType:      "codex_oauth",
		AccessToken:      "tok-team-302",
		ChatGPTAccountID: "org-team-302",
		UserAgent:        testClusterUA,
		TelemetryEnabled: true,
		LogicalThreadID:  "019865e0-aaaa-7bbb-8ccc-ddddeeeeffff",
		TurnID:           "019865e0-aaaa-7bbb-9ccc-111122223333",
		Model:            "gpt-5.3-codex",
		Fetch:            cl.FetchFunc("team"),
	})
	if err != nil {
		t.Fatalf("team PrepareRequest: %v", err)
	}
	cl.FlushAll(ctx)

	var teamSettings, teamBundles int
	for _, r := range cl.SentRequests() {
		if r.AccountID == teamAcctID {
			switch r.Path {
			case "/backend-api/wham/settings/user":
				teamSettings++
			case "/backend-api/wham/config/bundle":
				teamBundles++
			}
		}
	}
	if teamSettings != 1 {
		t.Fatalf("expected team account to fetch wham/settings/user once, got %d", teamSettings)
	}
	if teamBundles != 0 {
		t.Fatalf("plan_type='team' MUST NOT fetch wham/config/bundle (not in 13 managed plans), got %d", teamBundles)
	}
}

func TestClusterThreeNodeOTLPExportShutdownHandoffPeriodicRefreshAndIdleStop(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 8, 1, 14, 0, 10, 0, time.UTC)
	cl := newThreeNodeCluster(t, t0)

	const acctID int64 = 501
	cl.SetAccount(acctID, true, "active")

	// 1. In minute M0, execute 1 turn on EACH of Node 1, Node 2, Node 3!
	threadIDs := []string{
		"019865f0-0001-7000-8000-000000000001",
		"019865f0-0002-7000-8000-000000000002",
		"019865f0-0003-7000-8000-000000000003",
	}
	turnIDs := []string{
		"019865f0-0001-7000-9000-000000000011",
		"019865f0-0002-7000-9000-000000000022",
		"019865f0-0003-7000-9000-000000000033",
	}
	for i := range 3 {
		prep, err := cl.nodes[i].engine.PrepareRequest(ctx, PrepareInput{
			AccountID:           acctID,
			AccountType:         "codex_oauth",
			AccessToken:         "tok-501-secret",
			ChatGPTAccountID:    "org-501",
			UserAgent:           testClusterUA,
			Originator:          "codex-tui",
			TelemetryEnabled:    true,
			LogicalThreadID:     threadIDs[i],
			RawClientThreadUUID: threadIDs[i],
			TurnID:              turnIDs[i],
			Model:               "gpt-5.3-codex",
			ReasoningEffort:     "high",
			ReasoningSummary:    "auto",
			ThreadSource:        "cli",
			Fetch:               cl.FetchFunc("plus"),
		})
		if err != nil {
			t.Fatalf("Node %d PrepareRequest: %v", i+1, err)
		}

		obs, _ := json.Marshal(map[string]any{
			"kind":             "turn_done",
			"transport":        "ws",
			"url":              "wss://chatgpt.com/backend-api/codex/responses",
			"status":           101,
			"account_id":       acctID,
			"proxy_fp":         "direct",
			"thread_id":        prep.PoolDecision.ThreadID,
			"turn_id":          prep.PoolDecision.TurnID,
			"response_id":      "resp_m0_" + cl.nodes[i].nodeID,
			"completed_status": "completed",
			"ttft_ms":          120 + i*10,
			"duration_ms":      850 + i*50,
			"connect_ms":       25,
			"ws_timing": map[string]any{
				"overhead_ms":            8.0,
				"inference_ms":           780.0,
				"engine_iapi_ttft_ms":    95.0,
				"engine_service_ttft_ms": 90.0,
				"engine_iapi_tbt_ms":     12.0,
				"engine_service_tbt_ms":  11.0,
			},
			"usage": map[string]any{
				"input_tokens":             1000,
				"cached_input_tokens":      400,
				"cache_write_input_tokens": 0,
				"output_tokens":            250,
				"reasoning_output_tokens":  100,
				"total_tokens":             1250,
			},
			"tools": map[string]any{
				"total":                        2,
				"shell_command":                1,
				"web_search":                   1,
				"web_search_query_present":     true,
				"image_generation":             1,
				"image_revised_prompt_present": true,
			},
		})
		cl.nodes[i].engine.OnStdoutLine(obs)
	}
	cl.FlushAll(ctx)

	// Verify codex_turn_event + companion web_search/image_generation events matched rust-v0.179.0 schema!
	var turnEvents, webEvents, imgEvents int
	for _, r := range cl.SentRequests() {
		if r.Path != "/backend-api/codex/analytics-events/events" {
			continue
		}
		var batch struct {
			Events []map[string]any `json:"events"`
		}
		if err := json.Unmarshal(r.Body, &batch); err != nil {
			t.Fatalf("unmarshal analytics events: %v", err)
		}
		for _, ev := range batch.Events {
			switch ev["event_type"] {
			case "codex_turn_event":
				turnEvents++
				params, _ := ev["event_params"].(map[string]any)
				if _, bad1 := params["windows_mxc_opt_out"]; bad1 {
					t.Fatalf("0.180-alpha field windows_mxc_opt_out leaked into 0.179.0 codex_turn_event")
				}
				if _, bad2 := params["granular_approval_config"]; bad2 {
					t.Fatalf("0.180-alpha field granular_approval_config leaked into 0.179.0 codex_turn_event")
				}
				if _, nested := params["critical_path"]; nested {
					t.Fatalf("critical_path MUST be flattened at top-level in rust-v0.179.0")
				}
				if _, ok := params["critical_path_duration_ms"]; !ok {
					t.Fatalf("missing top-level critical_path_duration_ms: %v", params)
				}
				if params["service_tier"] != "default" {
					t.Fatalf("expected service_tier='default', got %v", params["service_tier"])
				}
			case "codex_web_search_event":
				webEvents++
			case "codex_image_generation_event":
				imgEvents++
			}
		}
	}
	if turnEvents != 3 || webEvents != 3 || imgEvents != 3 {
		t.Fatalf("expected 3 turn/web/image events across 3 nodes, got turn=%d web=%d img=%d", turnEvents, webEvents, imgEvents)
	}

	// 2. Advance clock to minute M1 (+65s) and trigger owner tick across all 3 nodes.
	// ONLY the single telemetry:owner:501 lock holder harvests all 3 nodes' minute-M0 shards into TWO OTLP POSTs!
	cl.ClearSentRequests()
	cl.Advance(65 * time.Second)
	cl.TickAllOwners(ctx)

	var otlpPosts []capturedAccountRequest
	for _, r := range cl.SentRequests() {
		if r.Path == "/otlp/v1/metrics" {
			otlpPosts = append(otlpPosts, r)
		}
	}
	if len(otlpPosts) != 2 {
		t.Fatalf("expected exactly 2 dual-Reader OTLP POSTs from single owner node, got %d", len(otlpPosts))
	}
	if otlpPosts[0].NodeID != otlpPosts[1].NodeID {
		t.Fatalf("both OTLP POSTs must come from the single owner node: %s vs %s", otlpPosts[0].NodeID, otlpPosts[1].NodeID)
	}
	ownerNodeID := otlpPosts[0].NodeID

	for idx, post := range otlpPosts {
		if apiKey, ok := post.headerCI("statsig-api-key"); !ok || apiKey != StatsigOTLPAPIKey {
			t.Fatalf("OTLP POST %d missing statsig-api-key: %v", idx+1, post.Headers)
		}
		for _, forbidden := range []string{"authorization", "cookie", "chatgpt-account-id", "originator"} {
			if val, has := post.headerCI(forbidden); has {
				t.Fatalf("OTLP POST %d leaked forbidden header %s=%q", idx+1, forbidden, val)
			}
		}
		if ua, has := post.headerCI("user-agent"); has && strings.Contains(ua, "codex-tui") {
			t.Fatalf("OTLP POST %d leaked TUI User-Agent %q", idx+1, ua)
		}
		bodyStr := string(post.Body)
		if !strings.Contains(bodyStr, `"codex_cli_rs"`) || !strings.Contains(bodyStr, `"Ubuntu"`) {
			t.Fatalf("OTLP POST %d missing Resource service.name=codex_cli_rs or os=Ubuntu: %s", idx+1, bodyStr)
		}
		for disabled := range statsigDisabledMetrics {
			if strings.Contains(bodyStr, `"`+disabled+`"`) {
				t.Fatalf("OTLP POST %d leaked STATSIG_DISABLED_METRICS metric %q", idx+1, disabled)
			}
		}
	}
	// POST 1 = Counter/Gauge + v1 explicit bucket histogram (count == 3 across all 3 nodes);
	// POST 2 = .v2. Base2 exponentialHistogram (count == 3 across all 3 nodes).
	if count1 := extractOTLPHistogramCount(t, otlpPosts[0].Body, "codex.turn.e2e_duration_ms", false); count1 != 3 {
		t.Fatalf("OTLP POST 1 v1 codex.turn.e2e_duration_ms expected aggregated count=3 across 3 nodes, got %d", count1)
	}
	if count2 := extractOTLPHistogramCount(t, otlpPosts[1].Body, "codex.turn.v2.e2e_duration_ms", true); count2 != 3 {
		t.Fatalf("OTLP POST 2 v2 codex.turn.v2.e2e_duration_ms expected aggregated count=3 across 3 nodes, got %d", count2)
	}

	// 3. Owner node Shutdown(ctx) zero-HTTP local shard flush & surviving node takeover!
	var ownerNode *testClusterNode
	for _, n := range cl.nodes {
		if n.nodeID == ownerNodeID {
			ownerNode = n
			break
		}
	}
	if ownerNode == nil {
		t.Fatalf("owner node %s not found", ownerNodeID)
	}

	// Record 1 turn on ownerNode in minute M1, drain obsCh into local memory via WaitAsync (NOT Flush, so shard is still un-flushed in RAM!).
	prepM1, err := ownerNode.engine.PrepareRequest(ctx, PrepareInput{
		AccountID:        acctID,
		AccountType:      "codex_oauth",
		AccessToken:      "tok-501-secret",
		ChatGPTAccountID: "org-501",
		UserAgent:        testClusterUA,
		TelemetryEnabled: true,
		LogicalThreadID:  threadIDs[0],
		TurnID:           "019865f0-0001-7000-9000-000000000099",
		Model:            "gpt-5.3-codex",
	})
	if err != nil {
		t.Fatalf("ownerNode M1 PrepareRequest: %v", err)
	}
	obsM1, _ := json.Marshal(map[string]any{
		"kind":             "turn_done",
		"transport":        "http",
		"url":              "https://chatgpt.com/backend-api/codex/responses",
		"status":           200,
		"account_id":       acctID,
		"proxy_fp":         "direct",
		"thread_id":        prepM1.PoolDecision.ThreadID,
		"turn_id":          prepM1.PoolDecision.TurnID,
		"completed_status": "completed",
		"duration_ms":      510,
	})
	ownerNode.engine.OnStdoutLine(obsM1)
	if err := ownerNode.engine.WaitAsync(ctx); err != nil {
		t.Fatalf("ownerNode WaitAsync: %v", err)
	}

	// Strictly forbid any SendAccountRequest on ownerNode during Shutdown!
	ownerNode.alive.Store(false)
	ownerNode.forbidOutbound.Store(true)
	beforeOut := ownerNode.outboundCount.Load()
	shutStart := time.Now()
	if err := ownerNode.engine.Shutdown(ctx); err != nil {
		t.Fatalf("ownerNode Shutdown failed: %v", err)
	}
	if elapsed := time.Since(shutStart); elapsed > 1500*time.Millisecond {
		t.Fatalf("ownerNode Shutdown exceeded 1.5s hard limit: %v", elapsed)
	}
	if afterOut := ownerNode.outboundCount.Load(); afterOut != beforeOut {
		t.Fatalf("ownerNode Shutdown initiated %d forbidden SendAccountRequest calls", afterOut-beforeOut)
	}
	if snap, ok := ownerNode.engine.ownerAuthSnapshot(acctID); ok || snap.AccessToken != "" {
		t.Fatalf("ownerNode retained non-zero credentials after Shutdown")
	}

	// Advance clock to minute M2 (+65s) and let the 2 surviving nodes tick -> ONE surviving node takes over and exports ownerNode's flushed M1 shard!
	cl.ClearSentRequests()
	cl.Advance(65 * time.Second)
	cl.TickAllOwners(ctx)

	var takeoverOTLP []capturedAccountRequest
	for _, r := range cl.SentRequests() {
		if r.Path == "/otlp/v1/metrics" {
			takeoverOTLP = append(takeoverOTLP, r)
		}
	}
	if len(takeoverOTLP) != 2 {
		t.Fatalf("expected surviving node takeover to export 2 OTLP POSTs for shut-down owner's shard, got %d", len(takeoverOTLP))
	}
	newOwnerID := takeoverOTLP[0].NodeID
	if newOwnerID == ownerNode.nodeID {
		t.Fatalf("shut-down node %s still exported OTLP", ownerNode.nodeID)
	}
	if count := extractOTLPHistogramCount(t, takeoverOTLP[0].Body, "codex.turn.e2e_duration_ms", false); count != 1 {
		t.Fatalf("surviving owner %s expected count=1 from shut-down owner's flushed shard, got %d", newOwnerID, count)
	}

	// Refresh live credentials on the surviving owner via a normal gateway request so periodic authenticated heartbeats run.
	var newOwner *testClusterNode
	for _, n := range cl.nodes {
		if n.nodeID == newOwnerID {
			newOwner = n
			break
		}
	}
	_, err = newOwner.engine.PrepareRequest(ctx, PrepareInput{
		AccountID:        acctID,
		AccountType:      "codex_oauth",
		AccessToken:      "tok-501-secret",
		ChatGPTAccountID: "org-501",
		UserAgent:        testClusterUA,
		TelemetryEnabled: true,
		LogicalThreadID:  threadIDs[1],
		TurnID:           "019865f0-0002-7000-9000-000000000088",
		Model:            "gpt-5.3-codex",
	})
	if err != nil {
		t.Fatalf("newOwner PrepareRequest: %v", err)
	}
	cl.FlushAll(ctx)

	// 4. Periodic 270s /codex/models refresh + 10m statsig/bootstrap + /v1/rgstr exposure flush!
	newOwner.engine.RecordStatsigExposure(acctID, "codex_ws_v2", true, "rule-42")
	cl.ClearSentRequests()
	cl.Advance(10 * time.Minute) // crosses both 270s models and 10m statsig (< 15m idle since last request!)
	cl.TickAllOwners(ctx)

	var periodicModels, periodicStatsig int
	var rgstrReqs []capturedAccountRequest
	for _, r := range cl.SentRequests() {
		switch r.Path {
		case "/backend-api/codex/models":
			periodicModels++
		case "/backend-api/wham/statsig/bootstrap":
			periodicStatsig++
		case "/v1/rgstr":
			rgstrReqs = append(rgstrReqs, r)
		}
	}
	if periodicModels != 1 || periodicStatsig != 1 {
		t.Fatalf("expected periodic models=1 and statsig=1 at +10m, got models=%d statsig=%d", periodicModels, periodicStatsig)
	}
	if len(rgstrReqs) != 1 {
		t.Fatalf("expected 1 POST /v1/rgstr for recorded exposure, got %d", len(rgstrReqs))
	}
	if rgstrReqs[0].RawQuery != "k="+StatsigClientSDKKey {
		t.Fatalf("unexpected /v1/rgstr query: %q", rgstrReqs[0].RawQuery)
	}
	if ae, _ := rgstrReqs[0].headerCI("accept-encoding"); ae != "identity" {
		t.Fatalf("expected /v1/rgstr Accept-Encoding: identity, got %q", ae)
	}
	for _, forbidden := range []string{"authorization", "cookie", "originator"} {
		if val, has := rgstrReqs[0].headerCI(forbidden); has {
			t.Fatalf("/v1/rgstr leaked forbidden header %s=%q", forbidden, val)
		}
	}

	// 5. 15m continuous idle auto-shutdown: flushes residual current-minute exposure/metric, zeroes credentials, and releases telemetry:owner:501!
	newOwner.engine.RecordStatsigExposure(acctID, "idle_final_gate", false, "rule-final")
	cl.ClearSentRequests()
	cl.Advance(16 * time.Minute) // >= 15m since newOwner.PrepareRequest
	cl.TickAllOwners(ctx)

	var finalRgstr int
	for _, r := range cl.SentRequests() {
		if r.Path == "/v1/rgstr" {
			finalRgstr++
		}
	}
	if finalRgstr != 1 {
		t.Fatalf("expected 15m idle auto-shutdown to flush residual current-minute exposure, got %d", finalRgstr)
	}
	for _, n := range cl.nodes {
		if !n.alive.Load() {
			continue
		}
		if snap, ok := n.engine.ownerAuthSnapshot(acctID); ok || snap.AccessToken != "" {
			t.Fatalf("node %s failed to zero credentials on 15m idle shutdown", n.nodeID)
		}
	}
	// Prove telemetry:owner:501 lock was released in Redis LockTable!
	probeLock, acquired, err := newOwner.host.Locks().TryAcquire(ctx, lockNameOwner(acctID), 5*time.Second)
	if err != nil || !acquired {
		t.Fatalf("expected telemetry:owner:%d lock to be released after 15m idle shutdown (acquired=%v err=%v)", acctID, acquired, err)
	}
	_ = probeLock.Release(ctx)

	// 6. Disabled account check: wake account 501 again, then mark Enabled=false -> next 270s tick drops lease with 0 /codex/models requests!
	_, err = newOwner.engine.PrepareRequest(ctx, PrepareInput{
		AccountID:        acctID,
		AccountType:      "codex_oauth",
		AccessToken:      "tok-501-secret",
		ChatGPTAccountID: "org-501",
		UserAgent:        testClusterUA,
		TelemetryEnabled: true,
		LogicalThreadID:  threadIDs[1],
		TurnID:           "019865f0-0002-7000-9000-000000000077",
		Model:            "gpt-5.3-codex",
	})
	if err != nil {
		t.Fatalf("re-wake PrepareRequest: %v", err)
	}
	cl.FlushAll(ctx)
	cl.SetAccount(acctID, false, "disabled")
	cl.ClearSentRequests()
	cl.Advance(275 * time.Second)
	cl.TickAllOwners(ctx)

	for _, r := range cl.SentRequests() {
		if r.Path == "/backend-api/codex/models" {
			t.Fatalf("disabled account MUST NOT send periodic /codex/models request")
		}
	}
	if len(cl.fakeHost.AccountReads) != 0 {
		t.Fatalf("expected ZERO audited Host.Account calls throughout entire lifecycle, got %v", cl.fakeHost.AccountReads)
	}
}

func TestEngineOfflineHostNilPureMemoryFallback(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 8, 2, 9, 0, 0, 0, time.UTC)
	eng := NewEngine(EngineConfig{
		Host:            nil, // Offline unit-test mode: pure in-memory L1 fallback!
		OfficialVersion: "0.179.0",
		Clock:           func() time.Time { return now },
	})
	defer func() {
		if err := eng.Shutdown(ctx); err != nil {
			t.Fatalf("offline Shutdown: %v", err)
		}
	}()

	const acctID int64 = 77
	const threadUUID = "01986600-1111-7222-8333-444455556666"
	const turnUUID = "01986600-1111-7222-9333-777788889999"

	prep1, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctID,
		UserAgent:           testClusterUA,
		LogicalThreadID:     threadUUID,
		RawClientThreadUUID: threadUUID,
		TurnID:              turnUUID,
		ActiveTurnAnchor:    "a1",
	})
	if err != nil {
		t.Fatalf("offline PrepareRequest: %v", err)
	}
	if prep1.PoolDecision.ThreadID != threadUUID || prep1.PoolDecision.TurnID != turnUUID {
		t.Fatalf("offline pool UUIDv7 passthrough mismatch: %+v", prep1.PoolDecision)
	}

	validFernet := "gAAAAABm1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-"
	hdrObs, _ := json.Marshal(map[string]any{
		"kind":        "headers",
		"transport":   "http",
		"url":         "https://chatgpt.com/backend-api/codex/responses",
		"status":      200,
		"account_id":  acctID,
		"proxy_fp":    "direct",
		"thread_id":   threadUUID,
		"turn_id":     turnUUID,
		"turn_state":  "offline-ts-1",
		"set_cookies": []string{"__cf_bm=offline-bm; Path=/", "__oailb=offline-lb; Path=/"},
	})
	eng.OnStdoutLine(hdrObs)

	doneObs, _ := json.Marshal(map[string]any{
		"kind":             "turn_done",
		"transport":        "http",
		"url":              "https://chatgpt.com/backend-api/codex/responses",
		"status":           200,
		"account_id":       acctID,
		"proxy_fp":         "direct",
		"thread_id":        threadUUID,
		"turn_id":          turnUUID,
		"response_id":      "resp_offline_1",
		"completed_status": "completed",
		"reasoning_items": []map[string]any{
			{
				"anchor_kind": "call_id",
				"anchor":      "call_offline_1",
				"raw_json":    `{"id":"rs_off_1","type":"reasoning","summary":[],"encrypted_content":"` + validFernet + `"}`,
			},
		},
	})
	eng.OnStdoutLine(doneObs)
	if err := eng.Flush(ctx); err != nil {
		t.Fatalf("offline Flush: %v", err)
	}

	prep2, err := eng.PrepareRequest(ctx, PrepareInput{
		AccountID:          acctID,
		UserAgent:          testClusterUA,
		LogicalThreadID:    threadUUID,
		PreviousResponseID: "resp_offline_1",
		IsToolContinuation: true,
	})
	if err != nil {
		t.Fatalf("offline continuation PrepareRequest: %v", err)
	}
	if prep2.ReplayTurnState != "offline-ts-1" || !strings.Contains(prep2.CookieHeader, "__cf_bm=offline-bm") {
		t.Fatalf("offline L1 state mismatch: ts=%q cookie=%q", prep2.ReplayTurnState, prep2.CookieHeader)
	}

	body := []byte(`{"input":[{"type":"function_call","call_id":"call_offline_1","name":"shell","arguments":"{}"}]}`)
	backfilled := eng.BackfillReasoning(body, acctID, threadUUID)
	if !strings.Contains(string(backfilled), validFernet) {
		t.Fatalf("offline BackfillReasoning missed cached item: %s", string(backfilled))
	}
}

func TestClusterModelsETagRefreshAndCompactionEvent(t *testing.T) {
	ctx := context.Background()
	cl := newThreeNodeCluster(t, time.Date(2026, 8, 2, 10, 0, 0, 0, time.UTC))
	const acctID int64 = 601
	cl.SetAccount(acctID, true, "active")

	prep, err := cl.nodes[0].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:        acctID,
		AccountType:      "codex_oauth",
		AccessToken:      "tok-601",
		ChatGPTAccountID: "org-601",
		UserAgent:        testClusterUA,
		TelemetryEnabled: true,
		LogicalThreadID:  "01986610-0001-7000-8000-000000000001",
		TurnID:           "01986610-0001-7000-9000-000000000002",
		RequestKind:      "compact",
		Model:            "gpt-5.3-codex",
		Fetch:            cl.FetchFunc("plus"),
	})
	if err != nil {
		t.Fatalf("PrepareRequest: %v", err)
	}
	cl.FlushAll(ctx)
	cl.ClearSentRequests()

	// Emit headers with a brand-new x-models-etag + turn_done for request_kind="compact".
	hdrLine, _ := json.Marshal(map[string]any{
		"kind":        "headers",
		"transport":   "http",
		"url":         "https://chatgpt.com/backend-api/codex/responses/compact",
		"status":      200,
		"account_id":  acctID,
		"proxy_fp":    "direct",
		"thread_id":   prep.PoolDecision.ThreadID,
		"turn_id":     prep.PoolDecision.TurnID,
		"models_etag": `"models-etag-v2-new"`,
	})
	cl.nodes[0].engine.OnStdoutLine(hdrLine)

	doneLine, _ := json.Marshal(map[string]any{
		"kind":             "turn_done",
		"transport":        "http",
		"url":              "https://chatgpt.com/backend-api/codex/responses/compact",
		"status":           200,
		"account_id":       acctID,
		"proxy_fp":         "direct",
		"thread_id":        prep.PoolDecision.ThreadID,
		"turn_id":          prep.PoolDecision.TurnID,
		"request_kind":     "compact",
		"completed_status": "completed",
		"duration_ms":      2500,
	})
	cl.nodes[0].engine.OnStdoutLine(doneLine)
	cl.FlushAll(ctx)

	var modelsRefreshes, compactionEvents int
	for _, r := range cl.SentRequests() {
		switch r.Path {
		case "/backend-api/codex/models":
			modelsRefreshes++
		case "/backend-api/codex/analytics-events/events":
			var batch struct {
				Events []map[string]any `json:"events"`
			}
			_ = json.Unmarshal(r.Body, &batch)
			for _, ev := range batch.Events {
				if ev["event_type"] == "codex_compaction_event" {
					compactionEvents++
				}
			}
		}
	}
	if modelsRefreshes != 1 {
		t.Fatalf("expected changed models_etag to trigger 1 async /codex/models refresh, got %d", modelsRefreshes)
	}
	if compactionEvents != 1 {
		t.Fatalf("expected request_kind='compact' turn_done to emit 1 codex_compaction_event, got %d", compactionEvents)
	}
}

func extractOTLPHistogramCount(t *testing.T, body []byte, metricName string, exponential bool) uint64 {
	t.Helper()
	var doc struct {
		ResourceMetrics []struct {
			ScopeMetrics []struct {
				Metrics []map[string]any `json:"metrics"`
			} `json:"scopeMetrics"`
		} `json:"resourceMetrics"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("unmarshal OTLP payload: %v", err)
	}
	key := "histogram"
	if exponential {
		key = "exponentialHistogram"
	}
	var total uint64
	for _, rm := range doc.ResourceMetrics {
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				if m["name"] != metricName {
					continue
				}
				h, _ := m[key].(map[string]any)
				dps, _ := h["dataPoints"].([]any)
				for _, rawDP := range dps {
					dp, _ := rawDP.(map[string]any)
					switch v := dp["count"].(type) {
					case float64:
						total += uint64(v)
					case string:
						var parsed uint64
						for _, ch := range v {
							if ch >= '0' && ch <= '9' {
								parsed = parsed*10 + uint64(ch-'0')
							}
						}
						total += parsed
					}
				}
			}
		}
	}
	return total
}

func TestClusterSixSessionsFourSlotsSingleThreadInitAndDesktopMultiAgentMetrics(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 19, 13, 0, 5, 0, time.UTC)
	cl := newThreeNodeCluster(t, t0)

	const acctID int64 = 701
	cl.SetAccount(acctID, true, "active")
	const desktopUA = "Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)"

	// 1. Run 6 concurrent logical sessions across 3 nodes sharing a 4-slot SessionSlotPool.
	logicalThreads := make([]string, 6)
	turns := make([]string, 6)
	finalThreads := make([]string, 6)
	for i := range 6 {
		logicalThreads[i] = MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + int64(i*10))
		turns[i] = MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + int64(100+i*10))
		node := cl.nodes[i%3]
		prep, err := node.engine.PrepareRequest(ctx, PrepareInput{
			AccountID:           acctID,
			AccountType:         "codex_oauth",
			AccessToken:         "tok-desktop-701",
			ChatGPTAccountID:    "org-desktop-701",
			UserAgent:           desktopUA,
			TelemetryEnabled:    true,
			LogicalThreadID:     logicalThreads[i],
			RawClientThreadUUID: logicalThreads[i],
			RawClientTurnID:     turns[i],
			TurnID:              turns[i],
			RootTurnID:          turns[i],
			ActiveTurnAnchor:    fmt.Sprintf("anc-s%d", i),
			Model:               "gpt-5.3-codex",
			SessionPoolSize:     4,
			SessionTTLMinutes:   240,
			TurnPoolSize:        10,
			TurnTTLMinutes:      10,
			Fetch:               cl.FetchFunc("plus"),
		})
		if err != nil {
			t.Fatalf("session %d PrepareRequest: %v", i, err)
		}
		finalThreads[i] = prep.PoolDecision.ThreadID
		cl.Advance(time.Millisecond)
	}
	if finalThreads[4] != finalThreads[0] || finalThreads[5] != finalThreads[1] {
		t.Fatalf("expected sessions 4/5 to share slots with sessions 0/1: %v", finalThreads)
	}

	// Emit distinct TurnState on Session 0 (Node 1) and Session 4 (Node 2) sharing finalThreads[0],
	// then verify cross-node ReplayTurnState isolation on Node 3!
	for _, idx := range []int{0, 4} {
		obsLine, _ := json.Marshal(map[string]any{
			"kind":                   "turn_done",
			"transport":              "ws",
			"url":                    "wss://chatgpt.com/backend-api/codex/responses",
			"status":                 101,
			"account_id":             acctID,
			"logical_thread_id":      logicalThreads[idx],
			"thread_id":              finalThreads[idx],
			"turn_id":                turns[idx],
			"turn_state":             fmt.Sprintf("ts-desktop-s%d", idx),
			"completed_status":       "completed",
			"has_pending_tool_calls": true,
			"duration_ms":            120,
		})
		cl.nodes[idx%3].engine.OnStdoutLine(obsLine)
	}
	cl.FlushAll(ctx)

	for _, idx := range []int{0, 4} {
		cont, err := cl.nodes[2].engine.PrepareRequest(ctx, PrepareInput{
			AccountID:          acctID,
			AccountType:        "codex_oauth",
			AccessToken:        "tok-desktop-701",
			ChatGPTAccountID:   "org-desktop-701",
			UserAgent:          desktopUA,
			TelemetryEnabled:   true,
			LogicalThreadID:    logicalThreads[idx],
			TurnID:             turns[idx],
			ActiveTurnAnchor:   fmt.Sprintf("anc-s%d", idx),
			IsToolContinuation: true,
			Model:              "gpt-5.3-codex",
			SessionPoolSize:    4,
			TurnPoolSize:       10,
		})
		if err != nil {
			t.Fatalf("Node 3 continuation session %d: %v", idx, err)
		}
		wantTS := fmt.Sprintf("ts-desktop-s%d", idx)
		if cont.ReplayTurnState != wantTS {
			t.Fatalf("Node 3 session %d ReplayTurnState = %q, want %q", idx, cont.ReplayTurnState, wantTS)
		}
	}

	// 2. Spawn a multi-agent child thread (initial turn on Node 2, follow-up turn on Node 3).
	childLogical := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 500)
	childTurn1 := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 510)
	childPrep1, err := cl.nodes[1].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctID,
		AccountType:         "codex_oauth",
		AccessToken:         "tok-desktop-701",
		ChatGPTAccountID:    "org-desktop-701",
		UserAgent:           desktopUA,
		TelemetryEnabled:    true,
		LogicalThreadID:     childLogical,
		RawClientThreadUUID: childLogical,
		ParentThreadID:      logicalThreads[0],
		RawClientTurnID:     childTurn1,
		TurnID:              childTurn1,
		RootTurnID:          turns[0],
		ParentTurnID:        turns[0],
		IsSubagent:          true,
		Subagent:            "collab_spawn",
		ThreadSource:        "subagent",
		Model:               "gpt-5.3-codex",
		SessionPoolSize:     4,
		TurnPoolSize:        10,
	})
	if err != nil {
		t.Fatalf("child initial PrepareRequest: %v", err)
	}
	childDone1, _ := json.Marshal(map[string]any{
		"kind":              "turn_done",
		"transport":         "ws",
		"url":               "wss://chatgpt.com/backend-api/codex/responses",
		"status":            101,
		"account_id":        acctID,
		"logical_thread_id": childLogical,
		"thread_id":         childPrep1.PoolDecision.ThreadID,
		"turn_id":           childPrep1.PoolDecision.TurnID,
		"completed_status":  "completed",
		"duration_ms":       200,
	})
	cl.nodes[1].engine.OnStdoutLine(childDone1)
	cl.FlushAll(ctx)

	childTurn2 := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 600)
	childPrep2, err := cl.nodes[2].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctID,
		AccountType:         "codex_oauth",
		AccessToken:         "tok-desktop-701",
		ChatGPTAccountID:    "org-desktop-701",
		UserAgent:           desktopUA,
		TelemetryEnabled:    true,
		LogicalThreadID:     childLogical,
		RawClientThreadUUID: childLogical,
		ParentThreadID:      logicalThreads[0],
		RawClientTurnID:     childTurn2,
		TurnID:              childTurn2,
		RootTurnID:          turns[0],
		ParentTurnID:        turns[0],
		IsSubagent:          true,
		Subagent:            "collab_spawn",
		ThreadSource:        "subagent",
		Model:               "gpt-5.3-codex",
		SessionPoolSize:     4,
		TurnPoolSize:        10,
	})
	if err != nil {
		t.Fatalf("child follow-up PrepareRequest: %v", err)
	}
	childDone2, _ := json.Marshal(map[string]any{
		"kind":              "turn_done",
		"transport":         "ws",
		"url":               "wss://chatgpt.com/backend-api/codex/responses",
		"status":            101,
		"account_id":        acctID,
		"logical_thread_id": childLogical,
		"thread_id":         childPrep2.PoolDecision.ThreadID,
		"turn_id":           childPrep2.PoolDecision.TurnID,
		"completed_status":  "completed",
		"duration_ms":       180,
	})
	cl.nodes[2].engine.OnStdoutLine(childDone2)
	cl.FlushAll(ctx)

	// Verify codex_thread_initialized fired strictly ONCE per unique outbound finalThreadID (4 slots total, NOT 7!),
	// and carried Codex Desktop app_server_client metadata (rpc_transport="stdio", client_version="26.1215.22330").
	initByThread := make(map[string]int)
	for _, r := range cl.SentRequests() {
		if r.AccountID != acctID || r.Path != "/backend-api/codex/analytics-events/events" {
			continue
		}
		for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
			if ev.Get("event_type").Str == "codex_thread_initialized" {
				tid := ev.Get("event_params.thread_id").Str
				initByThread[tid]++
			}
			asc := ev.Get("event_params.app_server_client")
			wantRPC := "stdio"
			if ev.Get("event_type").Str == "codex_thread_initialized" && ev.Get("event_params.subagent_source").Type == gjson.String {
				wantRPC = "in_process"
			}
			if asc.Get("product_client_id").Str != "Codex Desktop" ||
				asc.Get("client_name").Str != "Codex Desktop" ||
				asc.Get("client_version").Str != "26.1215.22330" ||
				asc.Get("rpc_transport").Str != wantRPC {
				t.Fatalf("unexpected Codex Desktop app_server_client in %s (want rpc=%s): %s", ev.Get("event_type").Str, wantRPC, asc.Raw)
			}
		}
	}
	if len(initByThread) != 4 {
		t.Fatalf("expected codex_thread_initialized for exact 4 pooled finalThreadIDs, got %d: %+v", len(initByThread), initByThread)
	}
	for tid, cnt := range initByThread {
		if cnt != 1 {
			t.Fatalf("outbound finalThreadID %q fired codex_thread_initialized %d times (must be 1)", tid, cnt)
		}
	}

	// Advance to minute M1 and harvest OTLP shards across all 3 nodes -> verify codex_desktop originator
	// and multi-agent counters codex.multi_agent.spawned (1) & codex.multi_agent.turn.lifecycle (4: initial+follow_up * started+completed).
	cl.ClearSentRequests()
	cl.Advance(65 * time.Second)
	cl.TickAllOwners(ctx)

	var v1OTLP []byte
	for _, r := range cl.SentRequests() {
		if r.Path == "/otlp/v1/metrics" && strings.Contains(string(r.Body), "codex.multi_agent.spawned") {
			v1OTLP = r.Body
			break
		}
	}
	if len(v1OTLP) == 0 {
		t.Fatalf("missing OTLP POST 1 carrying codex.multi_agent.spawned")
	}
	if !strings.Contains(string(v1OTLP), `"codex_desktop"`) || strings.Contains(string(v1OTLP), `"Codex_Desktop"`) {
		t.Fatalf("expected normalized originator=codex_desktop in OTLP payload: %s", v1OTLP)
	}
	if spawnedCnt := extractOTLPCounterSum(t, v1OTLP, "codex.multi_agent.spawned"); spawnedCnt != 1 {
		t.Fatalf("codex.multi_agent.spawned sum = %d, want 1", spawnedCnt)
	}
	if lifecycleCnt := extractOTLPCounterSum(t, v1OTLP, "codex.multi_agent.turn.lifecycle"); lifecycleCnt != 4 {
		t.Fatalf("codex.multi_agent.turn.lifecycle sum = %d, want 4 (initial/follow_up x started/completed)", lifecycleCnt)
	}
}

func TestClusterCrossNodeModelsETagWakeupIdle2hReactivationAnd401NoResurrect(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	cl := newThreeNodeCluster(t, t0)

	const acctID int64 = 801
	cl.SetAccount(acctID, true, "active")

	// 1. Cold-boot Business account on Node 1 (Node 1 acquires telemetry:owner:801),
	// and also touch Node 3 so Node 3 spawns a standby worker.
	thr1 := MintUUIDv7WithMinTs(cl.Clock().UnixMilli())
	turn1 := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 10)
	_, err := cl.nodes[0].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctID,
		AccountType:         "codex_oauth",
		AccessToken:         "tok-biz-801",
		ChatGPTAccountID:    "org-biz-801",
		UserAgent:           testClusterUA,
		TelemetryEnabled:    true,
		LogicalThreadID:     thr1,
		RawClientThreadUUID: thr1,
		RawClientTurnID:     turn1,
		TurnID:              turn1,
		RootTurnID:          turn1,
		Model:               "gpt-5.3-codex",
		Fetch:               cl.FetchFunc("business"),
	})
	if err != nil {
		t.Fatalf("Node 1 cold-boot PrepareRequest: %v", err)
	}
	cl.FlushAll(ctx)

	_, err = cl.nodes[2].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:        acctID,
		AccountType:      "codex_oauth",
		AccessToken:      "tok-biz-801",
		ChatGPTAccountID: "org-biz-801",
		UserAgent:        testClusterUA,
		TelemetryEnabled: true,
		LogicalThreadID:  thr1,
		TurnID:           turn1,
		Model:            "gpt-5.3-codex",
	})
	if err != nil {
		t.Fatalf("Node 3 standby PrepareRequest: %v", err)
	}
	cl.FlushAll(ctx)

	countHandshakes := func() (statsig, models, settings, bundle int) {
		for _, r := range cl.SentRequests() {
			if r.AccountID != acctID {
				continue
			}
			switch r.Path {
			case "/backend-api/wham/statsig/bootstrap":
				statsig++
			case "/backend-api/codex/models":
				models++
			case "/backend-api/wham/settings/user":
				settings++
			case "/backend-api/wham/config/bundle":
				bundle++
			}
		}
		return
	}
	if s, m, u, b := countHandshakes(); s != 1 || m != 1 || u != 1 || b != 1 {
		t.Fatalf("initial cold-boot counts = (%d,%d,%d,%d), want (1,1,1,1)", s, m, u, b)
	}

	// 2. Cross-node x-models-etag wakeup: Node 2 (non-owner!) observes a changed models_etag ->
	// broadcasts BroadcastEventModelsETag -> immediately wakes owner Node 1 to fetch /codex/models!
	cl.ClearSentRequests()
	etagObsOnNode2, _ := json.Marshal(map[string]any{
		"kind":        "headers",
		"transport":   "http",
		"url":         "https://chatgpt.com/backend-api/codex/responses",
		"status":      200,
		"account_id":  acctID,
		"proxy_fp":    "direct",
		"thread_id":   thr1,
		"turn_id":     turn1,
		"models_etag": `"cross-node-etag-v99"`,
	})
	cl.nodes[1].engine.OnStdoutLine(etagObsOnNode2)
	cl.FlushAll(ctx)

	var modelsFromOwner int
	for _, r := range cl.SentRequests() {
		if r.AccountID == acctID && r.Path == "/backend-api/codex/models" {
			modelsFromOwner++
			if r.NodeID != "node-1" {
				t.Fatalf("expected owner node-1 to execute cross-node etag /codex/models fetch, got %s", r.NodeID)
			}
		}
	}
	if modelsFromOwner != 1 {
		t.Fatalf("expected cross-node BroadcastEventModelsETag to wake owner node-1 once, got %d", modelsFromOwner)
	}

	// 3. RequestKind == "test" (even without Ephemeral=true) MUST skip session pool, ThreadMeta,
	// codex_thread_initialized, codex_turn_event, and OTel metrics!
	cl.ClearSentRequests()
	testThr := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 200)
	testTurn := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 210)
	testPrep, err := cl.nodes[1].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctID,
		AccountType:         "codex_oauth",
		AccessToken:         "tok-biz-801",
		ChatGPTAccountID:    "org-biz-801",
		UserAgent:           testClusterUA,
		TelemetryEnabled:    true,
		RequestKind:         "test",
		LogicalThreadID:     testThr,
		RawClientThreadUUID: testThr,
		TurnID:              testTurn,
		Model:               "gpt-5.3-codex",
	})
	if err != nil {
		t.Fatalf("RequestKind=test PrepareRequest: %v", err)
	}
	if testPrep.PoolDecision.SessionPooled || testPrep.PoolDecision.TurnPooled {
		t.Fatalf("RequestKind=test must not consume SessionPool/TurnPool slots: %+v", testPrep.PoolDecision)
	}
	testDone, _ := json.Marshal(map[string]any{
		"kind":             "turn_done",
		"transport":        "http",
		"url":              "https://chatgpt.com/backend-api/codex/responses",
		"status":           200,
		"account_id":       acctID,
		"thread_id":        testThr,
		"turn_id":          testTurn,
		"request_kind":     "test",
		"completed_status": "completed",
		"duration_ms":      100,
	})
	cl.nodes[1].engine.OnStdoutLine(testDone)
	cl.FlushAll(ctx)
	if got := cl.SentRequests(); len(got) != 0 {
		t.Fatalf("RequestKind=test emitted forbidden telemetry requests: %+v", got)
	}

	// 4. Advance 16m (>= 15m idle) -> owner shuts down, resets boot markers (keeping PlanType/ModelsETag/StatsigUser),
	// and broadcasts L1 sync across nodes. Then advance 2 HOURS and send a new request on Node 2 ->
	// MUST re-run accounts/check + ALL 4 cold-boot handshakes (including wham/settings/user)!
	cl.Advance(16 * time.Minute)
	cl.TickAllOwners(ctx)

	rawReset, found, err := cl.nodes[1].host.KV().Get(ctx, Namespace, keyClientState(acctID))
	if err != nil || !found {
		t.Fatalf("expected reset ClientState in KV: found=%v err=%v", found, err)
	}
	var resetSt ClientState
	if err := json.Unmarshal(rawReset, &resetSt); err != nil {
		t.Fatalf("unmarshal reset ClientState: %v", err)
	}
	if resetSt.BootedAtMs != 0 || resetSt.LastActiveMs != 0 || resetSt.SettingsFetched ||
		resetSt.LastStatsigMs != 0 || resetSt.LastModelsMs != 0 || resetSt.LastBundleMs != 0 {
		t.Fatalf("15m idle shutdown failed to clear boot markers: %+v", resetSt)
	}
	if resetSt.PlanType != "business" || resetSt.ModelsETag != `"cross-node-etag-v99"` {
		t.Fatalf("15m idle shutdown lost preserved PlanType/ModelsETag: %+v", resetSt)
	}

	cl.Advance(2 * time.Hour)
	cl.ClearSentRequests()
	fetchesBefore2h := len(cl.FetchCalls())
	thrAfter2h := MintUUIDv7WithMinTs(cl.Clock().UnixMilli())
	turnAfter2h := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 10)
	_, err = cl.nodes[1].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctID,
		AccountType:         "codex_oauth",
		AccessToken:         "tok-biz-801-fresh",
		ChatGPTAccountID:    "org-biz-801",
		UserAgent:           testClusterUA,
		TelemetryEnabled:    true,
		LogicalThreadID:     thrAfter2h,
		RawClientThreadUUID: thrAfter2h,
		RawClientTurnID:     turnAfter2h,
		TurnID:              turnAfter2h,
		RootTurnID:          turnAfter2h,
		Model:               "gpt-5.3-codex",
		Fetch:               cl.FetchFunc("business"),
	})
	if err != nil {
		t.Fatalf("post-2h PrepareRequest on Node 2: %v", err)
	}
	// Also touch Node 1 so Node 1 has a standby worker when we test 401 below.
	_, _ = cl.nodes[0].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:        acctID,
		AccountType:      "codex_oauth",
		AccessToken:      "tok-biz-801-fresh",
		ChatGPTAccountID: "org-biz-801",
		UserAgent:        testClusterUA,
		TelemetryEnabled: true,
		LogicalThreadID:  thrAfter2h,
		TurnID:           turnAfter2h,
		Model:            "gpt-5.3-codex",
	})
	cl.FlushAll(ctx)

	if len(cl.FetchCalls())-fetchesBefore2h != 1 {
		t.Fatalf("expected post-2h reactivation to re-run accounts/check preflight once, got %d", len(cl.FetchCalls())-fetchesBefore2h)
	}
	if s, m, u, b := countHandshakes(); s != 1 || m != 1 || u != 1 || b != 1 {
		t.Fatalf("post-2h reactivation cold-boot counts = (%d,%d,%d,%d), want full (1,1,1,1) including settings/user", s, m, u, b)
	}

	// 5a. Foreground 401 observed on Node 3 (while Node 2 holds owner and Node 1 is standby!)
	// MUST terminate ALL owner & standby workers across the cluster and NEVER resurrect on 10s/270s ticks!
	obs401, _ := json.Marshal(map[string]any{
		"kind":       "headers",
		"transport":  "http",
		"url":        "https://chatgpt.com/backend-api/codex/responses",
		"status":     401,
		"account_id": acctID,
		"proxy_fp":   "direct",
		"thread_id":  thrAfter2h,
		"turn_id":    turnAfter2h,
	})
	cl.nodes[2].engine.OnStdoutLine(obs401)
	cl.FlushAll(ctx)

	for _, n := range cl.nodes {
		if snap, held := n.engine.ownerAuthSnapshot(acctID); held || snap.AccessToken != "" {
			t.Fatalf("%s retained owner/credentials after foreground 401", n.nodeID)
		}
	}
	probeLk, acquired, err := cl.nodes[0].host.Locks().TryAcquire(ctx, lockNameOwner(acctID), 5*time.Second)
	if err != nil || !acquired {
		t.Fatalf("expected telemetry:owner:%d released after foreground 401 (acquired=%v err=%v)", acctID, acquired, err)
	}
	_ = probeLk.Release(ctx)

	cl.ClearSentRequests()
	for range 3 {
		cl.Advance(10 * time.Second)
		cl.TickAllOwners(ctx)
	}
	cl.Advance(5 * time.Minute)
	cl.TickAllOwners(ctx)
	if got := cl.SentRequests(); len(got) != 0 {
		t.Fatalf("owner resurrected after foreground 401 on subsequent ticks: %+v", got)
	}

	// 5b. Background heartbeat 401 (on /codex/models refresh): wake account 802 across Node 1 (owner) & Node 2 (standby),
	// then make /codex/models return 401 -> MUST immediately close stopCh and never resurrect on subsequent ticks!
	const acctBG401 int64 = 802
	cl.SetAccount(acctBG401, true, "active")
	bgThr := MintUUIDv7WithMinTs(cl.Clock().UnixMilli())
	bgTurn := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 10)
	for _, idx := range []int{0, 1} {
		_, err := cl.nodes[idx].engine.PrepareRequest(ctx, PrepareInput{
			AccountID:        acctBG401,
			AccountType:      "codex_oauth",
			AccessToken:      "tok-802",
			ChatGPTAccountID: "org-802",
			UserAgent:        testClusterUA,
			TelemetryEnabled: true,
			LogicalThreadID:  bgThr,
			TurnID:           bgTurn,
			Model:            "gpt-5.3-codex",
			Fetch:            cl.FetchFunc("plus"),
		})
		if err != nil {
			t.Fatalf("acct 802 node %d PrepareRequest: %v", idx+1, err)
		}
	}
	cl.FlushAll(ctx)

	cl.mu.Lock()
	cl.handler = func(rec capturedAccountRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if rec.AccountID == acctBG401 && rec.Path == "/backend-api/codex/models" {
			return &pluginv1.ExecutionHTTPResponse{Status: 401, Body: []byte(`{"detail":"unauthorized"}`)}, nil
		}
		return defaultClusterUpstreamHandler(rec), nil
	}
	cl.mu.Unlock()

	cl.ClearSentRequests()
	cl.Advance(275 * time.Second)
	cl.TickAllOwners(ctx)
	cl.FlushAll(ctx)

	cl.ClearSentRequests()
	for range 3 {
		cl.Advance(10 * time.Second)
		cl.TickAllOwners(ctx)
	}
	cl.Advance(10 * time.Minute)
	cl.TickAllOwners(ctx)
	for _, r := range cl.SentRequests() {
		if r.AccountID == acctBG401 {
			t.Fatalf("acct 802 owner resurrected after background 401: %+v", r)
		}
	}
}

func extractOTLPCounterSum(t *testing.T, body []byte, metricName string) int64 {
	t.Helper()
	var total int64
	for _, rm := range gjson.GetBytes(body, "resourceMetrics").Array() {
		for _, sm := range rm.Get("scopeMetrics").Array() {
			for _, m := range sm.Get("metrics").Array() {
				if m.Get("name").Str != metricName {
					continue
				}
				for _, dp := range m.Get("sum.dataPoints").Array() {
					if v, err := strconv.ParseInt(dp.Get("asInt").Str, 10, 64); err == nil {
						total += v
					} else {
						total += dp.Get("asInt").Int()
					}
				}
			}
		}
	}
	return total
}

func TestClusterOwnerPicksUpRefreshedTokenOnTrafficSwitchToNodeBAndCleansUpAuthKV(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 19, 16, 0, 0, 0, time.UTC)
	cl := newThreeNodeCluster(t, t0)

	const acctID int64 = 901
	cl.SetAccount(acctID, true, "active")

	// 1. Traffic initially hits Node 1 with tok-901-v1 -> Node 1 acquires telemetry:owner:901.
	// Also touch Node 3 once with tok-901-v1 so Node 3 is a standby worker (holding NO token in RAM).
	thr1 := MintUUIDv7WithMinTs(cl.Clock().UnixMilli())
	turn1 := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 10)
	_, err := cl.nodes[0].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctID,
		AccountType:         "codex_oauth",
		AccessToken:         "tok-901-v1",
		ChatGPTAccountID:    "org-901",
		UserAgent:           testClusterUA,
		TelemetryEnabled:    true,
		LogicalThreadID:     thr1,
		RawClientThreadUUID: thr1,
		TurnID:              turn1,
		Model:               "gpt-5.3-codex",
		Fetch:               cl.FetchFunc("plus"),
	})
	if err != nil {
		t.Fatalf("Node 1 initial PrepareRequest: %v", err)
	}
	_, err = cl.nodes[2].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:        acctID,
		AccountType:      "codex_oauth",
		AccessToken:      "tok-901-v1",
		ChatGPTAccountID: "org-901",
		UserAgent:        testClusterUA,
		TelemetryEnabled: true,
		LogicalThreadID:  thr1,
		TurnID:           turn1,
		Model:            "gpt-5.3-codex",
	})
	if err != nil {
		t.Fatalf("Node 3 standby PrepareRequest: %v", err)
	}
	cl.FlushAll(ctx)

	if snap, held := cl.nodes[0].engine.ownerAuthSnapshot(acctID); !held || snap.AccessToken != "tok-901-v1" {
		t.Fatalf("expected Node 1 to hold owner with tok-901-v1, got held=%v token=%q", held, snap.AccessToken)
	}
	if snap, held := cl.nodes[2].engine.ownerAuthSnapshot(acctID); held || snap.AccessToken != "" {
		t.Fatalf("expected non-owner Node 3 to keep RAM token zeroed, got held=%v token=%q", held, snap.AccessToken)
	}

	// 2. Subsequent traffic switches 100% to Node 2, where Core refreshed the OAuth token to tok-901-v2.
	// Upstream now strictly rejects tok-901-v1 with 401 Unauthorized!
	cl.mu.Lock()
	cl.handler = func(rec capturedAccountRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if rec.AccountID == acctID {
			if authHdr, hasAuth := rec.headerCI("authorization"); hasAuth && authHdr != "Bearer tok-901-v2" {
				return &pluginv1.ExecutionHTTPResponse{Status: 401, Body: []byte(`{"detail":"expired token v1"}`)}, nil
			}
		}
		return defaultClusterUpstreamHandler(rec), nil
	}
	cl.mu.Unlock()

	cl.Advance(30 * time.Second)
	turn2 := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 20)
	_, err = cl.nodes[1].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:        acctID,
		AccountType:      "codex_oauth",
		AccessToken:      "tok-901-v2",
		ChatGPTAccountID: "org-901",
		UserAgent:        testClusterUA,
		TelemetryEnabled: true,
		LogicalThreadID:  thr1,
		TurnID:           turn2,
		Model:            "gpt-5.3-codex",
	})
	if err != nil {
		t.Fatalf("Node 2 rotated-token PrepareRequest: %v", err)
	}
	cl.FlushAll(ctx)

	// Node 1 MUST immediately have tok-901-v2 via BroadcastEventClientStateSync on cli:auth:901!
	if snap, held := cl.nodes[0].engine.ownerAuthSnapshot(acctID); !held || snap.AccessToken != "tok-901-v2" {
		t.Fatalf("expected Owner Node 1 to pick up tok-901-v2 immediately from Node 2 traffic, got held=%v token=%q", held, snap.AccessToken)
	}

	// 3. Advance 10m (crossing 270s /codex/models and 10m /wham/statsig/bootstrap, < 15m idle) ->
	// Owner Node 1 sends BOTH authenticated heartbeats using tok-901-v2 with ZERO 401 errors!
	cl.ClearSentRequests()
	cl.Advance(10 * time.Minute)
	cl.TickAllOwners(ctx)

	var modelsOK, statsigOK int
	for _, r := range cl.SentRequests() {
		if r.AccountID != acctID {
			continue
		}
		switch r.Path {
		case "/backend-api/codex/models":
			if got, _ := r.headerCI("authorization"); got != "Bearer tok-901-v2" {
				t.Fatalf("Owner %s sent /codex/models with stale auth %q", r.NodeID, got)
			}
			modelsOK++
		case "/backend-api/wham/statsig/bootstrap":
			if got, _ := r.headerCI("authorization"); got != "Bearer tok-901-v2" {
				t.Fatalf("Owner %s sent /wham/statsig/bootstrap with stale auth %q", r.NodeID, got)
			}
			statsigOK++
		}
	}
	if modelsOK != 1 || statsigOK != 1 {
		t.Fatalf("expected models=1 and statsig=1 with rotated tok-901-v2 on Owner Node 1, got models=%d statsig=%d", modelsOK, statsigOK)
	}

	// 4. Refresh activity on Node 2, then shut down Owner Node 1 with zero further traffic!
	// Surviving standby Node 2/3 takes over telemetry:owner:901, hydrates tok-901-v2 from Redis cli:auth:901,
	// and runs the next 270s /codex/models refresh seamlessly without needing a new gateway request!
	turn3 := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 30)
	_, err = cl.nodes[1].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:        acctID,
		AccountType:      "codex_oauth",
		AccessToken:      "tok-901-v2",
		ChatGPTAccountID: "org-901",
		UserAgent:        testClusterUA,
		TelemetryEnabled: true,
		LogicalThreadID:  thr1,
		TurnID:           turn3,
		Model:            "gpt-5.3-codex",
	})
	if err != nil {
		t.Fatalf("Node 2 pre-failover PrepareRequest: %v", err)
	}
	cl.FlushAll(ctx)

	cl.nodes[0].alive.Store(false)
	if err := cl.nodes[0].engine.Shutdown(ctx); err != nil {
		t.Fatalf("Node 1 Shutdown: %v", err)
	}

	cl.ClearSentRequests()
	cl.Advance(5 * time.Minute) // crosses 270s models interval, still < 15m idle!
	cl.TickAllOwners(ctx)

	var failoverModels int
	for _, r := range cl.SentRequests() {
		if r.AccountID == acctID && r.Path == "/backend-api/codex/models" {
			if r.NodeID == "node-1" {
				t.Fatalf("shut-down node-1 sent /codex/models")
			}
			if got, _ := r.headerCI("authorization"); got != "Bearer tok-901-v2" {
				t.Fatalf("takeover owner %s sent /codex/models with wrong auth %q", r.NodeID, got)
			}
			failoverModels++
		}
	}
	if failoverModels != 1 {
		t.Fatalf("expected surviving takeover owner to load tok-901-v2 from Redis cli:auth and refresh /codex/models once, got %d", failoverModels)
	}

	// 5. Advance 16m (>= 15m continuous idle) -> cli:auth:901 MUST be deleted from Redis KV and zeroed on all nodes!
	cl.Advance(16 * time.Minute)
	cl.TickAllOwners(ctx)

	if rawAuth, found, err := cl.nodes[1].host.KV().Get(ctx, Namespace, keyClientAuth(acctID)); err != nil || found || len(rawAuth) > 0 {
		t.Fatalf("expected cli:auth:%d deleted from Redis KV after 15m idle shutdown (found=%v len=%d err=%v)", acctID, found, len(rawAuth), err)
	}
	for _, n := range cl.nodes {
		if !n.alive.Load() {
			continue
		}
		if rawL1, ok := n.engine.store.getL1(keyClientAuth(acctID)); ok || len(rawL1) > 0 {
			t.Fatalf("node %s retained cli:auth:%d in L1 after 15m idle shutdown", n.nodeID, acctID)
		}
	}
	if len(cl.fakeHost.AccountReads) != 0 {
		t.Fatalf("expected ZERO audited Host.Account calls, got %v", cl.fakeHost.AccountReads)
	}
}

func TestClusterCrossNodeMultiFlushAndLateMinuteShardExactCount(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 19, 17, 0, 10, 0, time.UTC)
	cl := newThreeNodeCluster(t, t0)

	const acctID int64 = 902
	cl.SetAccount(acctID, true, "active")
	thr := MintUUIDv7WithMinTs(cl.Clock().UnixMilli())

	emitTurnOnNode := func(nodeIdx int, suffix string) {
		turnID := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + int64(len(suffix)))
		prep, err := cl.nodes[nodeIdx].engine.PrepareRequest(ctx, PrepareInput{
			AccountID:        acctID,
			AccountType:      "codex_oauth",
			AccessToken:      "tok-902",
			ChatGPTAccountID: "org-902",
			UserAgent:        testClusterUA,
			TelemetryEnabled: true,
			LogicalThreadID:  thr,
			TurnID:           turnID,
			Model:            "gpt-5.3-codex",
			Fetch:            cl.FetchFunc("plus"),
		})
		if err != nil {
			t.Fatalf("node %d PrepareRequest(%s): %v", nodeIdx+1, suffix, err)
		}
		obs, _ := json.Marshal(map[string]any{
			"kind":             "turn_done",
			"transport":        "http",
			"url":              "https://chatgpt.com/backend-api/codex/responses",
			"status":           200,
			"account_id":       acctID,
			"proxy_fp":         "direct",
			"thread_id":        prep.PoolDecision.ThreadID,
			"turn_id":          prep.PoolDecision.TurnID,
			"response_id":      "resp_" + suffix,
			"completed_status": "completed",
			"duration_ms":      400,
		})
		cl.nodes[nodeIdx].engine.OnStdoutLine(obs)
	}

	// 1. In minute M0, emit 1 turn on Node 1 (owner) and TWO separately flushed batches on Node 2!
	// CAS merge must combine Node 2's two flushes (1 + 1 = 2) instead of overwriting or losing the first flush.
	emitTurnOnNode(0, "m0_n1_a")
	emitTurnOnNode(1, "m0_n2_a")
	cl.FlushAll(ctx)

	cl.Advance(5 * time.Second) // still inside M0!
	emitTurnOnNode(1, "m0_n2_b")
	cl.FlushAll(ctx)

	// Harvest M0 at M1 (+60s): total count across Node 1 (1) + Node 2 (2) MUST equal 3.
	cl.ClearSentRequests()
	cl.Advance(60 * time.Second)
	m1Time := cl.Clock()
	m0Time := m1Time.Add(-30 * time.Second)
	cl.TickAllOwners(ctx)

	var firstHarvestCount uint64
	for _, r := range cl.SentRequests() {
		if r.AccountID == acctID && r.Path == "/otlp/v1/metrics" {
			firstHarvestCount += extractOTLPHistogramCount(t, r.Body, "codex.turn.e2e_duration_ms", false)
		}
	}
	if firstHarvestCount != 3 {
		t.Fatalf("M0 harvest count = %d, want 3 (1 from Node 1 + 2 CAS-merged flushes from Node 2)", firstHarvestCount)
	}

	// 2. Simulate a late/clock-skewed metric arriving on Node 2 for already-harvested minute M0,
	// plus 1 normal turn on Node 3 in M1. Because Node 2 drained its M0 RAM accumulator on flush,
	// flushing the late M0 delta writes ONLY count=1 (NOT 2+1=3!).
	persona := ResolvePersona(testClusterUA, DefaultOriginator, "0.179.0")
	dur300 := int64(300)
	cl.nodes[1].engine.recordShardMutation(acctID, m0Time, func(sh *OtelMinuteShard) {
		sh.RecordTurnMetrics(persona, "gpt-5.3-codex", false, BridgeWireObservation{
			Kind:            ObsKindTurnDone,
			Status:          200,
			AccountID:       acctID,
			CompletedStatus: "completed",
			DurationMs:      &dur300,
		}, m0Time.UnixNano())
	})
	emitTurnOnNode(2, "m1_n3_a")
	cl.FlushAll(ctx)

	// Advance to M2 (+65s) and harvest -> MUST export exact count = 2 (1 late M0 on Node 2 + 1 M1 on Node 3), NEVER 4!
	cl.ClearSentRequests()
	cl.Advance(65 * time.Second)
	cl.TickAllOwners(ctx)

	var secondHarvestCount uint64
	for _, r := range cl.SentRequests() {
		if r.AccountID == acctID && r.Path == "/otlp/v1/metrics" {
			secondHarvestCount += extractOTLPHistogramCount(t, r.Body, "codex.turn.e2e_duration_ms", false)
		}
	}
	if secondHarvestCount != 2 {
		t.Fatalf("second harvest count = %d, want exact 2 (1 late M0 delta + 1 M1 turn, zero double-count)", secondHarvestCount)
	}
}

func TestClusterStaleToken401Foreground403Retry200AndWSFrozenTokenGuard(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 19, 18, 0, 0, 0, time.UTC)
	cl := newThreeNodeCluster(t, t0)

	const acctID int64 = 950
	cl.SetAccount(acctID, true, "active")

	assertZeroPlaintextAuthInL1 := func(step string) {
		t.Helper()
		for _, n := range cl.nodes {
			if raw, ok := n.engine.store.getL1(keyClientAuth(acctID)); ok || len(raw) > 0 {
				t.Fatalf("[%s] node %s cached plaintext cli:auth in L1 (%d bytes)", step, n.nodeID, len(raw))
			}
		}
	}

	// 1. Cold-boot on Node 1 with tok-v1 (Node 1 holds owner) + standby on Node 3.
	thr := MintUUIDv7WithMinTs(cl.Clock().UnixMilli())
	turn1 := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 10)
	_, err := cl.nodes[0].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctID,
		AccountType:         "codex_oauth",
		AccessToken:         "tok-v1",
		ChatGPTAccountID:    "org-950",
		UserAgent:           testClusterUA,
		TelemetryEnabled:    true,
		LogicalThreadID:     thr,
		RawClientThreadUUID: thr,
		TurnID:              turn1,
		Model:               "gpt-5.3-codex",
		Fetch:               cl.FetchFunc("plus"),
	})
	if err != nil {
		t.Fatalf("Node 1 PrepareRequest(tok-v1): %v", err)
	}
	_, err = cl.nodes[2].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:        acctID,
		AccountType:      "codex_oauth",
		AccessToken:      "tok-v1",
		ChatGPTAccountID: "org-950",
		UserAgent:        testClusterUA,
		TelemetryEnabled: true,
		LogicalThreadID:  thr,
		TurnID:           turn1,
		Model:            "gpt-5.3-codex",
	})
	if err != nil {
		t.Fatalf("Node 3 standby PrepareRequest(tok-v1): %v", err)
	}
	cl.FlushAll(ctx)
	assertZeroPlaintextAuthInL1("after initial cold-boot")

	// 2. Simulate in-flight background heartbeat race (P1-1):
	//    When Owner Node 1 fires /codex/models with stale tok-v1, Node 2 concurrently rotates cli:auth to tok-v2
	//    BEFORE upstream returns 401 AND emits CLI stdout {"kind":"headers","status":401} on Node 1!
	//    Owner MUST NOT self-destruct; it must reload tok-v2 and succeed on the next tick.
	cl.mu.Lock()
	rotatedDuringInflight := false
	cl.handler = func(rec capturedAccountRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if rec.AccountID == acctID && rec.Path == "/backend-api/codex/models" {
			authHdr, _ := rec.headerCI("authorization")
			if authHdr == "Bearer tok-v1" && !rotatedDuringInflight {
				rotatedDuringInflight = true
				// Peer Node 2 writes fresh tok-v2 into KV while Node 1's tok-v1 heartbeat is in flight.
				turnRot := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 20)
				_, prepErr := cl.nodes[1].engine.PrepareRequest(ctx, PrepareInput{
					AccountID:        acctID,
					AccountType:      "codex_oauth",
					AccessToken:      "tok-v2",
					ChatGPTAccountID: "org-950",
					UserAgent:        testClusterUA,
					TelemetryEnabled: true,
					LogicalThreadID:  thr,
					TurnID:           turnRot,
					Model:            "gpt-5.3-codex",
				})
				if prepErr != nil {
					t.Errorf("concurrent Node 2 PrepareRequest(tok-v2): %v", prepErr)
				}
				// Also simulate sub2api-codex-cli emitting its passive stdout observation for this background 401!
				bgObs401, _ := json.Marshal(map[string]any{
					"kind":         "headers",
					"transport":    "http",
					"url":          "https://chatgpt.com/backend-api/codex/models?client_version=0.179.0",
					"status":       401,
					"account_id":   acctID,
					"request_kind": "models",
				})
				cl.nodes[0].engine.OnStdoutLine(bgObs401)
				return &pluginv1.ExecutionHTTPResponse{Status: 401, Body: []byte(`{"detail":"stale tok-v1"}`)}, nil
			}
		}
		return defaultClusterUpstreamHandler(rec), nil
	}
	cl.mu.Unlock()

	// Temporarily restore Node 1's w.auth to tok-v1 right before tick to force the stale in-flight 401 race.
	cl.nodes[0].engine.updateHeldOwnerAuth(acctID, accountAuthSnapshot{
		AccessToken:      "tok-v1",
		ChatGPTAccountID: "org-950",
		Persona:          ResolvePersona(testClusterUA, DefaultOriginator, "0.179.0"),
	})
	cl.Advance(275 * time.Second)
	cl.TickAllOwners(ctx)
	cl.FlushAll(ctx)
	assertZeroPlaintextAuthInL1("after stale-token background 401 race")

	if !rotatedDuringInflight {
		t.Fatal("expected stale-token 401 race handler to trigger")
	}
	if snap, held := cl.nodes[0].engine.ownerAuthSnapshot(acctID); !held || snap.AccessToken != "tok-v2" {
		t.Fatalf("Owner Node 1 falsely aborted or failed to reload tok-v2: held=%v token=%q", held, snap.AccessToken)
	}

	// 3. Persistent WebSocket subsequent frame (`WebSocket: true`, `PreviousResponseID != ""`) carrying
	//    frozen stale `s.pacct` tok-v1 on Node 1 AND Node 3 MUST NOT overwrite `cli:auth` (tok-v2) or Owner `w.auth`!
	wsTurn := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 30)
	for _, idx := range []int{0, 2} {
		_, err := cl.nodes[idx].engine.PrepareRequest(ctx, PrepareInput{
			AccountID:          acctID,
			AccountType:        "codex_oauth",
			AccessToken:        "tok-v1", // frozen stale s.pacct token!
			ChatGPTAccountID:   "org-950",
			UserAgent:          testClusterUA,
			TelemetryEnabled:   true,
			WebSocket:          true,
			PreviousResponseID: "resp_ws_prev_1",
			LogicalThreadID:    thr,
			TurnID:             wsTurn,
			Model:              "gpt-5.3-codex",
		})
		if err != nil {
			t.Fatalf("WS frozen-token PrepareRequest on node %d: %v", idx+1, err)
		}
	}
	cl.FlushAll(ctx)
	assertZeroPlaintextAuthInL1("after WS frozen-token continuation")

	if snap, held := cl.nodes[0].engine.ownerAuthSnapshot(acctID); !held || snap.AccessToken != "tok-v2" {
		t.Fatalf("WS frozen tok-v1 overwrote Owner w.auth: held=%v token=%q", held, snap.AccessToken)
	}
	rawKVAuth, found, err := cl.nodes[1].host.KV().Get(ctx, Namespace, keyClientAuth(acctID))
	if err != nil || !found {
		t.Fatalf("expected cli:auth in KV: found=%v err=%v", found, err)
	}
	var storedAuth accountAuthSnapshot
	if err := json.Unmarshal(rawKVAuth, &storedAuth); err != nil || storedAuth.AccessToken != "tok-v2" {
		t.Fatalf("WS frozen tok-v1 polluted Redis cli:auth: got %q (err=%v)", storedAuth.AccessToken, err)
	}

	// 4. Foreground 403 (e.g. model_not_found) MUST NOT abort owner or wipe cli:auth!
	obs403, _ := json.Marshal(map[string]any{
		"kind":       "headers",
		"transport":  "http",
		"url":        "https://chatgpt.com/backend-api/codex/responses",
		"status":     403,
		"account_id": acctID,
		"thread_id":  thr,
		"turn_id":    wsTurn,
	})
	cl.nodes[1].engine.OnStdoutLine(obs403)
	cl.FlushAll(ctx)
	if snap, held := cl.nodes[0].engine.ownerAuthSnapshot(acctID); !held || snap.AccessToken != "tok-v2" {
		t.Fatalf("foreground 403 falsely aborted owner: held=%v token=%q", held, snap.AccessToken)
	}

	// 5. Foreground 401 -> Core Refresh -> immediate retry 200 on same turn (P1-1 single-step prev chain):
	//    Attempt 1 prepares turnRetry with tok-v2; Core gets 401, refreshes to tok-v3, and calls PrepareRequest
	//    again for turnRetry with tok-v3 BEFORE Attempt 1's delayed stdout headers(401) arrives!
	//    - Attempt 1's headers(401) must bind to prev (tok-v2), see cli:auth is already tok-v3, and NOT abort owner;
	//    - Attempt 2's turn_done(200) must still find the active tok-v3 turn record and emit codex_turn_event!
	cl.ClearSentRequests()
	turnRetry := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 40)
	prepAttempt1, err := cl.nodes[1].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:        acctID,
		AccountType:      "codex_oauth",
		AccessToken:      "tok-v2",
		ChatGPTAccountID: "org-950",
		UserAgent:        testClusterUA,
		TelemetryEnabled: true,
		LogicalThreadID:  thr,
		TurnID:           turnRetry,
		Model:            "gpt-5.3-codex",
	})
	if err != nil {
		t.Fatalf("Attempt 1 PrepareRequest(tok-v2): %v", err)
	}
	prepAttempt2, err := cl.nodes[1].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:        acctID,
		AccountType:      "codex_oauth",
		AccessToken:      "tok-v3",
		ChatGPTAccountID: "org-950",
		UserAgent:        testClusterUA,
		TelemetryEnabled: true,
		LogicalThreadID:  thr,
		TurnID:           prepAttempt1.PoolDecision.TurnID,
		Model:            "gpt-5.3-codex",
	})
	if err != nil {
		t.Fatalf("Attempt 2 retry PrepareRequest(tok-v3): %v", err)
	}
	cl.FlushAll(ctx)

	delayedAttempt1Obs401, _ := json.Marshal(map[string]any{
		"kind":       "headers",
		"transport":  "http",
		"url":        "https://chatgpt.com/backend-api/codex/responses",
		"status":     401,
		"account_id": acctID,
		"thread_id":  prepAttempt1.PoolDecision.ThreadID,
		"turn_id":    prepAttempt1.PoolDecision.TurnID,
	})
	cl.nodes[1].engine.OnStdoutLine(delayedAttempt1Obs401)
	cl.FlushAll(ctx)

	if snap, held := cl.nodes[0].engine.ownerAuthSnapshot(acctID); !held || snap.AccessToken != "tok-v3" {
		t.Fatalf("delayed Attempt 1 401 falsely aborted owner after refresh to tok-v3: held=%v token=%q", held, snap.AccessToken)
	}

	attempt2Done200, _ := json.Marshal(map[string]any{
		"kind":             "turn_done",
		"transport":        "http",
		"url":              "https://chatgpt.com/backend-api/codex/responses",
		"status":           200,
		"account_id":       acctID,
		"thread_id":        prepAttempt2.PoolDecision.ThreadID,
		"turn_id":          prepAttempt2.PoolDecision.TurnID,
		"response_id":      "resp_retry_ok",
		"completed_status": "completed",
		"duration_ms":      250,
	})
	cl.nodes[1].engine.OnStdoutLine(attempt2Done200)
	cl.FlushAll(ctx)
	assertZeroPlaintextAuthInL1("after retry 200 turn_done")

	var sawRetryTurnEvent bool
	for _, r := range cl.SentRequests() {
		if r.AccountID == acctID && r.Path == "/backend-api/codex/analytics-events/events" {
			for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
				if ev.Get("event_type").Str == "codex_turn_event" &&
					ev.Get("event_params.turn_id").Str == prepAttempt2.PoolDecision.TurnID {
					sawRetryTurnEvent = true
					if gotAuth, _ := r.headerCI("authorization"); gotAuth != "Bearer tok-v3" {
						t.Fatalf("retry codex_turn_event used stale token %q, want Bearer tok-v3", gotAuth)
					}
				}
			}
		}
	}
	if !sawRetryTurnEvent {
		t.Fatal("Attempt 2 retry turn_done(200) failed to emit codex_turn_event (activeTurnRecord prematurely consumed by 401)")
	}
}

func TestClusterWS426FallbackPreservesCookiesTurnStateAndTurnRecord(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 19, 19, 0, 0, 0, time.UTC)
	cl := newThreeNodeCluster(t, t0)

	const acctID int64 = 951
	cl.SetAccount(acctID, true, "active")

	thr := MintUUIDv7WithMinTs(cl.Clock().UnixMilli())
	turn1 := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + 10)
	prep1, err := cl.nodes[0].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:           acctID,
		AccountType:         "codex_oauth",
		AccessToken:         "tok-951",
		ChatGPTAccountID:    "org-951",
		UserAgent:           testClusterUA,
		TelemetryEnabled:    true,
		WebSocket:           true,
		LogicalThreadID:     thr,
		RawClientThreadUUID: thr,
		TurnID:              turn1,
		Model:               "gpt-5.3-codex",
		Fetch:               cl.FetchFunc("plus"),
	})
	if err != nil {
		t.Fatalf("turn1 PrepareRequest: %v", err)
	}
	// Seed sticky TurnState + __cflb cookie from step 1 of a multi-step tool turn.
	done1, _ := json.Marshal(map[string]any{
		"kind":                   "turn_done",
		"transport":              "http",
		"url":                    "https://chatgpt.com/backend-api/codex/responses",
		"status":                 200,
		"account_id":             acctID,
		"proxy_fp":               "direct",
		"thread_id":              prep1.PoolDecision.ThreadID,
		"turn_id":                prep1.PoolDecision.TurnID,
		"turn_state":             "ts-sticky-v1",
		"response_id":            "resp_1",
		"has_pending_tool_calls": true,
		"set_cookies":            []string{"__cflb=cflb-seed; Path=/; Domain=chatgpt.com; HttpOnly; Secure"},
		"completed_status":       "completed",
		"duration_ms":            120,
	})
	cl.nodes[0].engine.OnStdoutLine(done1)
	cl.FlushAll(ctx)

	// Step 2 (tool continuation of the same turn) attempts WebSocket first, hits 426 Upgrade Required
	// with a new __oailb Set-Cookie, then falls back to HTTP POST /responses (200 OK)!
	cl.ClearSentRequests()
	prep2, err := cl.nodes[0].engine.PrepareRequest(ctx, PrepareInput{
		AccountID:          acctID,
		AccountType:        "codex_oauth",
		AccessToken:        "tok-951",
		ChatGPTAccountID:   "org-951",
		UserAgent:          testClusterUA,
		TelemetryEnabled:   true,
		WebSocket:          true,
		IsToolContinuation: true,
		PreviousResponseID: "resp_1",
		LogicalThreadID:    thr,
		TurnID:             prep1.PoolDecision.TurnID,
		Model:              "gpt-5.3-codex",
	})
	if err != nil {
		t.Fatalf("turn2 PrepareRequest: %v", err)
	}
	if prep2.ReplayTurnState != "ts-sticky-v1" {
		t.Fatalf("expected turn2 ReplayTurnState=ts-sticky-v1, got %q", prep2.ReplayTurnState)
	}

	ws426, _ := json.Marshal(map[string]any{
		"kind":        "headers",
		"transport":   "ws",
		"url":         "wss://chatgpt.com/backend-api/codex/responses",
		"status":      426,
		"account_id":  acctID,
		"proxy_fp":    "direct",
		"thread_id":   prep2.PoolDecision.ThreadID,
		"turn_id":     prep2.PoolDecision.TurnID,
		"set_cookies": []string{"__oailb=oailb-from-426; Path=/; Secure"},
	})
	cl.nodes[0].engine.OnStdoutLine(ws426)
	cl.FlushAll(ctx)

	// Verify BOTH __cflb (from turn 1) and __oailb (from WS 426) are present (NOT evicted!)
	// and TurnState in ThreadMeta was NOT wiped by WS 426!
	rawCookies, okCookies := cl.nodes[0].engine.store.getL1(keyCookies(acctID, "direct"))
	if !okCookies {
		t.Fatal("missing CookieJar in L1 after WS 426")
	}
	var jarAfter426 CookieJar
	if err := json.Unmarshal(rawCookies, &jarAfter426); err != nil {
		t.Fatalf("unmarshal CookieJar: %v", err)
	}
	if jarAfter426.Cookies["__cflb"] != "cflb-seed" || jarAfter426.Cookies["__oailb"] != "oailb-from-426" {
		t.Fatalf("WS 426 evicted or missed load-balancer cookies: got %+v", jarAfter426.Cookies)
	}
	rawMeta, okMeta := cl.nodes[0].engine.store.getL1(keyThreadMeta(acctID, thr))
	if !okMeta {
		t.Fatal("missing ThreadMeta in L1 after WS 426")
	}
	var metaAfter426 ThreadMeta
	_ = json.Unmarshal(rawMeta, &metaAfter426)
	if metaAfter426.TurnState != "ts-sticky-v1" || metaAfter426.LastStepFailed {
		t.Fatalf("WS 426 corrupted ThreadMeta TurnState/LastStepFailed: %+v", metaAfter426)
	}

	// Now HTTP fallback finishes with 200 OK -> activeTurnRecord must still be intact and emit codex_turn_event!
	httpFallbackDone, _ := json.Marshal(map[string]any{
		"kind":             "turn_done",
		"transport":        "http",
		"url":              "https://chatgpt.com/backend-api/codex/responses",
		"status":           200,
		"account_id":       acctID,
		"proxy_fp":         "direct",
		"thread_id":        prep2.PoolDecision.ThreadID,
		"turn_id":          prep2.PoolDecision.TurnID,
		"turn_state":       "ts-sticky-v2",
		"response_id":      "resp_2",
		"completed_status": "completed",
		"duration_ms":      190,
	})
	cl.nodes[0].engine.OnStdoutLine(httpFallbackDone)
	cl.FlushAll(ctx)

	var turn2Events int
	for _, r := range cl.SentRequests() {
		if r.AccountID == acctID && r.Path == "/backend-api/codex/analytics-events/events" {
			for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
				if ev.Get("event_type").Str == "codex_turn_event" &&
					ev.Get("event_params.turn_id").Str == prep2.PoolDecision.TurnID {
					turn2Events++
				}
			}
		}
	}
	if turn2Events != 1 {
		t.Fatalf("expected 1 codex_turn_event after WS 426 -> HTTP 200 fallback, got %d", turn2Events)
	}
}

func TestClusterConcurrentPoolCASBroadcastDirtyClearAndShardCASRollback(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 19, 20, 0, 10, 0, time.UTC)
	cl := newThreeNodeCluster(t, t0)

	const acctID int64 = 952
	cl.SetAccount(acctID, true, "active")

	// 1. Race 4 concurrent logical threads across all 3 nodes simultaneously into resolveAccountPools (MaxSlots=4).
	//    Pure KVCompareAndSwap must assign 4 distinct outbound SessionSlotPool ThreadIDs with zero lost updates!
	logicals := make([]string, 4)
	for i := range logicals {
		logicals[i] = MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + int64(i*10))
	}
	outboundSet := make([]string, 4)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			node := cl.nodes[idx%len(cl.nodes)]
			turnID := MintUUIDv7WithMinTs(cl.Clock().UnixMilli() + int64(100+idx))
			prep, err := node.engine.PrepareRequest(ctx, PrepareInput{
				AccountID:        acctID,
				AccountType:      "codex_oauth",
				AccessToken:      "tok-952",
				ChatGPTAccountID: "org-952",
				UserAgent:        testClusterUA,
				TelemetryEnabled: true,
				LogicalThreadID:  logicals[idx],
				TurnID:           turnID,
				Model:            "gpt-5.3-codex",
				Fetch:            cl.FetchFunc("plus"),
			})
			if err != nil {
				t.Errorf("concurrent PrepareRequest %d: %v", idx, err)
				return
			}
			outboundSet[idx] = prep.PoolDecision.ThreadID
		}(i)
	}
	wg.Wait()
	cl.FlushAll(ctx)

	uniqueSlots := map[string]bool{}
	for _, tid := range outboundSet {
		if tid != "" {
			uniqueSlots[tid] = true
		}
	}
	if len(uniqueSlots) != 4 {
		t.Fatalf("expected 4 distinct SessionSlotPool outbound ThreadIDs under concurrent CAS, got %d (%v)", len(uniqueSlots), outboundSet)
	}

	// 2. Verify handleBroadcast(non-empty payload) clears dirty on peer node so flushDirty does NOT clobber newer broadcast!
	staleKey := "thr:test:dirty-clear"
	cl.nodes[1].engine.store.stageDirty(staleKey, []byte(`{"v":"stale"}`), TTLThreadMeta)
	cl.nodes[0].engine.store.publishState(ctx, BroadcastEventClientStateSync, staleKey, []byte(`{"v":"fresh"}`), TTLThreadMeta)
	if err := cl.nodes[0].host.KV().Set(ctx, Namespace, staleKey, []byte(`{"v":"fresh"}`), TTLThreadMeta); err != nil {
		t.Fatalf("KV.Set fresh: %v", err)
	}
	// Flushing Node 2 must NOT overwrite KV back to {"v":"stale"}!
	if err := cl.nodes[1].engine.store.flushDirty(ctx); err != nil {
		t.Fatalf("Node 2 flushDirty: %v", err)
	}
	if gotRaw, ok, _ := cl.nodes[0].host.KV().Get(ctx, Namespace, staleKey); !ok || string(gotRaw) != `{"v":"fresh"}` {
		t.Fatalf("Node 2 flushDirty overwrote newer peer broadcast in KV: got %s", gotRaw)
	}

	// 3. Force 9 consecutive CAS conflicts on Node 2's OTLP shard flush (P2-1):
	//    flushLocalShardsAndDirty MUST return errShardCASExhausted and roll the delta back into RAM,
	//    so once CAS contention clears, the next flush + harvest exports the exact count with 0 lost data!
	persona := ResolvePersona(testClusterUA, DefaultOriginator, "0.179.0")
	dur150 := int64(150)
	now := cl.Clock()
	cl.nodes[1].engine.recordShardMutation(acctID, now, func(sh *OtelMinuteShard) {
		sh.RecordTurnMetrics(persona, "gpt-5.3-codex", false, BridgeWireObservation{
			Kind:            ObsKindTurnDone,
			Status:          200,
			AccountID:       acctID,
			CompletedStatus: "completed",
			DurationMs:      &dur150,
		}, now.UnixNano())
	})

	cl.nodes[1].host.kv.casMu.Lock()
	cl.nodes[1].host.kv.casOverride = func(ns, key string, _ pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error, bool) {
		if strings.HasPrefix(key, "otel:shard:") {
			return pluginsdk.KVCASResult{Swapped: false, Found: true, Current: []byte(`{}`)}, nil, true
		}
		return pluginsdk.KVCASResult{}, nil, false
	}
	cl.nodes[1].host.kv.casMu.Unlock()

	if err := cl.nodes[1].engine.flushLocalShardsAndDirty(ctx); err == nil {
		t.Fatal("expected flushLocalShardsAndDirty to return error on 9 consecutive shard CAS conflicts")
	}

	// Remove CAS conflict override, flush again, advance +65s, and verify exact count == 5 (4 initial turns + 1 rolled-back turn)!
	cl.nodes[1].host.kv.casMu.Lock()
	cl.nodes[1].host.kv.casOverride = nil
	cl.nodes[1].host.kv.casMu.Unlock()

	if err := cl.nodes[1].engine.flushLocalShardsAndDirty(ctx); err != nil {
		t.Fatalf("retry flushLocalShardsAndDirty after CAS contention cleared: %v", err)
	}
	cl.ClearSentRequests()
	cl.Advance(65 * time.Second)
	cl.TickAllOwners(ctx)

	var harvested uint64
	for _, r := range cl.SentRequests() {
		if r.AccountID == acctID && r.Path == "/otlp/v1/metrics" {
			harvested += extractOTLPHistogramCount(t, r.Body, "codex.turn.e2e_duration_ms", false)
		}
	}
	// Note: the 4 initial PrepareRequests didn't emit turn_done, so only the 1 rolled-back RecordTurnMetrics was recorded!
	if harvested != 1 {
		t.Fatalf("harvested count after shard CAS rollback = %d, want exact 1 (zero data loss)", harvested)
	}
}
