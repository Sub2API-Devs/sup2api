package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// adminCall calls codex-hub's own admin API and returns the data of the answer.
func (h *realCodexHubHandle) adminCall(t *testing.T, method, path string, body any) gjson.Result {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, h.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+h.adminKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("codex-hub %s %s: HTTP %d %s", method, path, resp.StatusCode, answer)
	}
	return gjson.GetBytes(answer, "data")
}

// lastHTTP is the newest request the upstream received at path.
func (m *realHubMockOpenAI) lastHTTP(path string) (last realHubUpstreamHTTP, count int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.httpReqs {
		if r.Path == path {
			last, count = r, count+1
		}
	}
	return last, count
}

// wantLinuxTUI checks the client identity of a new account: the official terminal client on Linux.
func wantLinuxTUI(t *testing.T, what, originator, userAgent string) {
	t.Helper()
	if originator != "codex-tui" || !strings.HasPrefix(userAgent, "codex-tui/0.180.0 (") || strings.Contains(userAgent, "Mac OS") || strings.Contains(userAgent, "Windows") {
		t.Errorf("%s: originator %q, User-Agent %q", what, originator, userAgent)
	}
}

// TestCodexRealHubProxyTestAndNewIdentityTwoNodeE2E tests a proxy from the console of two nodes, through the real
// codex-hub and its helper, and follows an account authorized without a client identity to its first turn. The
// hub has no User-Agent of its own set: with one, a new account would keep following it.
func TestCodexRealHubProxyTestAndNewIdentityTwoNodeE2E(t *testing.T) {
	const usagePath = "/backend-api/wham/usage"
	db := testutil.DB(t)
	mr := miniredis.RunT(t)
	openAI := newRealHubMockOpenAI(t)
	exit := newRealHubTrackingProxy(t)
	hub := startRealCodexHubSubprocess(t, testutil.DSN(db), mr.Addr(), openAI.srv.URL)
	upstream := strings.TrimPrefix(openAI.srv.URL, "http://")
	builtinDir, trustKey := codexWireBuiltin(t)
	var nodes []*codexWireCore
	var admins []*codexWireAPI
	var adminID int64
	for i := range 2 {
		n := startCodexWireCore(t, db, mr, builtinDir, trustKey, fmt.Sprintf("codex-proxytest-%d", i+1), "admin@codex-proxytest.test", "Codex-ProxyTest-Pass-123!")
		api := n.admin()
		adminID = api.login()
		nodes, admins = append(nodes, n), append(admins, api)
	}
	api := admins[0]
	configureCodexPluginSettings(t, admins, hub.baseURL, hub.adminKey, 3.5)

	newProxy := func(name string, port int) int64 {
		return api.mustOK(http.MethodPost, "/proxies", map[string]any{"name": name, "protocol": "http", "host": "127.0.0.1", "port": port}).Get("id").Int()
	}
	ticket := func(node int, proxyID int64) string {
		return admins[node].mustOK(http.MethodPost, "/account-types/codex/codex_oauth/proxy-ticket", map[string]any{"proxy_id": proxyID}).Get("ticket").String()
	}
	goodProxy := newProxy("exit", exit.port)

	t.Run("proxy test", func(t *testing.T) {
		deadPort := gjson.Parse(pickCodexWireAddr(t)[len("127.0.0.1:"):]).Int()
		deadProxy := newProxy("dead", int(deadPort))
		for node, adm := range admins {
			_, sent := openAI.lastHTTP(usagePath)
			through := exit.countHost(upstream)
			got := adm.mustOK(http.MethodPost, "/p/codex/proxy/test", map[string]any{}, "X-Sub2API-Proxy-Ticket", ticket(node, goodProxy))
			if !got.Get("ok").Bool() || got.Get("verdict").String() != "reachable" || got.Get("hub").String() != "codex-hub" ||
				got.Get("helper").String() != "sub2api-codex-cli" || got.Get("target").String() != openAI.srv.URL+usagePath || got.Get("status_code").Int() != http.StatusOK {
				t.Errorf("node %d: %s", node+1, got.Raw)
			}
			req, now := openAI.lastHTTP(usagePath)
			if now != sent+1 || exit.countHost(upstream) != through+1 {
				t.Errorf("node %d: %d requests arrived, %d of them through the proxy", node+1, now-sent, exit.countHost(upstream)-through)
			}
			if req.Headers.Get("Authorization") != "" {
				t.Errorf("node %d: the proxy test sent a login", node+1)
			}
			// The official client names no originator to this endpoint.
			wantLinuxTUI(t, "the proxy test", "codex-tui", req.Headers.Get("User-Agent"))

			failed := adm.mustOK(http.MethodPost, "/p/codex/proxy/test", map[string]any{}, "X-Sub2API-Proxy-Ticket", ticket(node, deadProxy))
			if failed.Get("ok").Bool() || failed.Get("verdict").String() != "proxy_error" {
				t.Errorf("node %d, a dead proxy: %s", node+1, failed.Raw)
			}
			if st, res := adm.call(http.MethodPost, "/p/codex/proxy/test", map[string]any{"proxy_url": "http://127.0.0.1:1"}); st != http.StatusBadRequest {
				t.Errorf("node %d, a proxy without a ticket: HTTP %d %s", node+1, st, res.Raw)
			}
			if _, after := openAI.lastHTTP(usagePath); after != now {
				t.Errorf("node %d: %d requests left without the proxy", node+1, after-now)
			}
		}
	})

	started := api.mustOK(http.MethodPost, "/p/codex/auth/codex/start", map[string]any{"name": "new"})
	authURL, err := url.Parse(started.Get("authorize_url").String())
	if err != nil {
		t.Fatal(err)
	}
	creds := api.mustOK(http.MethodPost, "/p/codex/auth/codex/exchange", map[string]any{
		"session_id":   started.Get("session_id").String(),
		"callback_url": "http://localhost:1455/auth/callback?code=new&state=" + url.QueryEscape(authURL.Query().Get("state")),
	}).Get("credentials")
	remotePath := fmt.Sprintf("/api/v1/accounts/%d", creds.Get("remote_account_id").Int())
	group := api.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-new", "description": "", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()
	account := api.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "new", "plugin_key": "codex", "type": "codex_oauth", "group_ids": []int64{group}, "max_concurrency": 10, "schedulable": true,
		"credentials": map[string]any{"account_api_key": creds.Get("account_api_key").String(), "remote_account_id": creds.Get("remote_account_id").Int()},
	}).Get("id").Int()

	t.Run("a new account is a Linux terminal client", func(t *testing.T) {
		stored := hub.adminCall(t, http.MethodGet, remotePath, nil)
		wantLinuxTUI(t, "stored", stored.Get("originator").String(), stored.Get("user_agent").String())
		api.mustOK(http.MethodPost, "/prices", map[string]any{"model": "gpt-6-sol", "mode": "expression", "expression": "p*2 + c*10", "note": "new"})
		api.mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", adminID), map[string]any{"amount": "100", "credit": true, "note": "seed"}, "Idempotency-Key", "codex-new")
		key := api.mustOK(http.MethodPost, "/me/api-keys", map[string]any{"name": "new", "group_id": group}).Get("key").String()
		for node := range nodes {
			waitFor(t, "the account serves", func() bool {
				return send(t, http.MethodPost, nodes[node].baseURL+"/v1/responses", key, map[string]any{"model": "gpt-6-sol", "input": "hello"}).status == http.StatusOK
			})
			turn, _ := openAI.lastResponsesHTTP()
			wantLinuxTUI(t, "the turn", turn.Headers.Get("Originator"), turn.Headers.Get("User-Agent"))
			if got := turn.Headers.Get("User-Agent"); got != stored.Get("user_agent").String() {
				t.Errorf("node %d sends %q, stored %q", node+1, got, stored.Get("user_agent").String())
			}
		}
	})

	// The console sends proxy_id with every save, null for an account whose proxy only codex-hub has.
	t.Run("renaming keeps a proxy only the hub has", func(t *testing.T) {
		hub.adminCall(t, http.MethodPatch, remotePath, map[string]any{"proxy_url": fmt.Sprintf("http://127.0.0.1:%d", exit.port)})
		save := func(node int, name string, proxyID any) gjson.Result {
			t.Helper()
			admins[node].mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", account), map[string]any{"name": name, "proxy_id": proxyID})
			waitFor(t, "codex-hub has the name "+name, func() bool { return hub.adminCall(t, http.MethodGet, remotePath, nil).Get("name").String() == name })
			return hub.adminCall(t, http.MethodGet, remotePath, nil)
		}
		for node := range admins {
			if got := save(node, fmt.Sprintf("renamed-%d", node+1), nil); !got.Get("has_proxy").Bool() {
				t.Fatalf("node %d: renaming removed the proxy: %s", node+1, got.Raw)
			}
		}
		if got := save(0, "bound", goodProxy); !got.Get("has_proxy").Bool() {
			t.Errorf("the proxy did not arrive: %s", got.Raw)
		}
		save(1, "direct", nil)
		waitFor(t, "removing the proxy reaches codex-hub", func() bool { return !hub.adminCall(t, http.MethodGet, remotePath, nil).Get("has_proxy").Bool() })
	})
}
