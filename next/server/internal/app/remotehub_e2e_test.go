package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// hubCluster is a core cluster with the remotehub plugin set to a stub hub,
// and what a tenant needs to call it.
type hubCluster struct {
	t       *testing.T
	hub     *stubHub
	nodes   []*coreNode
	admins  []*coreAPI // of each node, logged in
	adminID int64
	groupID int64
	apiKey  string
}

const hubImageModel = "gpt-image-2"

func startHubCluster(t *testing.T, nodes int, hub *stubHub, models ...string) *hubCluster {
	t.Helper()
	db, mr := testutil.DB(t), miniredis.RunT(t)
	builtin, trust := remoteHubBuiltin(t)
	c := &hubCluster{t: t, hub: hub}
	for i := range nodes {
		n := startCoreNode(t, db, mr, builtin, trust, fmt.Sprintf("hub-node-%d", i+1), "admin@remotehub.test", "Remote-Hub-Pass-123!")
		api := n.admin()
		c.adminID = api.login()
		c.nodes, c.admins = append(c.nodes, n), append(c.admins, api)
	}
	// A bare host:port: the plugin stores it as a URL.
	c.configure(map[string]any{"hub_base_url": strings.TrimPrefix(hub.url, "http://"), "hub_api_key": hubAdminKey})
	api := c.admins[0]
	c.groupID = api.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "hub", "description": "", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{}}).Get("id").Int()
	for _, m := range models {
		api.mustOK(http.MethodPost, "/prices", map[string]any{"model": m, "mode": "expression", "expression": "p*2 + img_o*30 + c*10", "note": "hub"})
	}
	api.mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", c.adminID),
		map[string]any{"amount": "100", "credit": true, "note": "seed"}, "Idempotency-Key", "hub-seed")
	c.apiKey = api.mustOK(http.MethodPost, "/me/api-keys", map[string]any{"name": "hub", "group_id": c.groupID}).Get("key").String()
	return c
}

// configure stores the plugin's settings on the first node and waits until
// the plugin process of every node runs with them.
func (c *hubCluster) configure(values map[string]any) {
	c.t.Helper()
	c.admins[0].mustOK(http.MethodPut, "/plugins/remotehub/settings", map[string]any{"values": values})
	deadline := time.Now().Add(15 * time.Second)
	for _, adm := range c.admins {
		for {
			st, res := adm.call(http.MethodGet, "/p/remotehub/status", nil)
			if st == http.StatusOK && res.Get("data.hub_base_url").String() == c.hub.url {
				break
			}
			if time.Now().After(deadline) {
				c.t.Fatalf("the plugin settings did not arrive (last=%d %s)", st, res.Raw)
			}
			time.Sleep(30 * time.Millisecond)
		}
	}
}

// account adds an account with the hub key; extra adds to the request.
func (c *hubCluster) account(name string, priority int, credentials any, extra map[string]any) int64 {
	c.t.Helper()
	body := map[string]any{"name": name, "plugin_key": "remotehub", "type": "hub_key", "group_ids": []int64{c.groupID}, "priority": priority,
		"max_concurrency": 10, "schedulable": true, "credentials": credentials,
		"extra_protocols": []string{"openai.chat", "anthropic.messages"},
		"model_protocols": []map[string]any{{"models": []string{hubImageModel}, "protocols": []string{"openai.images"}}}}
	for k, v := range extra {
		body[k] = v
	}
	return c.admins[0].mustOK(http.MethodPost, "/accounts", body).Get("id").Int()
}

func hubCreds(key string) map[string]any { return map[string]any{"account_key": key} }

