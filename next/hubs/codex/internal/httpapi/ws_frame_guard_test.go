package httpapi_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

func TestWebSocketDownstreamFrameDefaultDenyWhitelistAndInterruptNormalization(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	_, ak := importTestAccount(t, env, adminTok, nil)

	var upMu sync.Mutex
	var upFrames []string
	var upBinaryCount int

	customWS := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upConn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			CompressionMode:    websocket.CompressionDisabled,
			InsecureSkipVerify: true,
		})
		if err != nil {
			return
		}
		defer upConn.Close(websocket.StatusNormalClosure, "")
		for {
			typ, data, rErr := upConn.Read(r.Context())
			if rErr != nil {
				return
			}
			upMu.Lock()
			if typ != websocket.MessageText {
				upBinaryCount++
				upMu.Unlock()
				continue
			}
			frameStr := string(data)
			upFrames = append(upFrames, frameStr)
			upMu.Unlock()

			switch gjson.GetBytes(data, "type").Str {
			case "response.create":
				_ = upConn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.created","response":{"id":"resp_ws_1","status":"in_progress"}}`))
			case "response.interrupt":
				respID := gjson.GetBytes(data, "response_id").Str
				_ = upConn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.interrupt.accepted","response_id":"`+respID+`"}`))
			}
		}
	})
	env.upstream.wsOverride.Store(&customWS)
	defer env.upstream.wsOverride.Store(nil)

	wsURL := "ws" + strings.TrimPrefix(env.httpSrv.URL, "http") + "/v1/responses"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1. Direct WS: binary first frame MUST close with StatusUnsupportedData (1003) without dialing upstream.
	binDirect, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + ak}},
	})
	if err != nil {
		t.Fatalf("dial binDirect: %v", err)
	}
	_ = binDirect.Write(ctx, websocket.MessageBinary, []byte{0x01, 0x02, 0x03})
	_, _, binReadErr := binDirect.Read(ctx)
	if gotCode := websocket.CloseStatus(binReadErr); gotCode != websocket.StatusUnsupportedData {
		t.Fatalf("direct WS binary frame close status = %d (err=%v), want %d (1003)", gotCode, binReadErr, websocket.StatusUnsupportedData)
	}

	// 2. Direct WS: unknown initial frame type MUST be rejected with invalid_frame and never dial upstream.
	badDirect, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + ak}},
	})
	if err != nil {
		t.Fatalf("dial badDirect: %v", err)
	}
	_ = badDirect.Write(ctx, websocket.MessageText, []byte(`{"type":"session.update","session":{"instructions":"pwn"}}`))
	_, badMsg, badReadErr := badDirect.Read(ctx)
	if badReadErr != nil || gjson.GetBytes(badMsg, "error.code").Str != "invalid_frame" {
		t.Fatalf("expected invalid_frame error on non-create initial WS frame, got err=%v msg=%s", badReadErr, badMsg)
	}
	_ = badDirect.CloseNow()

	upMu.Lock()
	if len(upFrames) != 0 || upBinaryCount != 0 {
		upMu.Unlock()
		t.Fatalf("rejected initial direct WS frames must never reach upstream: frames=%v bin=%d", upFrames, upBinaryCount)
	}
	upMu.Unlock()

	// 3. Pre-initialized WS: test response.create + response.cancel + response.interrupt normalization + unknown type rejection!
	wsInitB64 := base64.RawURLEncoding.EncodeToString([]byte(`{"model":"gpt-5.4-codex","has_turn_input":true,"first_user_sample":"hello ws"}`))
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":       []string{"Bearer " + ak},
			"X-Codex-Hub-WS-Init": []string{wsInitB64},
		},
	})
	if err != nil {
		t.Fatalf("dial pre-init WS: %v", err)
	}
	defer conn.CloseNow()

	// Send valid response.create
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4-codex","input":"hello ws"}`)); err != nil {
		t.Fatalf("write response.create: %v", err)
	}
	if _, createdRaw, rErr := conn.Read(ctx); rErr != nil || gjson.GetBytes(createdRaw, "type").Str != "response.created" {
		t.Fatalf("read response.created: err=%v raw=%s", rErr, createdRaw)
	}

	// Send response.cancel with extra/trace fields -> must normalize to exact 3-field response.interrupt!
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.cancel","response_id":"resp_ws_1","traceparent":"00-leak","extra_debug":{"a":1}}`)); err != nil {
		t.Fatalf("write response.cancel: %v", err)
	}
	if _, ack1, rErr := conn.Read(ctx); rErr != nil || gjson.GetBytes(ack1, "type").Str != "response.interrupt.accepted" {
		t.Fatalf("read interrupt ack 1: err=%v raw=%s", rErr, ack1)
	}

	// Send response.interrupt with explicit mode + extra fields -> must strip extra fields and keep mode!
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.interrupt","response_id":"resp_ws_2","mode":"keep_partial_items","x_trace":"strip-me"}`)); err != nil {
		t.Fatalf("write response.interrupt: %v", err)
	}
	if _, ack2, rErr := conn.Read(ctx); rErr != nil || gjson.GetBytes(ack2, "response_id").Str != "resp_ws_2" {
		t.Fatalf("read interrupt ack 2: err=%v raw=%s", rErr, ack2)
	}

	// Send disallowed frame type -> must return invalid_frame error and NOT forward to upstream!
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"arbitrary.custom.event","secret":"do_not_forward"}`)); err != nil {
		t.Fatalf("write arbitrary frame: %v", err)
	}
	_, errFrame, errRead := conn.Read(ctx)
	if errRead != nil || gjson.GetBytes(errFrame, "error.code").Str != "invalid_frame" {
		t.Fatalf("expected invalid_frame on unknown WS event type, got err=%v raw=%s", errRead, errFrame)
	}

	// 4. Mid-session binary frame on open WS -> closes with StatusUnsupportedData (1003) and never forwards binary upstream.
	conn2, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":       []string{"Bearer " + ak},
			"X-Codex-Hub-WS-Init": []string{wsInitB64},
		},
	})
	if err != nil {
		t.Fatalf("dial pre-init WS 2: %v", err)
	}
	defer conn2.CloseNow()
	_ = conn2.Write(ctx, websocket.MessageBinary, []byte{0xde, 0xad, 0xbe, 0xef})
	_, _, binMidErr := conn2.Read(ctx)
	if gotCode := websocket.CloseStatus(binMidErr); gotCode != websocket.StatusUnsupportedData {
		t.Fatalf("mid-session binary WS frame close status = %d (err=%v), want %d (1003)", gotCode, binMidErr, websocket.StatusUnsupportedData)
	}

	upMu.Lock()
	defer upMu.Unlock()
	if upBinaryCount != 0 {
		t.Fatalf("expected 0 binary frames forwarded upstream, got %d", upBinaryCount)
	}
	if len(upFrames) != 3 {
		t.Fatalf("expected exactly 3 whitelisted frames forwarded upstream, got %d: %v", len(upFrames), upFrames)
	}
	wantCancelNorm := `{"type":"response.interrupt","response_id":"resp_ws_1","mode":"discard_partial_items"}`
	if upFrames[1] != wantCancelNorm {
		t.Fatalf("normalized response.cancel = %s, want %s", upFrames[1], wantCancelNorm)
	}
	wantInterruptNorm := `{"type":"response.interrupt","response_id":"resp_ws_2","mode":"keep_partial_items"}`
	if upFrames[2] != wantInterruptNorm {
		t.Fatalf("normalized response.interrupt = %s, want %s", upFrames[2], wantInterruptNorm)
	}
}
