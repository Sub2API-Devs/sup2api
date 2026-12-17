package e2e

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

// codexStateKV is the Redis prefix of sub2api-codex-cli's shared state: the
// codex plugin's KV, namespace "hs" (plugins/codex statesvc.go).
const codexStateKV = "plugin:kv:codex:hs:"

// AC 46: the codex helper's per-account state is the cluster's (thread
// #63). One conversation of one proxied codex account alternates between
// node-1 and node-2:
//
//   - both nodes send the same thread-id, session-id and prompt_cache_key;
//   - eleven user turns within ten minutes make at most five new root turns
//     (root_turn_id == turn_id) over both nodes;
//   - the __cf_bm and __oailb cookies one node got go out on the other
//     node's next request;
//   - a tool continuation on node-2 replays node-1's x-codex-turn-state;
//   - no x-sub2api-* header reaches the upstream;
//   - with the state store failing, both nodes refuse before sending and
//     the account is neither cooled down nor disabled.
//
// The mock's HTTP Codex answers name their request id in the cookies and
// the turn state (mock-upstream codex.go).
func TestAC46_CodexSharedState(t *testing.T) {
	e := Setup(t)
	e.RequireDocker()
	if len(e.NodeURLs) < 2 {
		t.Skip("needs two nodes (E2E_NODE_URLS)")
	}
	admin := e.Admin()
	m := e.Mock()
	k := fmt.Sprintf("at-codex-shared-%s-%d", e.RunID, nextSeq())
	tn := e.codexWSTenant(admin, "codex-shared", k, true)
	acct := tn.Accounts[0]
	pck := "pck-shared-" + e.RunID
	poolsBefore := strings.Fields(e.Redis("KEYS", codexStateKV+"pool:*"))

	// send posts a non-streaming /v1/responses of the conversation to node
	// (0-based) and returns the answer and the upstream POSTs it caused.
	send := func(node int, input []any) (*GatewayResult, []MockRequest) {
		t.Helper()
		mark := m.Mark(t)
		g := e.Gateway(t, e.NodeURLs[node], "/v1/responses", "",
			map[string]any{"model": tn.Model, "input": input, "stream": false, "prompt_cache_key": pck},
			map[string]string{"Authorization": "Bearer " + tn.APIKey})
		var posts []MockRequest
		for _, r := range mockCallsOf(t, m, mark, k) {
			if r.Method == http.MethodPost && r.Path == "/backend-api/codex/responses" {
				posts = append(posts, r)
			}
		}
		return g, posts
	}
	user := func(text string) map[string]any {
		return map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": text}}}
	}
	// waitState waits until a shared state entry of family holds want: the
	// helper saves cookies and turn state off the response path.
	waitState := func(family, want string) {
		t.Helper()
		Eventually(t, 10*time.Second, 100*time.Millisecond, fmt.Sprintf("shared %s entry with %s", family, want), func() bool {
			for _, key := range strings.Fields(e.Redis("KEYS", codexStateKV+family+":*")) {
				if strings.Contains(e.Redis("GET", key), want) {
					return true
				}
			}
			return false
		})
	}

	type sent struct {
		node int
		r    MockRequest
	}
	var calls []sent
	ok := func(node int, input []any) sent {
		t.Helper()
		g, posts := send(node, input)
		if g.Status != http.StatusOK || len(posts) != 1 {
			t.Fatalf("node-%d: HTTP %d %s, %d upstream POSTs", node+1, g.Status, g.Body, len(posts))
		}
		s := sent{node: node, r: posts[0]}
		calls = append(calls, s)
		return s
	}

	turn1 := ok(0, []any{user("shared turn 1 " + e.RunID)})
	waitState("ck", fmt.Sprintf("mock_lb_%d", turn1.r.ID))
	waitState("ts", fmt.Sprintf("ts_mock_http_%d", turn1.r.ID))
	cont := ok(1, []any{
		user("shared turn 1 " + e.RunID),
		map[string]any{"type": "function_call", "call_id": "call_shared_1", "name": "shell", "arguments": `{"command":["ls"]}`},
		map[string]any{"type": "function_call_output", "call_id": "call_shared_1", "output": "README.md"},
	})
	for n := 2; n <= 11; n++ {
		waitState("ck", fmt.Sprintf("mock_lb_%d", calls[len(calls)-1].r.ID))
		ok(n%2, []any{user(fmt.Sprintf("shared turn %d %s", n, e.RunID))})
	}

	first := calls[0].r
	roots := map[string]bool{}
	for i, c := range calls {
		// One conversation on both nodes.
		if c.r.Header("thread-id") == "" || c.r.Header("thread-id") != first.Header("thread-id") ||
			c.r.Header("session-id") != first.Header("session-id") ||
			gjson.Get(c.r.Body, "prompt_cache_key").String() != gjson.Get(first.Body, "prompt_cache_key").String() {
			t.Fatalf("node-%d request %d: thread-id %q session-id %q prompt_cache_key %q, the first had %q %q %q", c.node+1, c.r.ID,
				c.r.Header("thread-id"), c.r.Header("session-id"), gjson.Get(c.r.Body, "prompt_cache_key"),
				first.Header("thread-id"), first.Header("session-id"), gjson.Get(first.Body, "prompt_cache_key"))
		}
		tm := gjson.Parse(c.r.Header("x-codex-turn-metadata"))
		if tm.Get("turn_id").String() != "" && tm.Get("root_turn_id").String() == tm.Get("turn_id").String() {
			roots[tm.Get("turn_id").String()] = true
		}
		// The other node's cookies.
		if i > 0 {
			prev := calls[i-1].r.ID
			cookie := c.r.Header("cookie")
			if !strings.Contains(cookie, fmt.Sprintf("__cf_bm=mock_bm_%d", prev)) || !strings.Contains(cookie, fmt.Sprintf("__oailb=mock_lb_%d", prev)) {
				t.Errorf("node-%d request %d: cookie %q, want request %d's", c.node+1, c.r.ID, cookie, prev)
			}
		}
		// No internal header upstream.
		c.r.Headers.ForEach(func(name, _ gjson.Result) bool {
			if strings.HasPrefix(strings.ToLower(name.String()), "x-sub2api") {
				t.Errorf("request %d carried %s upstream", c.r.ID, name)
			}
			return true
		})
	}
	if len(roots) == 0 || len(roots) > 5 {
		t.Errorf("%d new root turns over both nodes, want 1..5", len(roots))
	}
	if got, want := cont.r.Header("x-codex-turn-state"), fmt.Sprintf("ts_mock_http_%d", turn1.r.ID); got != want {
		t.Errorf("continuation on node-2: x-codex-turn-state %q, want node-1's %q", got, want)
	}

	// The state store fails for this account (its slot table is not a
	// string any more): both nodes refuse before sending, nobody blamed.
	// Only the slot table `pool:<sha>:t2` will do: reads of a non-string key
	// (MGET) return nil and route writes (SET) overwrite it, so a broken
	// route key `pool:<sha>:r2:*` fails nothing; the table's
	// compare-and-swap errors on it.
	var pool string
	for _, key := range strings.Fields(e.Redis("KEYS", codexStateKV+"pool:*:t2")) {
		if !slices.Contains(poolsBefore, key) {
			pool = key
		}
	}
	if pool == "" {
		t.Fatal("no new shared slot table")
	}
	e.Redis("DEL", pool)
	e.Redis("HSET", pool, "broken", "1")
	defer e.Redis("DEL", pool)
	for node := range 2 {
		g, posts := send(node, []any{user(fmt.Sprintf("store down on node-%d %s", node+1, e.RunID))})
		if g.Status < 500 || len(posts) != 0 {
			t.Fatalf("node-%d with the store failing: HTTP %d %s, %d upstream POSTs", node+1, g.Status, g.Body, len(posts))
		}
	}
	e.requireNotCooled(t, admin, acct.ID)
	e.Redis("DEL", pool)
	for node := range 2 {
		if g, posts := send(node, []any{user(fmt.Sprintf("store back on node-%d %s", node+1, e.RunID))}); g.Status != http.StatusOK || len(posts) != 1 {
			t.Fatalf("node-%d with the store back: HTTP %d %s", node+1, g.Status, g.Body)
		}
	}
}
