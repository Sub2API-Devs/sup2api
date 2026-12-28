package clientsim

import (
	"context"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/wiredisguise"
)

// The internal rectify header is sent only on HTTP Responses requests, with the
// setting on and the bridge active, and never takes a client-supplied value.
func TestEncryptedRectifyHeader(t *testing.T) {
	forged := map[string]string{"X-Sub2api-Codex-Rectify-Encrypted": "client", wiredisguise.RectifyEncryptedHeader: "client"}
	for _, tc := range []struct {
		name                string
		enabled, bridge, ws bool
		inbound             map[string]string
		want                string
	}{
		{name: "http on", enabled: true, bridge: true, want: "1"},
		{name: "http on, forged", enabled: true, bridge: true, inbound: forged, want: "1"},
		{name: "setting off", bridge: true},
		{name: "setting off, forged", bridge: true, inbound: forged},
		{name: "no bridge", enabled: true},
		{name: "no bridge, forged", enabled: true, inbound: forged},
		{name: "websocket", enabled: true, bridge: true, ws: true},
		{name: "websocket, forged", enabled: true, bridge: true, ws: true, inbound: forged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := persona.DefaultSettings()
			settings.EncryptedRectifyEnabled = tc.enabled
			sim := New(Config{
				Settings:     func() *persona.Settings { return settings },
				BridgeActive: func() bool { return tc.bridge },
			})
			u, err := sim.SimulateUpstream(context.Background(), UpstreamInput{
				Credentials:    account.Credentials{AccessToken: "at"},
				AccountID:      42,
				EmulateClient:  true,
				WebSocket:      tc.ws,
				InboundHeaders: tc.inbound,
				RawBody:        []byte(`{"model":"gpt-6-sol","input":"hello"}`),
			})
			if err != nil {
				t.Fatal(err)
			}
			built, err := u.Build()
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for k, v := range built.GetHeaders() {
				if strings.EqualFold(k, wiredisguise.RectifyEncryptedHeader) {
					got = append(got, v)
				}
			}
			if tc.want == "" && len(got) != 0 || tc.want != "" && (len(got) != 1 || got[0] != tc.want) {
				t.Errorf("%s = %q, want %q", wiredisguise.RectifyEncryptedHeader, got, tc.want)
			}
		})
	}
}

func TestSimulateUpstreamEncryptedRectifyBodyAndTransportParity(t *testing.T) {
	fernet := "gAAAAABnCLISIM_SUB_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	rawBody := []byte(`{
		"model":"gpt-6-sol",
		"text":{"format":{"type":"json_schema","name":"codex_output_schema","strict":false,"schema":{"type":"object","properties":{"outcome":{"type":"string"},"rationale":{"type":"string"}},"required":["outcome"],"additionalProperties":false}}},
		"input":[
			{"type":"reasoning","id":"rs_0a11223344556677016b29c38d9b30dc9376f5406d1f4caff4","encrypted_content":"` + fernet + `","summary":[]},
			{"type":"agent_message","id":"amsg_sub_1","content":[{"type":"input_text","text":"subagent report"},{"type":"encrypted_content","encrypted_content":"` + fernet + `"}]},
			{"type":"message","role":"user","content":"next"}
		]
	}`)

	for _, ws := range []bool{false, true} {
		for _, rectifyOn := range []bool{true, false} {
			settings := persona.DefaultSettings()
			settings.EncryptedRectifyEnabled = rectifyOn
			sim := New(Config{
				Settings:     func() *persona.Settings { return settings },
				BridgeActive: func() bool { return true },
			})
			u, err := sim.SimulateUpstream(context.Background(), UpstreamInput{
				Credentials:   account.Credentials{AccessToken: "at"},
				AccountID:     42,
				EmulateClient: true,
				WebSocket:     ws,
				ForceSalted:   true,
				RawBody:       rawBody,
			})
			if err != nil {
				t.Fatalf("ws=%v rectifyOn=%v SimulateUpstream: %v", ws, rectifyOn, err)
			}
			built, err := u.Build()
			if err != nil {
				t.Fatalf("ws=%v rectifyOn=%v Build: %v", ws, rectifyOn, err)
			}
			bodyStr := string(built.GetBody())
			if !strings.Contains(bodyStr, `"strict":false`) {
				t.Fatalf("ws=%v rectifyOn=%v strict:false not preserved:\n%s", ws, rectifyOn, bodyStr)
			}
			if strings.Contains(bodyStr, `{"type":"encrypted_content"}`) {
				t.Fatalf("ws=%v rectifyOn=%v left broken encrypted_content skeleton:\n%s", ws, rectifyOn, bodyStr)
			}
			if rectifyOn && strings.Contains(bodyStr, fernet) {
				t.Fatalf("ws=%v rectifyOn=true ForceSalted=true leaked foreign Fernet:\n%s", ws, bodyStr)
			}
			if !rectifyOn && !strings.Contains(bodyStr, fernet) {
				t.Fatalf("ws=%v rectifyOn=false stripped valid Fernet:\n%s", ws, bodyStr)
			}
		}
	}
}
