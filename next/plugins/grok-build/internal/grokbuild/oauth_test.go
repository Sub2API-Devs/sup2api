package grokbuild

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

func loadTestManifest(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	return b
}

func makeFakeJWT(claims map[string]any) string {
	b, _ := json.Marshal(claims)
	return base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." +
		base64.RawURLEncoding.EncodeToString(b) + ".sig"
}

func startTestPlugin(t *testing.T, ep Endpoints) (*Plugin, *pluginsdktest.Harness) {
	t.Helper()
	m := loadTestManifest(t)
	p, err := NewWithEndpoints(ep, m)
	if err != nil {
		t.Fatalf("NewWithEndpoints: %v", err)
	}
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{
		Manifest: m,
		SDK:      []pluginsdk.Option{pluginsdk.WithInfo("grok_build", Version)},
	})
	h.Host.ExternalServices = []string{"127.0.0.1", "auth.x.ai", "accounts.x.ai", "cli-chat-proxy.grok.com", "api.x.ai"}
	h.Host.ExecuteHTTPFunc = func(ctx context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		req, err := http.NewRequestWithContext(ctx, in.GetMethod(), in.GetUrl(), bytes.NewReader(in.GetBody()))
		if err != nil {
			return nil, err
		}
		for k, v := range in.GetHeaders() {
			req.Header.Set(k, v)
		}
		client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.Do(req)
		if err != nil {
			return &pluginv1.ExecutionHTTPResponse{TransportError: err.Error()}, nil
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		hdrs := map[string]string{}
		for k := range resp.Header {
			hdrs[strings.ToLower(k)] = resp.Header.Get(k)
		}
		return &pluginv1.ExecutionHTTPResponse{Status: int32(resp.StatusCode), Headers: hdrs, Body: body}, nil
	}
	return p, h
}

func callRoute(t *testing.T, h *pluginsdktest.Harness, path string, payload map[string]any) *pluginv1.HTTPResponse {
	t.Helper()
	return h.Do(http.MethodPost, path, nil, payload)
}

