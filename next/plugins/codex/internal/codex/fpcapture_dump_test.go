package codex

import (
	"encoding/json"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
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
	if in == "" || out == "" {
		t.Skip("FPCAPTURE_CANDIDATE_REQUESTS / FPCAPTURE_CANDIDATE_OUT not set")
	}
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
	var conns []*conn
	for _, e := range log.Data {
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
	type relay struct {
		URL      string            `json:"url"`
		Headers  map[string]string `json:"headers"`
		Messages []string          `json:"messages"`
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
	b, err := json.MarshalIndent(map[string]any{"connections": relays}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Clean(out), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestFingerprintStateService serves the plugin's shared state socket
// (codex-state.sock in FPCAPTURE_STATE_DIR, an in-memory store) for the helper
// of next/tools/fpcapture/golden/candidate.sh, which runs it in the
// background and stops it with a signal: serve still needs the plugin's
// statesvc. Skipped without that variable.
func TestFingerprintStateService(t *testing.T) {
	dir := os.Getenv("FPCAPTURE_STATE_DIR")
	if dir == "" {
		t.Skip("FPCAPTURE_STATE_DIR not set")
	}
	svc, err := startStateService(dir, newMemStateStore(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Close() }()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, os.Interrupt)
	<-stop
}
