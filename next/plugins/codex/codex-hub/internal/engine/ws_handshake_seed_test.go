package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/bridge/bridgetest"
)

func TestSynthesizeWSHandshakeSeedReadsOnlyTheRoutingHintModel(t *testing.T) {
	for _, tc := range []struct{ name, header, hint, want string }{
		{"no header", "", "", "gpt-6-sol"},
		{"model only", "x-codex-routing-hint", "model=gpt-6.3-astra", "gpt-6.3-astra"},
		{"tier ignored", "X-Codex-Routing-Hint", "model=gpt-6.3-astra;tier=priority", "gpt-6.3-astra"},
		{"unsupported tier ignored", "x-codex-routing-hint", "model=gpt-6.3-astra;tier=ultrafast", "gpt-6.3-astra"},
		{"spaces and order", "x-codex-routing-hint", " tier=priority ; model = gpt-5.5 ;", "gpt-5.5"},
		{"empty model", "x-codex-routing-hint", "model=;tier=priority", "gpt-6-sol"},
		{"tier only", "x-codex-routing-hint", "tier=priority", "gpt-6-sol"},
		{"other key", "x-codex-routing-hint", "submodel=gpt-5.5", "gpt-6-sol"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := map[string]string{}
			if tc.header != "" {
				headers[tc.header] = tc.hint
			}
			seed := gjson.ParseBytes(synthesizeWSHandshakeSeed(headers))
			if got := seed.Get("model").Str; got != tc.want {
				t.Fatalf("model = %q, want %q", got, tc.want)
			}
			if seed.Get("service_tier").Exists() || seed.Get("type").Str != "response.create" || seed.Get("generate").Bool() {
				t.Fatalf("unexpected seed %s", seed.Raw)
			}
		})
	}
}

// A handshake reserves its turn before the client's first frame; when that frame
// is refused nobody will complete the turn.
func TestDiscardHandshakeTurnDropsTheReservation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if conn, err := websocket.Accept(w, r, nil); err == nil {
			_, _, _ = conn.Read(r.Context())
			_ = conn.CloseNow()
		}
	}))
	defer srv.Close()
	acc := AccountRuntimeInfo{ID: 902, AuthType: TypeOAuth, Credentials: AccountCredentials{AccessToken: "at-ws-902", ChatGPTAccountID: "acct-ws-902"}}
	accounts := NewMemoryAccountBackend()
	accounts.Put(acc)
	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: srv.URL, ChatGPT: srv.URL},
		Bridge:               bridgetest.NewClient(t),
		Accounts:             accounts,
		DisableProactiveLoop: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(context.Background())

	sess, refusal, err := eng.OpenResponsesWS(ctx, acc, RelayMeta{APIKeyID: 7}, nil,
		[]byte(`{"type":"response.create","model":"gpt-6-sol","input":"one"}`))
	if err != nil || refusal != nil {
		t.Fatalf("open: refusal %+v, err %v", refusal, err)
	}
	defer sess.Close(websocket.StatusNormalClosure, "")
	if got := eng.sim.ActiveTurnRecordCount(); got != 1 {
		t.Fatalf("turns reserved by the handshake = %d, want 1", got)
	}
	sess.DiscardHandshakeTurn(context.Background())
	if got := eng.sim.ActiveTurnRecordCount(); got != 0 {
		t.Fatalf("turns left after the first frame was refused = %d, want 0", got)
	}
	sess.DiscardHandshakeTurn(context.Background()) // nothing left to drop
}