func TestOAuthPKCEFlowRoutes(t *testing.T) {
	idTok := makeFakeJWT(map[string]any{"sub": "u-oauth", "email": "oauth@example.com"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth2/token" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		q, _ := url.ParseQuery(string(raw))
		if q.Get("grant_type") != "authorization_code" || q.Get("code") != "auth-code-1" || q.Get("code_verifier") == "" {
			http.Error(w, "bad token exchange", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"at-oauth","refresh_token":"rt-oauth","id_token":"` + idTok + `","expires_in":3600}`))
	}))
	defer srv.Close()

	_, h := startTestPlugin(t, Endpoints{Auth: srv.URL, Accounts: srv.URL, CLIBase: srv.URL + "/v1", APIBase: srv.URL + "/v1"})

	startResp := callRoute(t, h, "/auth/oauth/start", map[string]any{"team": true})
	if startResp.GetStatus() != http.StatusOK {
		t.Fatalf("start status=%d body=%s", startResp.GetStatus(), string(startResp.GetBody()))
	}
	sid := gjson.GetBytes(startResp.GetBody(), "data.session_id").String()
	authURL := gjson.GetBytes(startResp.GetBody(), "data.authorize_url").String()
	parsed, _ := url.Parse(authURL)
	state := parsed.Query().Get("state")
	if parsed.Query().Get("principal_type") != "Team" || parsed.Query().Get("nonce") == "" {
		t.Fatalf("expected principal_type=Team and non-empty nonce in authorize_url: %s", authURL)
	}

	// State mismatch must be rejected.
	badResp := callRoute(t, h, "/auth/oauth/exchange", map[string]any{
		"session_id":   sid,
		"callback_url": "http://127.0.0.1:56121/callback?code=auth-code-1&state=wrong",
		"proxy_ticket": "ticket-1",
	})
	if badResp.GetStatus() != http.StatusBadRequest {
		t.Fatalf("expected 400 on state mismatch, got %d", badResp.GetStatus())
	}

	// Valid exchange returns normalized credentials.
	exResp := callRoute(t, h, "/auth/oauth/exchange", map[string]any{
		"session_id":   sid,
		"callback_url": "http://127.0.0.1:56121/callback?code=auth-code-1&state=" + state,
		"proxy_ticket": "ticket-1",
	})
	if exResp.GetStatus() != http.StatusOK {
		t.Fatalf("exchange status=%d body=%s", exResp.GetStatus(), string(exResp.GetBody()))
	}
	if got := gjson.GetBytes(exResp.GetBody(), "data.credentials.access_token").String(); got != "at-oauth" {
		t.Fatalf("unexpected access_token: %q", got)
	}
	if got := gjson.GetBytes(exResp.GetBody(), "data.credentials.email").String(); got != "oauth@example.com" {
		t.Fatalf("unexpected email: %q", got)
	}
}

func TestDeviceFlowAndSSOConvertRoutes(t *testing.T) {
	pollCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			if !strings.Contains(r.Header.Get("Cookie"), "sso=valid-sso") {
				w.Header().Set("Location", "/sign-in")
				w.WriteHeader(http.StatusFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case "/oauth2/device/code":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"device_code":"dc-1","user_code":"ABCD-EFGH","verification_uri":"https://accounts.x.ai/device","verification_uri_complete":"https://accounts.x.ai/device?user_code=ABCD-EFGH","interval":5,"expires_in":600}`))
		case "/oauth2/device/verify", "/oauth2/device/approve":
			w.WriteHeader(http.StatusOK)
		case "/oauth2/token":
			if r.Header.Get("x-grok-client-surface") != "ui" {
				http.Error(w, "missing x-grok-client-surface", http.StatusBadRequest)
				return
			}
			pollCount++
			w.Header().Set("Content-Type", "application/json")
			if pollCount == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"slow_down"}`))
				return
			}
			if pollCount == 2 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"at-dev","refresh_token":"rt-dev","expires_in":3600}`))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	_, h := startTestPlugin(t, Endpoints{Auth: srv.URL, Accounts: srv.URL, CLIBase: srv.URL + "/v1", APIBase: srv.URL + "/v1"})

	// Device start + pending + complete.
	st := callRoute(t, h, "/auth/device/start", map[string]any{"proxy_ticket": "t1"})
	if st.GetStatus() != http.StatusOK {
		t.Fatalf("device start failed: %d %s", st.GetStatus(), string(st.GetBody()))
	}
	sid := gjson.GetBytes(st.GetBody(), "data.session_id").String()

	p1 := callRoute(t, h, "/auth/device/poll", map[string]any{"session_id": sid, "proxy_ticket": "t1"})
	if gjson.GetBytes(p1.GetBody(), "data.status").String() != "pending" || gjson.GetBytes(p1.GetBody(), "data.interval").Int() != 10 {
		t.Fatalf("expected slow_down to bump interval to 10, got %s", string(p1.GetBody()))
	}
	p2 := callRoute(t, h, "/auth/device/poll", map[string]any{"session_id": sid, "proxy_ticket": "t1"})
	if gjson.GetBytes(p2.GetBody(), "data.status").String() != "pending" || gjson.GetBytes(p2.GetBody(), "data.interval").Int() != 10 {
		t.Fatalf("expected persisted interval 10 on subsequent pending poll, got %s", string(p2.GetBody()))
	}
	p3 := callRoute(t, h, "/auth/device/poll", map[string]any{"session_id": sid, "proxy_ticket": "t1"})
	if gjson.GetBytes(p3.GetBody(), "data.status").String() != "complete" {
		t.Fatalf("expected complete, got %s", string(p3.GetBody()))
	}

	// SSO invalid rejected.
	badSSO := callRoute(t, h, "/auth/sso/convert", map[string]any{"sso_token": "expired", "proxy_ticket": "t1"})
	if badSSO.GetStatus() != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid sso, got %d", badSSO.GetStatus())
	}

	// SSO valid converted to OAuth token bundle.
	okSSO := callRoute(t, h, "/auth/sso/convert", map[string]any{"sso_token": "sso=valid-sso", "proxy_ticket": "t1"})
	if okSSO.GetStatus() != http.StatusOK {
		t.Fatalf("sso convert failed: %d %s", okSSO.GetStatus(), string(okSSO.GetBody()))
	}
	if got := gjson.GetBytes(okSSO.GetBody(), "data.credentials.access_token").String(); got != "at-dev" {
		t.Fatalf("unexpected sso converted token: %q", got)
	}
}

func TestBuildModelsRequest(t *testing.T) {
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.BuildModelsRequest(context.Background(), &pluginv1.BuildModelsRequestRequest{
		Account: &pluginv1.Account{
			Id:              5,
			Type:            TypeOAuth,
			CredentialsJson: `{"access_token":"at-models"}`,
		},
	})
	if err != nil {
		t.Fatalf("BuildModelsRequest: %v", err)
	}
	if res.GetMethod() != http.MethodGet || res.GetUrl() != DefaultCLIBaseURL+"/models" {
		t.Fatalf("unexpected models request: %s %s", res.GetMethod(), res.GetUrl())
	}
	if res.GetHeaders()["x-grok-client-version"] != OfficialCLIVersion {
		t.Fatalf("missing CLI version header: %v", res.GetHeaders())
	}
}
