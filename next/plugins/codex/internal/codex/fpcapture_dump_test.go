package codex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// TestDumpFingerprintCandidate turns the Codex backend requests of a golden
// sample (FPCAPTURE_CANDIDATE_REQUESTS, capture.sh SAVE_REQUESTS=1: what the
// official TUI sent) into the relays this plugin builds for the same
// downstream requests, written to FPCAPTURE_CANDIDATE_OUT for
// next/tools/fpcapture/golden/candidate.sh to send through the core's
// transport bridge and the helper. Each official connection becomes one: a
// WebSocket's messages each go through the plugin as a responses_websocket
// request (the handshake headers are the first message's); a handshake the
// upstream refused (no messages) takes its headers from the next request; a
// POST is one responses request. The official request headers are the
// downstream's (the core hands over the manifest's passHeaders). Skipped
// without those variables.
func TestDumpFingerprintCandidate(t *testing.T) {
	in, out := os.Getenv("FPCAPTURE_CANDIDATE_REQUESTS"), os.Getenv("FPCAPTURE_CANDIDATE_OUT")
	synthetic := false
	if in == "" || out == "" {
		synthetic = true
		tmpDir := t.TempDir()
		in = filepath.Join(tmpDir, "requests.json")
		out = filepath.Join(tmpDir, "candidate.json")
		sample := `{
			"data": [
				{"id": 1, "method": "GET", "path": "/backend-api/wham/accounts/check", "headers": {"authorization": "Bearer at-fp"}},
				{"id": 2, "method": "GET", "path": "/backend-api/codex/responses", "headers": {"authorization": "Bearer at-fp", "chatgpt-account-id": "acct-1"}},
				{"id": 3, "method": "GET", "path": "/backend-api/codex/responses", "headers": {"authorization": "Bearer at-fp", "chatgpt-account-id": "acct-1"}},
				{"id": 4, "method": "WS", "path": "/backend-api/codex/responses", "body": "{\"type\":\"response.create\",\"model\":\"gpt-6-sol\",\"generate\":false,\"input\":[]}"},
				{"id": 5, "method": "WS", "path": "/backend-api/codex/responses", "body": "{\"type\":\"response.create\",\"model\":\"gpt-6-sol\",\"input\":\"hello\"}"},
				{"id": 6, "method": "POST", "path": "/backend-api/codex/responses", "headers": {"authorization": "Bearer at-fp", "chatgpt-account-id": "acct-1"}, "body": "{\"model\":\"gpt-6-sol\",\"input\":\"post hello\"}"}
			]
		}`
		if err := os.WriteFile(in, []byte(sample), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = synthetic
	raw, err := os.ReadFile(filepath.Clean(in))
	if err != nil {
		t.Fatal(err)
	}
	var log struct {
		Data []struct {
			ID      int64             `json:"id"`
			Method  string            `json:"method"`
			Path    string            `json:"path"`
			Headers map[string]string `json:"headers"`
			Body    string            `json:"body"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &log); err != nil {
		t.Fatal(err)
	}
	sort.SliceStable(log.Data, func(i, j int) bool { return log.Data[i].ID < log.Data[j].ID })

	type conn struct {
		ws       bool
		headers  map[string]string // the official handshake's or POST's
		messages []string
	}
	hasGoldenAccountsCheck := false
	var conns []*conn
	for _, e := range log.Data {
		if strings.HasSuffix(e.Path, "/backend-api/wham/accounts/check") {
			hasGoldenAccountsCheck = true
			continue
		}
		if !strings.HasSuffix(e.Path, "/backend-api/codex/responses") {
			continue
		}
		switch e.Method {
		case "GET":
			conns = append(conns, &conn{ws: true, headers: e.Headers})
		case "WS":
			if len(conns) > 0 && conns[len(conns)-1].ws {
				conns[len(conns)-1].messages = append(conns[len(conns)-1].messages, e.Body)
			}
		case "POST":
			conns = append(conns, &conn{headers: e.Headers, messages: []string{e.Body}})
		}
	}
	if len(conns) == 0 {
		t.Fatal("no Codex responses requests")
	}

	h := startExecuting(t, DefaultEndpoints)
	type relay struct {
		Method   string            `json:"method,omitempty"`
		URL      string            `json:"url"`
		Headers  map[string]string `json:"headers"`
		Messages []string          `json:"messages,omitempty"`
	}
	var preflightRelays []relay
	if hasGoldenAccountsCheck {
		h.Host.SendAccountRequestFunc = func(_ context.Context, req *pluginv1.SendAccountRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
			if strings.HasSuffix(req.GetUrl(), "/backend-api/wham/accounts/check") {
				preflightRelays = append(preflightRelays, relay{
					Method:  req.GetMethod(),
					URL:     req.GetUrl(),
					Headers: req.GetHeaders(),
				})
			}
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body:   []byte(`{"accounts":[{"id":"acct-1","plan_type":"plus"}]}`),
			}, nil
		}
	}
	build := func(protocol string, hd map[string]string, body string) *pluginv1.UpstreamRequest {
		auth := strings.TrimPrefix(hd["authorization"], "Bearer ")
		creds, _ := json.Marshal(map[string]string{"access_token": auth, "refresh_token": "rt-fpcapture", "chatgpt_account_id": hd["chatgpt-account-id"]})
		req := execRequest(TypeDevice, protocol, body)
		req.Meta.Stream = protocol == ProtocolResponses
		if m := gjson.Get(body, "model").Str; m != "" {
			req.Meta.Model = m
		}
		req.Account = account(TypeDevice, string(creds))
		req.InboundHeaders = hd
		return relayed(t, h, req)
	}
	var relays []relay
	for i, c := range conns {
		if !c.ws {
			r := build(ProtocolResponses, c.headers, c.messages[0])
			relays = append(relays, relay{URL: r.GetUrl(), Headers: r.GetHeaders(), Messages: []string{string(r.GetBody())}})
			continue
		}
		if len(c.messages) == 0 {
			// Refused: the headers of the request the client sent next.
			var next string
			for _, n := range conns[i+1:] {
				if len(n.messages) > 0 {
					next = n.messages[0]
					break
				}
			}
			// The official client opened it for the session prewarm, so its
			// handshake carries the prewarm's metadata.
			if strings.HasPrefix(next, "{") {
				next = `{"generate":false,` + next[1:]
			}
			r := build(ProtocolResponsesWS, c.headers, next)
			relays = append(relays, relay{URL: r.GetUrl(), Headers: r.GetHeaders()})
			continue
		}
		var rl relay
		for j, m := range c.messages {
			r := build(ProtocolResponsesWS, c.headers, m)
			if j == 0 {
				rl.URL, rl.Headers = r.GetUrl(), r.GetHeaders()
			}
			rl.Messages = append(rl.Messages, string(r.GetBody()))
		}
		relays = append(relays, rl)
	}
	allRelays := append(preflightRelays, relays...)
	b, err := json.MarshalIndent(map[string]any{"connections": allRelays}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Clean(out), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if synthetic && gjson.GetBytes(b, "connections.#").Int() < 3 {
		t.Fatalf("synthetic fpcapture dump expected >= 3 connections, got %s", b)
	}
}
