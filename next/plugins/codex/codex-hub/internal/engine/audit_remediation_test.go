package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/bridge"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
)

func TestWSHandshakeAndFrame1SingleSimulationNoOrphanOrDoubleBudget(t *testing.T) {
	now := time.Unix(1_770_200_000, 0).UTC()
	var handshakeHeaders atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		handshakeHeaders.Store(r.Header.Clone())
		w.Header().Set("X-Codex-Turn-State", "ts-init-01")
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		for {
			if _, _, rErr := c.Read(ctx); rErr != nil {
				return
			}
		}
	}))
	defer srv.Close()

	mem := NewMemoryAccountBackend()
	instID := codexprim.NewUUIDv4()
	acc := AccountRuntimeInfo{
		ID:               901,
		AuthType:         TypeOAuth,
		ChatGPTAccountID: "acct-ws-901",
		InstallationID:   instID,
		Credentials:      AccountCredentials{AccessToken: "at-ws-901", ChatGPTAccountID: "acct-ws-901", InstallationID: instID},
	}
	mem.Put(acc)

	// Inject an externally constructed & started *bridge.Client to also verify Engine.Start binds SetOnStdoutLine!
	extBridge, err := bridge.Start(context.Background(), bridge.Config{ForceDirect: true, AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer extBridge.Close()

	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: srv.URL, ChatGPT: srv.URL},
		Bridge:               extBridge,
		Accounts:             mem,
		DisableProactiveLoop: true,
		Clock:                func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(context.Background())

	if extBridge.OnStdoutLine() == nil {
		t.Fatal("Engine.Start failed to bind ObserveBridgeLine onto injected external *bridge.Client")
	}

	// Enforce ws_max_connections = 1 so ANY duplicate reserveWSBudget inside ShapeWSTurnFrame* would immediately fail!
	if err := eng.UpdateSettings(context.Background(), []byte(`{"native_websocket":true,"ws_max_connections":1}`)); err != nil {
		t.Fatalf("UpdateSettings(ws_max_connections=1): %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Pre-101 handshake with synthetic X-Codex-Hub-WS-Init payload (no prompt_cache_key, empty input).
	sess, refusal, err := eng.OpenResponsesWS(
		ctx,
		acc,
		RelayMeta{APIKeyID: 55, UpstreamModel: "gpt-5.4-codex"},
		nil,
		[]byte(`{"model":"gpt-6-alias","input":[]}`),
	)
	if err != nil || refusal != nil || sess == nil {
		t.Fatalf("OpenResponsesWS failed: refusal=%+v err=%v", refusal, err)
	}
	defer sess.Close(websocket.StatusNormalClosure, "")

	if sess.HandshakeLineage == nil || sess.HandshakeLineage.IsPrewarm {
		t.Fatalf("expected non-prewarm HandshakeLineage on UpstreamWSSession, got %+v", sess.HandshakeLineage)
	}
	lin := *sess.HandshakeLineage
	if got := eng.sim.ActiveTurnRecordCount(); got != 1 {
		t.Fatalf("ActiveTurnRecordCount after OpenResponsesWS = %d, want 1", got)
	}

	// Verify UpstreamModel overrode JSON "model" on shaped handshake frame and routing hint.
	if gotModel := gjson.GetBytes(sess.ShapedInitialFrame, "model").Str; gotModel != "gpt-5.4-codex" {
		t.Fatalf("ShapedInitialFrame model = %q, want gpt-5.4-codex", gotModel)
	}
	hsHdr := handshakeHeaders.Load().(http.Header)
	hsTurnID := gjson.Get(hsHdr.Get("X-Codex-Turn-Metadata"), "turn_id").Str
	if hsHdr.Get("Thread-Id") != lin.ThreadID || hsHdr.Get("Session-Id") != lin.SessionID ||
		hsHdr.Get("X-Codex-Window-Id") != lin.WindowID || hsTurnID != lin.TurnID {
		t.Fatalf("101 handshake headers (%v / turn=%s) did not match HandshakeLineage %+v", hsHdr, hsTurnID, lin)
	}

	// Prove ws_max_connections=1 budget lease IS active: a second concurrent physical OpenResponsesWS fails with ErrLocalWSCapacity (and NOT ErrLocalTransport)!
	_, _, err2 := eng.OpenResponsesWS(ctx, acc, RelayMeta{APIKeyID: 55}, nil, []byte(`{"model":"gpt-5.4-codex","input":[]}`))
	if !errors.Is(err2, bridge.ErrLocalWSCapacity) || errors.Is(err2, bridge.ErrLocalTransport) {
		t.Fatalf("second concurrent OpenResponsesWS under ws_max_connections=1: err = %v, want bridge.ErrLocalWSCapacity (not ErrLocalTransport)", err2)
	}

	// 2. Frame #1 (real response.create, still no prompt_cache_key):
	//    - MUST NOT call reserveWSBudget (succeeds under ws_max_connections=1!)
	//    - MUST reuse EXACT SAME (ThreadID, SessionID, WindowID, TurnID) as 101 handshake!
	//    - MUST replace synthetic turn record in place (ActiveTurnRecordCount stays 1, zero orphan!)
	frame1, err := eng.ShapeWSTurnFrameWithLineage(
		ctx,
		acc,
		RelayMeta{APIKeyID: 55, UpstreamModel: "gpt-5.4-codex"},
		map[string]string{"x-codex-turn-state": sess.HandshakeTurnState},
		[]byte(`{"type":"response.create","model":"gpt-6-alias","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"real first turn"}]}]}`),
		sess.HandshakeLineage,
		true,
	)
	if err != nil {
		t.Fatalf("ShapeWSTurnFrameWithLineage (Frame #1) failed: %v", err)
	}
	f1Doc := gjson.ParseBytes(frame1)
	if f1Doc.Get("model").Str != "gpt-5.4-codex" {
		t.Fatalf("Frame #1 model = %q, want UpstreamModel override gpt-5.4-codex", f1Doc.Get("model").Str)
	}
	if f1Doc.Get("client_metadata.thread_id").Str != lin.ThreadID ||
		f1Doc.Get("client_metadata.session_id").Str != lin.SessionID ||
		f1Doc.Get("client_metadata.x-codex-window-id").Str != lin.WindowID ||
		f1Doc.Get("client_metadata.turn_id").Str != lin.TurnID {
		t.Fatalf("Frame #1 client_metadata drifted from 101 handshake lineage %+v: %s", lin, f1Doc.Get("client_metadata").Raw)
	}
	if got := eng.sim.ActiveTurnRecordCount(); got != 1 {
		t.Fatalf("ActiveTurnRecordCount after Frame #1 = %d, want 1 (zero orphan activeTurnRecord!)", got)
	}

	// 3. Frame #2 on the same WS connection (includeTurn = false):
	//    - MUST NOT call reserveWSBudget
	//    - MUST keep same ThreadID/SessionID/WindowID affinity
	//    - MUST derive a FRESH TurnID != lin.TurnID!
	frame2, err := eng.ShapeWSTurnFrameWithLineage(
		ctx,
		acc,
		RelayMeta{APIKeyID: 55, UpstreamModel: "gpt-5.4-codex"},
		map[string]string{"x-codex-turn-state": sess.HandshakeTurnState},
		[]byte(`{"type":"response.create","model":"gpt-6-alias","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"second turn"}]}]}`),
		sess.HandshakeLineage,
		false,
	)
	if err != nil {
		t.Fatalf("ShapeWSTurnFrameWithLineage (Frame #2) failed: %v", err)
	}
	f2Doc := gjson.ParseBytes(frame2)
	turn2ID := f2Doc.Get("client_metadata.turn_id").Str
	if f2Doc.Get("client_metadata.thread_id").Str != lin.ThreadID ||
		f2Doc.Get("client_metadata.session_id").Str != lin.SessionID ||
		f2Doc.Get("client_metadata.x-codex-window-id").Str != lin.WindowID {
		t.Fatalf("Frame #2 lost connection thread/session affinity: %s (want %+v)", f2Doc.Get("client_metadata").Raw, lin)
	}
	if turn2ID == "" || turn2ID == lin.TurnID {
		t.Fatalf("Frame #2 turn_id = %q, want fresh UUID != Turn 1 %q", turn2ID, lin.TurnID)
	}
}

func TestRedactRuntimeSecretsStripsProxyUserinfoAndOAuthTokens(t *testing.T) {
	t.Parallel()

	creds := AccountCredentials{
		AccessToken:  "eyJhbGciOi-secret-access-token",
		RefreshToken: "rt_secret_refresh_token_123",
		IDToken:      "eyJhbGciOi-secret-id-token",
	}
	proxyURL := "http://res_user_99:res_p@ss_secret!@198.51.100.12:8888"
	rawMsg := "proxyconnect tcp: dial via http://res_user_99:res_p%40ss_secret%21@198.51.100.12:8888 and socks5://other_u:other_pw@10.0.0.2:1080 failed with bearer eyJhbGciOi-secret-access-token / rt_secret_refresh_token_123 / eyJhbGciOi-secret-id-token"

	cleaned := RedactRuntimeSecrets(rawMsg, proxyURL, creds)
	for _, secret := range []string{
		"res_user_99",
		"res_p@ss_secret!",
		"res_p%40ss_secret%21",
		"other_u",
		"other_pw",
		"eyJhbGciOi-secret-access-token",
		"rt_secret_refresh_token_123",
		"eyJhbGciOi-secret-id-token",
	} {
		if strings.Contains(cleaned, secret) {
			t.Fatalf("RedactRuntimeSecrets leaked %q in %q", secret, cleaned)
		}
	}
}

func TestOpenResponsesWS401RefreshRetryUnderMaxConns1NoSelfLock(t *testing.T) {
	now := time.Unix(1_770_300_000, 0).UTC()
	var wsHits atomic.Int32
	var refreshHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			refreshHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"at-ws-fresh","refresh_token":"rt-ws-valid","expires_in":3600}`))
			return
		}
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			n := wsHits.Add(1)
			if n == 1 || r.Header.Get("Authorization") != "Bearer at-ws-fresh" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"detail":"expired token"}`))
				return
			}
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close(websocket.StatusNormalClosure, "")
			for {
				if _, _, rErr := c.Read(r.Context()); rErr != nil {
					return
				}
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	mem := NewMemoryAccountBackend()
	instID := codexprim.NewUUIDv4()
	acc := AccountRuntimeInfo{
		ID:               902,
		AuthType:         TypeOAuth,
		ChatGPTAccountID: "acct-ws-902",
		InstallationID:   instID,
		Credentials: AccountCredentials{
			AccessToken:      "at-ws-stale",
			RefreshToken:     "rt-ws-valid",
			ChatGPTAccountID: "acct-ws-902",
			InstallationID:   instID,
		},
	}
	mem.Put(acc)

	extBridge, err := bridge.Start(context.Background(), bridge.Config{ForceDirect: true, AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer extBridge.Close()

	eng, err := New(Config{
		Endpoints:            Endpoints{Auth: srv.URL, ChatGPT: srv.URL},
		Bridge:               extBridge,
		Accounts:             mem,
		DisableProactiveLoop: true,
		Clock:                func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(context.Background())

	if err := eng.UpdateSettings(context.Background(), []byte(`{"native_websocket":true,"ws_max_connections":1}`)); err != nil {
		t.Fatalf("UpdateSettings(ws_max_connections=1): %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, refusal, err := eng.OpenResponsesWS(
		ctx,
		acc,
		RelayMeta{UserID: 7, APIKeyID: 55, UpstreamModel: "gpt-5.4-codex"},
		nil,
		[]byte(`{"model":"gpt-5.4-codex","input":[]}`),
	)
	if err != nil || refusal != nil || sess == nil {
		t.Fatalf("OpenResponsesWS 401->refresh->101 retry failed under ws_max_connections=1: sess=%v refusal=%+v err=%v", sess, refusal, err)
	}
	defer sess.Close(websocket.StatusNormalClosure, "")

	if refreshHits.Load() != 1 || wsHits.Load() != 2 {
		t.Fatalf("expected 1 refresh and 2 WS handshake attempts, got refresh=%d ws=%d", refreshHits.Load(), wsHits.Load())
	}
	if got := eng.sim.ActiveTurnRecordCount(); got != 1 {
		t.Fatalf("ActiveTurnRecordCount after 401->101 retry = %d, want 1 (zero orphan from failed 401 attempt)", got)
	}
}