// post sends a gateway request to a node and requires 200.
func (c *hubCluster) post(node int, path string, payload map[string]any, headers ...string) (http.Header, []byte) {
	c.t.Helper()
	raw, _ := json.Marshal(payload)
	req, _ := http.NewRequest(http.MethodPost, c.nodes[node].baseURL+path, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := c.nodes[node].cli.Do(req)
	if err != nil {
		c.t.Fatalf("node %d POST %s: %v", node+1, path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		c.t.Fatalf("node %d POST %s: HTTP %d %s", node+1, path, resp.StatusCode, body)
	}
	return resp.Header, body
}

// respond sends a Responses request and requires the answer of key's account.
func (c *hubCluster) respond(node int, model, key string, headers ...string) http.Header {
	c.t.Helper()
	hdr, body := c.post(node, "/v1/responses", map[string]any{"model": model, "input": "hello", "stream": false}, headers...)
	if text := gjson.GetBytes(body, "output.0.content.0.text").String(); !strings.HasPrefix(text, "hub-ok-"+key+"-") {
		c.t.Fatalf("node %d answered %q, want account %s: %s", node+1, text, key, body)
	}
	return hdr
}

func (c *hubCluster) accountState(node int, id int64) gjson.Result {
	c.t.Helper()
	return c.admins[node].mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", id), nil)
}

func responseCreate(model, text string, extra map[string]any) map[string]any {
	m := map[string]any{"type": "response.create", "model": model,
		"input": []any{map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": text}}}}}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

// TestRemoteHubEndToEnd runs a whole core node with a compiled built-in
// plugin whose accounts live on a service of its settings: settings with a
// masked secret, the login of an account through the form's proxy, account
// tests, HTTP (a stream-only upstream answering plain and streamed requests),
// converted and image requests, two WebSocket turns on one connection, quota
// from headers, events and a query, and the disable, failover and
// restoration of a used-up account.
func TestRemoteHubEndToEnd(t *testing.T) {
	const key1, key2 = "hk-login-1", "hk-two"
	hub := newStubHub(t, key2)
	c := startHubCluster(t, 1, hub, "hub-sol", "hub-luna", hubImageModel)
	api := c.admins[0]

	detail := api.mustOK(http.MethodGet, "/plugins/remotehub", nil)
	if !detail.Get("builtin").Bool() || detail.Get("active_version").String() != "1.0.0" {
		t.Fatalf("built-in plugin: %s", detail.Raw)
	}
	if v := api.mustOK(http.MethodGet, "/plugins/remotehub/settings", nil).Get("values"); v.Get("hub_base_url").String() != hub.url || v.Get("hub_api_key").String() != "******" {
		t.Fatalf("stored settings: %s", v.Raw)
	}

	// The login sends the proxy chosen in the form on; the core keeps none.
	if st, res := api.call(http.MethodPost, "/p/remotehub/login/start", map[string]any{}); st != http.StatusBadRequest {
		t.Fatalf("login without a proxy ticket: %d %s", st, res.Raw)
	}
	ticket := api.mustOK(http.MethodPost, "/account-types/remotehub/hub_key/proxy-ticket", map[string]any{"proxy_url": "http://198.51.100.9:8080"}).Get("ticket").String()
	session := api.mustOK(http.MethodPost, "/p/remotehub/login/start", map[string]any{"proxy_ticket": ticket}).Get("session_id").String()
	if got := gjson.GetBytes(hub.admin[0].body, "proxy_url").String(); got != "http://198.51.100.9:8080" {
		t.Fatalf("the login went to the hub with proxy %q", got)
	}
	poll := func() gjson.Result {
		return api.mustOK(http.MethodPost, "/p/remotehub/login/poll", map[string]any{"session_id": session})
	}
	if p := poll(); p.Get("status").String() != "pending" {
		t.Fatalf("first poll: %s", p.Raw)
	}
	done := poll()
	if done.Get("credentials.account_key").String() != key1 {
		t.Fatalf("second poll: %s", done.Raw)
	}
	acct1 := c.account("hub-1", 10, done.Get("credentials").Value(), nil)
	acct2 := c.account("hub-2", 1, hubCreds(key2), map[string]any{"model_mapping": map[string]string{"hub-luna": "hub-astra"}})

	for model, protocol := range map[string]string{"hub-luna": "openai.responses", hubImageModel: "openai.images"} {
		r := api.mustOK(http.MethodPost, fmt.Sprintf("/accounts/%d/test", acct1), map[string]any{"model": model})
		if !r.Get("ok").Bool() || r.Get("protocol").String() != protocol {
			t.Fatalf("account test of %s: %s", model, r.Raw)
		}
	}
	if hub.responses[0].headers.Get("X-Hub-Is-Probe") != "1" || hub.images[0].headers.Get("X-Hub-Is-Probe") != "1" {
		t.Fatal("the account tests did not carry the plugin's headers")
	}

	hdr, body := c.post(0, "/v1/responses", map[string]any{"model": "hub-sol", "input": "hello", "stream": true})
	if !strings.Contains(hdr.Get("Content-Type"), "text/event-stream") || !bytes.Contains(body, []byte("hub-ok-"+key1+"-")) {
		t.Fatalf("streamed answer: %v %s", hdr, body)
	}
	c.respond(0, "hub-sol", key1)
	calls := hub.responseCalls(0)
	if !gjson.GetBytes(calls[len(calls)-1].body, "stream").Bool() {
		t.Fatalf("a stream-only upstream was asked for a plain answer: %s", calls[len(calls)-1].body)
	}
	_, body = c.post(0, "/v1/chat/completions", map[string]any{"model": "hub-sol", "messages": []any{map[string]any{"role": "user", "content": "hello"}}})
	if gjson.GetBytes(body, "object").String() != "chat.completion" || !strings.Contains(gjson.GetBytes(body, "choices.0.message.content").String(), "hub-ok-"+key1+"-") {
		t.Fatalf("converted chat answer: %s", body)
	}
	calls = hub.responseCalls(0)
	if h := calls[len(calls)-1].headers; h.Get("X-Hub-Client-Protocol") != "openai.chat" || h.Get("X-Hub-Upstream-Model") != "hub-sol" {
		t.Fatalf("converted request: %v", h)
	}

	_, body = c.post(0, "/v1/images/generations", map[string]any{"model": hubImageModel, "prompt": "a green triangle", "size": "1024x1024"})
	if gjson.GetBytes(body, "data.0.b64_json").String() != hubImage {
		t.Fatalf("image: %s", body)
	}
	hdr, body = c.post(0, "/v1/images/edits", map[string]any{"model": hubImageModel, "prompt": "turn it blue", "stream": true,
		"images": []any{map[string]any{"image_url": "data:image/png;base64," + hubImage}}})
	if !strings.Contains(hdr.Get("Content-Type"), "text/event-stream") || !bytes.Contains(body, []byte("event: image_edit.completed")) || hub.images[len(hub.images)-1].path != "/v1/images/edits" {
		t.Fatalf("image edit: %v %s", hdr, body)
	}

	windows := func(id int64, query string) gjson.Result {
		return api.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d/quota%s", id, query), nil)
	}
	used := func(q gjson.Result, window string) float64 {
		return q.Get(fmt.Sprintf(`windows.#(key==%q).utilization`, window)).Float()
	}
	if q := windows(acct1, ""); used(q, "5h") != 37.5 {
		t.Fatalf("quota from the answer's headers: %s", q.Raw)
	}

	// Two turns on one connection of account 2, the second with another model.
	api.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acct1), map[string]any{"schedulable": false})
	turns := runResponsesWSTurns(t, c.nodes[0].baseURL, c.apiKey,
		responseCreate("hub-sol", "one", map[string]any{"previous_response_id": "resp_before"}),
		responseCreate("hub-luna", "two", map[string]any{"previous_response_id": "resp_ws_1_1"}))
	api.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acct1), map[string]any{"schedulable": true})
	if !strings.Contains(turns[0], "ws-ok-"+key2+"-1-1") || !strings.Contains(turns[1], "ws-ok-"+key2+"-1-2") {
		t.Fatalf("websocket turns: %v", turns)
	}
	if len(hub.sessions) != 1 || len(hub.sessions[0].frames) != 2 || hub.sessions[0].headers.Get("Authorization") != "Bearer "+key2 {
		t.Fatalf("websocket sessions on the hub: %+v", hub.sessions)
	}
	if f := hub.sessions[0].frames; gjson.GetBytes(f[0], "model").String() != "hub-sol" || gjson.GetBytes(f[0], "previous_response_id").String() != "resp_before" ||
		gjson.GetBytes(f[1], "model").String() != "hub-astra" {
		t.Fatalf("websocket frames on the hub: %s", f)
	}
	deadline := time.Now().Add(5 * time.Second)
	for q := windows(acct2, ""); used(q, "5h") != 44 || used(q, "7d") != 21; q = windows(acct2, "") {
		if time.Now().After(deadline) {
			t.Fatalf("quota from the websocket event: %s", q.Raw)
		}
		time.Sleep(30 * time.Millisecond)
	}

	hub.exhaust(key1)
	c.respond(0, "hub-sol", key2)
	if a := c.accountState(0, acct1); a.Get("status").String() != "auto_disabled" || a.Get("status_reason").String() != "Hub usage limit reached" {
		t.Fatalf("used-up account: %s", a.Raw)
	}
	hub.mu.Lock()
	hub.usage = [2]float64{100, 100}
	hub.mu.Unlock()
	if q := windows(acct1, "?force=true"); used(q, "5h") != 100 || q.Get("source").String() != "active" {
		t.Fatalf("queried quota: %s", q.Raw)
	}
	if r := api.mustOK(http.MethodPost, "/p/remotehub/credits/use", map[string]any{"account_id": acct1}); !r.Get("restored").Bool() {
		t.Fatalf("credit used: %s", r.Raw)
	}
	if a := c.accountState(0, acct1); a.Get("status").String() != "active" {
		t.Fatalf("account after the credit: %s", a.Raw)
	}
}

// TestRemoteHubAcrossNodes runs two core nodes, each with its own plugin
// process, over one PostgreSQL and one Redis: settings stored on node 1
// reach node 2; HTTP, converted, image and WebSocket requests work on both; a
// header bound to an account (x-codex-turn-state) leads node 2 to the
// account node 1 used; and an account used up on node 1 is skipped by node 2
// without asking the hub again.
func TestRemoteHubAcrossNodes(t *testing.T) {
	const key1, key2 = "hk-x1", "hk-x2"
	hub := newStubHub(t, key1, key2)
	c := startHubCluster(t, 2, hub, "hub-sol", hubImageModel)
	acct1 := c.account("x1", 10, hubCreds(key1), nil)
	c.account("x2", 1, hubCreds(key2), nil)

	state := c.respond(0, "hub-sol", key1).Get("X-Codex-Turn-State")
	if state == "" {
		t.Fatal("the upstream's x-codex-turn-state did not reach the client")
	}
	c.respond(1, "hub-sol", key1, "X-Codex-Turn-State", state)
	calls := hub.responseCalls(0)
	if got := calls[len(calls)-1].headers.Get("X-Codex-Turn-State"); got != state {
		t.Fatalf("node 2 sent x-codex-turn-state %q, want %q", got, state)
	}
	_, body := c.post(1, "/v1/chat/completions", map[string]any{"model": "hub-sol", "messages": []any{map[string]any{"role": "user", "content": "hello"}}})
	if !strings.Contains(gjson.GetBytes(body, "choices.0.message.content").String(), "hub-ok-"+key1+"-") {
		t.Fatalf("converted chat on node 2: %s", body)
	}
	if _, body = c.post(1, "/v1/images/generations", map[string]any{"model": hubImageModel, "prompt": "a dot"}); gjson.GetBytes(body, "data.0.b64_json").String() != hubImage {
		t.Fatalf("image on node 2: %s", body)
	}
	if turns := runResponsesWSTurns(t, c.nodes[1].baseURL, c.apiKey, responseCreate("hub-sol", "ws", nil)); !strings.Contains(turns[0], "ws-ok-"+key1+"-") {
		t.Fatalf("websocket on node 2: %v", turns)
	}

	// A login started on node 1 is polled on node 2, and credits read on
	// node 1 are known to node 2 (the plugin's KV).
	ticket := c.admins[0].mustOK(http.MethodPost, "/account-types/remotehub/hub_key/proxy-ticket", map[string]any{}).Get("ticket").String()
	session := c.admins[0].mustOK(http.MethodPost, "/p/remotehub/login/start", map[string]any{"proxy_ticket": ticket}).Get("session_id").String()
	if p := c.admins[1].mustOK(http.MethodPost, "/p/remotehub/login/poll", map[string]any{"session_id": session}); p.Get("status").String() != "pending" {
		t.Fatalf("login polled on node 2: %s", p.Raw)
	}
	c.admins[0].mustOK(http.MethodPost, "/p/remotehub/credits/list", map[string]any{"account_id": acct1})
	if n := c.admins[1].mustOK(http.MethodPost, "/p/remotehub/credits/counts", map[string]any{"account_ids": []int64{acct1}}); n.Get(fmt.Sprintf("counts.%d", acct1)).Int() != 1 {
		t.Fatalf("credits on node 2: %s", n.Raw)
	}

	hub.exhaust(key1)
	c.respond(0, "hub-sol", key2)
	if a := c.accountState(1, acct1); a.Get("status").String() != "auto_disabled" {
		t.Fatalf("the used-up account on node 2: %s", a.Raw)
	}
	before := len(hub.responseCalls(0))
	c.respond(1, "hub-sol", key2)
	if calls := hub.responseCalls(before); len(calls) != 1 || calls[0].key() != key2 {
		t.Fatalf("node 2 needed %d requests, want one to account 2", len(calls))
	}
}

// TestRemoteHubModelQuotaFollowsModelMapping: when the upstream says that
// one model's quota of an account is used up, the plugin's answer to the
// core's next availability check, which asks about the model the account maps
// the client's to, keeps the account out for that model alone, whether the
// upstream named the model or not.
func TestRemoteHubModelQuotaFollowsModelMapping(t *testing.T) {
	const key1, key2 = "hk-m1", "hk-m2"
	mapping := map[string]string{"alias-plain": "hub-astra", "alias-named": "hub-terra"}
	hub := newStubHub(t, key1, key2)
	hub.refuse = func(w http.ResponseWriter, call hubCall) bool {
		model := gjson.GetBytes(call.body, "model").String()
		if call.key() != key1 || model != "hub-astra" && model != "hub-terra" {
			return false
		}
		e := map[string]any{"code": "model_quota_exhausted", "message": "used up"}
		if model == "hub-terra" {
			e["model"] = call.headers.Get("X-Hub-Upstream-Model")
		}
		hubJSON(w, http.StatusTooManyRequests, map[string]any{"error": e})
		return true
	}
	c := startHubCluster(t, 1, hub, "alias-plain", "alias-named", "hub-sol")
	acct1 := c.account("m1", 10, hubCreds(key1), map[string]any{"model_mapping": mapping})
	c.account("m2", 1, hubCreds(key2), map[string]any{"model_mapping": mapping})

	reached := func(model, answeredBy string) []string {
		t.Helper()
		before := len(hub.responseCalls(0))
		c.respond(0, model, answeredBy)
		var keys []string
		for _, call := range hub.responseCalls(before) {
			keys = append(keys, call.key())
		}
		return keys
	}
	for alias := range mapping {
		t.Run(alias, func(t *testing.T) {
			if keys := reached(alias, key2); !slices.Equal(keys, []string{key1, key2}) {
				t.Fatalf("the first request reached %v, want a failover from account 1 to 2", keys)
			}
			for range 2 {
				if keys := reached(alias, key2); !slices.Equal(keys, []string{key2}) {
					t.Fatalf("a later request reached %v, want account 2 alone", keys)
				}
			}
			if keys := reached("hub-sol", key1); !slices.Equal(keys, []string{key1}) {
				t.Fatalf("another model reached %v, want account 1 alone", keys)
			}
		})
	}
	if a := c.accountState(0, acct1); a.Get("status").String() != "active" {
		t.Errorf("account 1: %s", a.Raw)
	}
}
