package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// codexStateKV is the Redis prefix of the codex helper's shared state: the
// plugin's KV (grpcruntime kvPrefix), namespace "hs" (plugins/codex
// statesvc.go).
const codexStateKV = "plugin:kv:codex:hs:"

// TestCodexCrossNodeSharedState runs two core nodes on one PostgreSQL and
// one Redis, each with its own codex plugin and sub2api-codex-cli, and
// alternates one conversation of one account between them: the helper's
// per-account state (session and turn pools, Cloudflare cookies,
// turn_state) is the cluster's, so the upstream sees one client. With the
// state store failing, requests fail closed and the account is not blamed.
func TestCodexCrossNodeSharedState(t *testing.T) {
	db := testutil.DB(t)
	mr := miniredis.RunT(t)
	up := newMockCodexWireUpstream(t)
	t.Setenv("SSL_CERT_FILE", up.caPEM)

	builtinDir, trustKey := codexWireBuiltin(t)
	const (
		adminEmail = "admin@codex-xnode.test"
		adminPass  = "Codex-XNode-Admin-Pass-123!"
	)
	nodes := []*codexWireCore{
		startCodexWireCore(t, db, mr, builtinDir, trustKey, "codex-xnode-1", adminEmail, adminPass),
		startCodexWireCore(t, db, mr, builtinDir, trustKey, "codex-xnode-2", adminEmail, adminPass),
	}
	api := nodes[0].admin()
	adminID := api.login()

	// The account goes through a proxy: only then are its cookies shared
	// (a direct account's egress differs per node).
	prxURL, err := url.Parse(up.prxSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	prxPort, _ := strconv.Atoi(prxURL.Port())
	proxyID := api.mustOK(http.MethodPost, "/proxies", map[string]any{
		"name": "codex-xnode-proxy", "protocol": "http", "host": prxURL.Hostname(), "port": prxPort,
	}).Get("id").Int()
	groupID := api.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-xnode-grp", "description": "cross-node", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()
	const accessToken = "at-xnode"
	accountID := api.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "codex-xnode-acct", "plugin_key": "codex", "type": "codex_oauth",
		"group_ids": []int64{groupID}, "proxy_id": proxyID, "priority": 10, "max_concurrency": 10, "schedulable": true,
		"credentials": map[string]any{"access_token": accessToken, "refresh_token": "rt-xnode", "chatgpt_account_id": "acct-wire-1"},
	}).Get("id").Int()
	api.mustOK(http.MethodPost, "/prices", map[string]any{"model": "gpt-6-sol", "mode": "expression", "expression": "p*2 + c*10", "note": "cross-node"})
	api.mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", adminID), map[string]any{
		"amount": "100", "credit": true, "note": "seed",
	}, "Idempotency-Key", "codex-xnode-seed")
	apiKey := api.mustOK(http.MethodPost, "/me/api-keys", map[string]any{"name": "codex-xnode-key", "group_id": groupID}).Get("key").String()

	// send posts a non-streaming /v1/responses of the conversation to node
	// i and returns the status, the answer and the upstream request it
	// caused (nil when none).
	send := func(i int, input []any) (int, []byte, *recordedCodexWireCall) {
		t.Helper()
		before := len(up.allCalls()["responses"])
		raw, _ := json.Marshal(map[string]any{"model": "gpt-6-sol", "input": input, "stream": false, "prompt_cache_key": "pck-xnode"})
		req, _ := http.NewRequest(http.MethodPost, nodes[i].baseURL+"/v1/responses", bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := nodes[i].cli.Do(req)
		if err != nil {
			t.Fatalf("node %d /v1/responses: %v", i+1, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		calls := up.allCalls()["responses"]
		switch len(calls) - before {
		case 0:
			return resp.StatusCode, body, nil
		case 1:
			return resp.StatusCode, body, &calls[len(calls)-1]
		default:
			t.Fatalf("node %d: one gateway request caused %d upstream requests", i+1, len(calls)-before)
			return 0, nil, nil
		}
	}
	user := func(text string) map[string]any {
		return map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": text}}}
	}
	// waitState waits until a shared state entry of family (pool, ck, ts)
	// holds want: the helper saves cookies and turn_state off the response
	// path, after the answer.
	waitState := func(family, want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			for _, k := range mr.Keys() {
				if v, err := mr.Get(k); err == nil && strings.HasPrefix(k, codexStateKV+family+":") && strings.Contains(v, want) {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("no shared %s entry holding %q; keys %v", family, want, mr.Keys())
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	type sent struct {
		node int
		call recordedCodexWireCall
		idx  int // the mock's 1-based /responses index
	}
	var calls []sent
	ok := func(i int, input []any) sent {
		t.Helper()
		status, body, call := send(i, input)
		if status != http.StatusOK || call == nil {
			t.Fatalf("node %d: HTTP %d %s; node log:\n%s", i+1, status, body, nodes[i].log)
		}
		s := sent{node: i, call: *call, idx: len(up.allCalls()["responses"])}
		calls = append(calls, s)
		return s
	}

	// Turn 1 on node 1; its tool call continues on node 2; then ten more
	// user turns alternate between the nodes (five each, enough for either
	// node's own pool of five root turns).
	turn1 := ok(0, []any{user("cross-node turn 1")})
	waitState("ck", codexWireAffinity(turn1.idx))
	waitState("ts", codexWireTurnState(turn1.idx))
	cont := ok(1, []any{
		user("cross-node turn 1"),
		map[string]any{"type": "function_call", "call_id": "call_xnode_1", "name": "shell", "arguments": `{"command":["ls"]}`},
		map[string]any{"type": "function_call_output", "call_id": "call_xnode_1", "output": "README.md"},
	})
	for k := 2; k <= 11; k++ {
		waitState("ck", codexWireAffinity(calls[len(calls)-1].idx))
		ok(k%2, []any{user(fmt.Sprintf("cross-node turn %d", k))})
	}

	// ① One conversation: the same thread, session and prompt cache key on
	// both nodes.
	first := calls[0].call
	for _, c := range calls {
		h, b := c.call.Headers, gjson.ParseBytes(c.call.Body)
		if h.Get("Thread-Id") == "" || h.Get("Thread-Id") != first.Headers.Get("Thread-Id") ||
			h.Get("Session-Id") != first.Headers.Get("Session-Id") ||
			b.Get("prompt_cache_key").String() == "" || b.Get("prompt_cache_key").String() != gjson.GetBytes(first.Body, "prompt_cache_key").String() {
			t.Fatalf("node %d request %d left with thread-id %q session-id %q prompt_cache_key %q; the first had %q %q %q", c.node+1, c.idx,
				h.Get("Thread-Id"), h.Get("Session-Id"), b.Get("prompt_cache_key").String(),
				first.Headers.Get("Thread-Id"), first.Headers.Get("Session-Id"), gjson.GetBytes(first.Body, "prompt_cache_key").String())
		}
	}

	// ② Eleven user turns within the ten-minute window, on two nodes: at
	// most five new root turns (root_turn_id == turn_id) in all.
	turnMeta := func(c recordedCodexWireCall) gjson.Result {
		return gjson.Parse(c.Headers.Get("X-Codex-Turn-Metadata"))
	}
	roots := map[string]bool{}
	for _, c := range calls {
		tm := turnMeta(c.call)
		if tm.Get("turn_id").String() == "" {
			t.Fatalf("request %d: turn metadata without turn_id: %s", c.idx, tm.Raw)
		}
		if tm.Get("root_turn_id").String() == tm.Get("turn_id").String() {
			roots[tm.Get("root_turn_id").String()] = true
		}
	}
	if len(roots) == 0 || len(roots) > 5 {
		t.Fatalf("%d new root turns over both nodes, want 1..5", len(roots))
	}
	// The tool continuation on node 2 kept turn 1's ids.
	if a, b := turnMeta(turn1.call), turnMeta(cont.call); a.Get("turn_id").String() != b.Get("turn_id").String() ||
		a.Get("root_turn_id").String() != b.Get("root_turn_id").String() {
		t.Fatalf("the continuation on node 2 has turn %s root %s, turn 1 on node 1 had %s %s",
			b.Get("turn_id"), b.Get("root_turn_id"), a.Get("turn_id"), a.Get("root_turn_id"))
	}

	// ③ The cookies one node received go out on the other node's next
	// request: Cloudflare's and the load balancer's affinity.
	for n := 1; n < len(calls); n++ {
		prev, c := calls[n-1], calls[n]
		cookie := c.call.Headers.Get("Cookie")
		if prev.node == c.node || !strings.Contains(cookie, "__cf_bm=cf_bm_"+accessToken) ||
			!strings.Contains(cookie, "__oailb="+codexWireAffinity(prev.idx)) {
			t.Fatalf("node %d request %d: Cookie %q, want node %d's __cf_bm and __oailb=%s", c.node+1, c.idx, cookie, prev.node+1, codexWireAffinity(prev.idx))
		}
	}
	if got := first.Headers.Get("Cookie"); got != "" {
		t.Fatalf("the first request had cookies: %q", got)
	}

	// ④ The tool continuation on node 2 replays node 1's turn state; a new
	// user turn replays none.
	if got := cont.call.Headers.Get("X-Codex-Turn-State"); got != codexWireTurnState(turn1.idx) {
		t.Fatalf("continuation on node 2: x-codex-turn-state %q, want node 1's %q", got, codexWireTurnState(turn1.idx))
	}
	for _, c := range calls {
		if c.idx != cont.idx && c.call.Headers.Get("X-Codex-Turn-State") != "" {
			t.Fatalf("user turn %d replayed x-codex-turn-state %q", c.idx, c.call.Headers.Get("X-Codex-Turn-State"))
		}
	}

	// ⑤ No internal header reached the upstream.
	for _, c := range calls {
		for k := range c.call.Headers {
			if strings.HasPrefix(strings.ToLower(k), "x-sub2api") {
				t.Fatalf("request %d carried %s upstream", c.idx, k)
			}
		}
	}

	// ⑥ The state store fails (the account's slot table is not a string
	// any more, so the store's compare-and-swap errors): both nodes refuse
	// before sending, and the account is neither cooled down nor disabled.
	// Only the slot table `pool:<sha>:t2` will do: reads of a non-string key
	// (MGET) return nil and route writes (SET) overwrite it, so a broken
	// route key `pool:<sha>:r2:*` fails nothing.
	var poolKey string
	for _, k := range mr.Keys() {
		if strings.HasPrefix(k, codexStateKV+"pool:") && strings.HasSuffix(k, ":t2") {
			poolKey = k
		}
	}
	if poolKey == "" {
		t.Fatalf("no shared slot table; keys %v", mr.Keys())
	}
	saved, err := mr.Get(poolKey)
	if err != nil {
		t.Fatal(err)
	}
	mr.Del(poolKey)
	mr.HSet(poolKey, "broken", "1")
	for i := range nodes {
		status, body, call := send(i, []any{user(fmt.Sprintf("store down on node %d", i+1))})
		if status < 500 || call != nil {
			t.Fatalf("node %d with the store failing: HTTP %d %s, sent upstream %v", i+1, status, body, call != nil)
		}
	}
	// Both failures are on record as the helper's local state refusal.
	for deadline := time.Now().Add(15 * time.Second); ; {
		refused := 0
		for _, it := range api.mustOK(http.MethodGet, fmt.Sprintf("/usage?user_id=%d&page_size=50", adminID), nil).Array() {
			if !it.Get("success").Bool() && strings.Contains(it.Get("error_message").String(), core.BridgeLocalStatePrefix) {
				refused++
			}
		}
		if refused == len(nodes) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d usage records of a local state refusal, want %d", refused, len(nodes))
		}
		time.Sleep(100 * time.Millisecond)
	}
	acct := api.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", accountID), nil)
	if acct.Get("status").String() != "active" || acct.Get("status_reason").String() != "" || acct.Get("cooldown_until").Type != gjson.Null {
		t.Fatalf("after the store failed the account is %s (cooldown_until %s): %s", acct.Get("status"), acct.Get("cooldown_until").Raw, acct.Raw)
	}
	// The store back: both nodes serve again from the saved state.
	mr.Del(poolKey)
	if err := mr.Set(poolKey, saved); err != nil {
		t.Fatal(err)
	}
	for i := range nodes {
		if status, body, call := send(i, []any{user(fmt.Sprintf("store back on node %d", i+1))}); status != http.StatusOK || call == nil {
			t.Fatalf("node %d with the store back: HTTP %d %s", i+1, status, body)
		}
	}
}
