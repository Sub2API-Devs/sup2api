package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// AC 46: codex 0.9.0 cluster-wide multi-node consistency across node-1 and
// node-2:
//
//   - a conversation alternating across both nodes forwards POST /v1/responses
//     through the account's proxy to codex-hub with identical prompt_cache_key,
//     Authorization: Bearer <cxh_ak_...>, and zero x-sub2api-* headers leaked;
//   - an authorization session started on node-1 (/p/codex/auth/device/start,
//     bound in plugin KV auth_session) can be polled to completion on node-2;
//   - reset-credit counts cached on node-1 (/p/codex/reset-credits/list) are
//     served from shared plugin KV on node-2 (/p/codex/reset-credits/counts).
func TestAC46_CodexSharedState(t *testing.T) {
	e := Setup(t)
	e.RequireDocker()
	if len(e.NodeURLs) < 2 {
		t.Skip("needs two nodes (E2E_NODE_URLS)")
	}
	admin := e.Admin()
	m := e.Mock()
	k := fmt.Sprintf("cxh_ak_shared_%s_%d", e.RunID, nextSeq())
	tn := e.codexWSTenant(admin, "codex-shared", k, true)
	acct := tn.Accounts[0]
	pck := "pck-shared-" + e.RunID

	send := func(node int, text string) MockRequest {
		t.Helper()
		mark := m.Mark(t)
		input := []any{map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": text}}}}
		g := e.Gateway(t, e.NodeURLs[node], "/v1/responses", "",
			map[string]any{"model": tn.Model, "input": input, "stream": false, "prompt_cache_key": pck},
			map[string]string{"Authorization": "Bearer " + tn.APIKey})
		if g.Status != http.StatusOK {
			t.Fatalf("node-%d: HTTP %d %s", node+1, g.Status, g.Body)
		}
		var posts []MockRequest
		for _, r := range mockCallsOf(t, m, mark, k) {
			if r.Method == http.MethodPost && r.Path == "/v1/responses" {
				posts = append(posts, r)
			}
		}
		if len(posts) != 1 {
			t.Fatalf("node-%d: %d upstream POSTs, want 1", node+1, len(posts))
		}
		return posts[0]
	}

	r1 := send(0, "shared turn 1 "+e.RunID)
	r2 := send(1, "shared turn 2 "+e.RunID)
	for i, r := range []MockRequest{r1, r2} {
		if !r.Proxied || r.Header("authorization") != "Bearer "+k || gjson.Get(r.Body, "prompt_cache_key").String() != pck {
			t.Fatalf("turn %d upstream proxied=%v pck=%q body=%s", i+1, r.Proxied, gjson.Get(r.Body, "prompt_cache_key").String(), r.Body)
		}
		r.Headers.ForEach(func(name, _ gjson.Result) bool {
			if strings.HasPrefix(strings.ToLower(name.String()), "x-sub2api") {
				t.Errorf("request %d carried %s upstream", r.ID, name)
			}
			return true
		})
	}

	nodeAdmin := func(node int) *Session {
		c := NewClient(e.NodeURLs[node])
		c.Token = admin.Token
		c.Password = admin.Password
		return &Session{Client: c, Email: admin.Email, Password: admin.Password, UserID: admin.UserID}
	}
	n1, n2 := nodeAdmin(0), nodeAdmin(1)

	// Start device-code session on node-1, poll pending + done on node-2.
	start := n1.OK(t, http.MethodPost, "/p/codex/auth/device/start", map[string]any{})
	sid := start.Get("session_id").String()
	if sid == "" {
		t.Fatalf("node-1 device start: %s", start.Raw)
	}
	p1 := n2.OK(t, http.MethodPost, "/p/codex/auth/device/poll", map[string]any{"session_id": sid})
	if p1.Get("status").String() != "pending" {
		t.Fatalf("node-2 first poll: %s", p1.Raw)
	}
	p2 := n2.OK(t, http.MethodPost, "/p/codex/auth/device/poll", map[string]any{"session_id": sid})
	if p2.Get("status").String() != "done" || p2.Get("credentials.account_api_key").String() != "cxh_ak_"+sid {
		t.Fatalf("node-2 second poll: %s", p2.Raw)
	}

	// Cache reset-credit count on node-1, read batch counts from shared KV on node-2.
	n1.OK(t, http.MethodPost, "/p/codex/reset-credits/list", map[string]any{"account_id": acct.ID})
	mark := m.Mark(t)
	counts := n2.OK(t, http.MethodPost, "/p/codex/reset-credits/counts", map[string]any{"account_ids": []int64{acct.ID}})
	if !counts.Get("counts." + itoa(acct.ID)).Exists() {
		t.Fatalf("node-2 shared KV reset count missing for account %d: %s", acct.ID, counts.Raw)
	}
	if extra := callsTo(t, m, mark, "/api/v1/account/reset-credits"); len(extra) != 0 {
		t.Fatalf("node-2 /reset-credits/counts hit upstream instead of shared KV: %+v", extra)
	}
}
