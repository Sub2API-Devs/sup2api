package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// AC 46: what a plugin keeps in its KV serves every node:
//
//   - a conversation alternating across both nodes reaches the hub with the
//     account's proxy, the same prompt_cache_key, the account's key and no
//     x-sub2api-* header;
//   - a login started on node-1 is polled to its end on node-2;
//   - the credits read on node-1 are known to node-2 without the hub.
func TestAC46_HubSharedState(t *testing.T) {
	e := Setup(t)
	e.RequireDocker()
	if len(e.NodeURLs) < 2 {
		t.Skip("needs two nodes (E2E_NODE_URLS)")
	}
	admin := e.Admin()
	m := e.Mock()
	e.InstallRemoteHub(admin)
	k := fmt.Sprintf("hk-shared_%s_%d", e.RunID, nextSeq())
	tn := e.hubWSTenant(admin, "hub-shared", k, true)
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
		if r.Header(hubProxyHeader) != e.MockInternalURL || r.Header("authorization") != "Bearer "+k || gjson.Get(r.Body, "prompt_cache_key").String() != pck {
			t.Fatalf("turn %d upstream proxy=%q pck=%q body=%s", i+1, r.Header(hubProxyHeader), gjson.Get(r.Body, "prompt_cache_key").String(), r.Body)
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

	ticket := n1.OK(t, http.MethodPost, "/account-types/"+e.remoteHub+"/"+RemoteHubType+"/proxy-ticket", map[string]any{}).Get("ticket").String()
	sid := n1.OK(t, http.MethodPost, e.hubRoute("/login/start"), map[string]any{"proxy_ticket": ticket}).Get("session_id").String()
	if p := n2.OK(t, http.MethodPost, e.hubRoute("/login/poll"), map[string]any{"session_id": sid}); sid == "" || p.Get("status").String() != "pending" {
		t.Fatalf("node-2 first poll of %q: %s", sid, p.Raw)
	}
	if p := n2.OK(t, http.MethodPost, e.hubRoute("/login/poll"), map[string]any{"session_id": sid}); p.Get("status").String() != "done" || p.Get("credentials.account_key").String() != "hk-"+sid {
		t.Fatalf("node-2 second poll: %s", p.Raw)
	}

	n1.OK(t, http.MethodPost, e.hubRoute("/credits/list"), map[string]any{"account_id": acct.ID})
	mark := m.Mark(t)
	counts := n2.OK(t, http.MethodPost, e.hubRoute("/credits/counts"), map[string]any{"account_ids": []int64{acct.ID}})
	if counts.Get("counts."+itoa(acct.ID)).Int() != 1 {
		t.Fatalf("node-2 does not know the credits of account %d: %s", acct.ID, counts.Raw)
	}
	if extra := callsTo(t, m, mark, "/hub/account/credits"); len(extra) != 0 {
		t.Fatalf("node-2 asked the hub: %+v", extra)
	}
}
