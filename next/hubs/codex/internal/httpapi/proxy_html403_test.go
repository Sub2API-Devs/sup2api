package httpapi_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const edgePage = "<!DOCTYPE html><html><head><title>Just a moment...</title></head><body>Access denied</body></html>"

// A 403 HTML page comes from a proxy or edge gateway, so callers must see a proxy failure and not a verdict on the
// account, whichever way the call was made. A 403 of the API itself passes unchanged.
func TestProxyHTML403IsReportedAsProxyError(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	accID, ak := importTestAccount(t, env, adminTok, nil)

	page := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		w.Header().Set("Cf-Ray", "synthetic")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(edgePage))
	})
	env.upstream.responsesOverride.Store(&page)
	env.upstream.wsOverride.Store(&page)
	env.upstream.usageOverride.Store(&page)
	env.upstream.imagesOverride.Store(&page)
	env.upstream.resetOverride.Store(&page)

	const turn = `{"model":"gpt-6.2-sol","input":"hi","stream":true}`
	checkAnswer := func(name string, status int, header http.Header, body []byte) {
		t.Helper()
		if status != http.StatusBadGateway || gjson.GetBytes(body, "error.code").Str != "proxy_error" ||
			gjson.GetBytes(body, "error.type").Str == "" || gjson.GetBytes(body, "error.message").Str == "" ||
			!strings.HasPrefix(header.Get("Content-Type"), "application/json") || strings.Contains(string(body), "Just a moment") {
			t.Errorf("%s = %d %q %s, want 502 proxy_error", name, status, header.Get("Content-Type"), body)
		}
		if header.Get("Cf-Ray") != "" {
			t.Errorf("%s passes on headers of the proxy page: %v", name, header)
		}
	}

	status, header, body := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, turn)
	checkAnswer("POST /v1/responses", status, header, body)
	status, header, body = env.doJSON(t, http.MethodGet, "/api/v1/account/usage", ak, nil, nil)
	checkAnswer("GET /api/v1/account/usage", status, header, body)

	for _, call := range []struct{ method, path, tok string }{
		{http.MethodGet, "/api/v1/account/reset-credits", ak},
		{http.MethodPost, "/api/v1/account/reset-credits/consume", ak},
		{http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/reset-credits/consume", accID), adminTok},
	} {
		status, _, body = env.doJSON(t, call.method, call.path, call.tok, nil, nil)
		if status != http.StatusBadGateway || gjson.GetBytes(body, "error.code").Str != "proxy_error" ||
			gjson.GetBytes(body, "error.message").Str != hubcore.NewProxyHTML403Error("", 0).Message {
			t.Errorf("%s %s = %d %s, want 502 proxy_error", call.method, call.path, status, body)
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dial := func(extra http.Header) (*websocket.Conn, *http.Response, error) {
		h := http.Header{"Authorization": {"Bearer " + ak}}
		for k, v := range extra {
			h[k] = v
		}
		return websocket.Dial(ctx, env.httpSrv.URL+"/v1/responses", &websocket.DialOptions{HTTPHeader: h})
	}

	seed := base64.RawURLEncoding.EncodeToString([]byte(`{"model":"gpt-6.2-sol","first_user_sample":"hi"}`))
	conn, resp, err := dial(http.Header{"X-Codex-Hub-Ws-Init": {seed}})
	if err == nil {
		_ = conn.CloseNow()
		t.Fatal("the handshake succeeded although the upstream refused it")
	}
	if resp == nil {
		t.Fatal(err)
	}
	refusal := make([]byte, 1024) // Dial keeps the first bytes of the answer
	n, _ := resp.Body.Read(refusal)
	checkAnswer("pre-initialized WebSocket", resp.StatusCode, resp.Header, refusal[:n])

	conn, _, err = dial(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-6.2-sol","input":"hi"}`)); err != nil {
		t.Fatal(err)
	}
	_, event, err := conn.Read(ctx)
	if err != nil || gjson.GetBytes(event, "status").Int() != http.StatusBadGateway || gjson.GetBytes(event, "error.code").Str != "proxy_error" {
		t.Errorf("direct WebSocket event = %s, %v; want status 502 proxy_error", event, err)
	}

	status, header, body = env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/refresh-usage", accID), adminTok, nil, nil)
	checkAnswer("POST refresh-usage", status, header, body)

	// A model test answers 200 with its verdict in the body, whichever request it sent.
	for _, probe := range []struct{ transport, model string }{
		{"http", "gpt-6.2-sol"}, {"ws", "gpt-6.2-sol"}, {"auto", "gpt-6.2-sol"}, {"auto", "gpt-image-2"},
	} {
		name := fmt.Sprintf("test %s over %s", probe.model, probe.transport)
		status, _, body = env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", accID), adminTok, nil,
			map[string]any{"model": probe.model, "transport": probe.transport})
		res := gjson.GetBytes(body, "data")
		if status != http.StatusOK || !res.Get("ok").Exists() || res.Get("ok").Bool() ||
			res.Get("status_code").Int() != http.StatusBadGateway || res.Get("error_code").Str != "proxy_error" ||
			res.Get("message").Str != hubcore.NewProxyHTML403Error("", 0).Message || strings.Contains(string(body), "Just a moment") {
			t.Errorf("%s = %d %s, want 200 with a 502 proxy_error verdict", name, status, body)
		}
	}

	view, err := env.st.GetAccountViewByID(ctx, accID)
	if err != nil || view.Status != "active" {
		t.Errorf("account after proxy pages = %+v, %v; want it active", view, err)
	}

	// Case and a missing Content-Type do not matter, a JSON verdict does.
	const verdict = `{"error":{"code":"unsupported_country_region_territory","type":"request_forbidden","message":"Country not supported"}}`
	forbidden := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(verdict))
	})
	env.upstream.responsesOverride.Store(&forbidden)
	if status, _, body = env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, turn); status != http.StatusForbidden || string(body) != verdict {
		t.Errorf("API 403 = %d %s, want it unchanged", status, body)
	}
}
