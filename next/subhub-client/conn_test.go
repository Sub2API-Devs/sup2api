package subhubclient

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestNormalizeBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "  ": "",
		"https://hub.test": "https://hub.test", " HTTPS://hub.test/// ": "https://hub.test", "http://1.2.3.4:18900/": "http://1.2.3.4:18900",
		"hub.test": "https://hub.test", "10.0.0.1": "http://10.0.0.1", "hub:18900": "http://hub:18900", "localhost": "http://localhost",
		"[::1]:80":                "http://[::1]:80",
		"https://hub.test/codex/": "https://hub.test/codex", "hub.test/a/b//": "https://hub.test/a/b", "HTTPS://Hub.Test:8443/sub": "https://Hub.Test:8443/sub",
		"hub:18900/codex": "http://hub:18900/codex", "https://hub.test/a%2Fb/": "https://hub.test/a%2Fb", "https://hub.test/v1..2": "https://hub.test/v1..2",
	} {
		if got, err := NormalizeBaseURL(in); err != nil || got != want {
			t.Errorf("%q: %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"ftp://hub.test", "https://", "https://hub.test/a/../b", "https://hub.test/..", "https://hub.test/%2e%2e/b", "https://hub.test/base?a=1", "https://hub.test/base#f", "https://hub.test?a=1", "https://hub.test?", "https://hub.test#f",
		"https://user:secret@hub.test", "https://hub.test:0", "https://hub.test:99999", "https://hub .test", "http://user:secret@h:x",
	} {
		got, err := NormalizeBaseURL(in)
		if err == nil || got != "" || strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: %q, %v; want it refused", in, got, err)
		}
	}
}

func TestSendJSON(t *testing.T) {
	h := newFakeHost()
	h.hub = func(*pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		return answer(200, `{}`)
	}
	_, err := SendJSON(t.Context(), h, Request{Method: "PUT", URL: "https://h/x", Bearer: " k ", Headers: map[string]string{"X-A": "1", "X-B": ""},
		Payload: map[string]any{"a": 1}, Background: true})
	if err != nil {
		t.Fatal(err)
	}
	r := h.requests[0]
	if r.GetMethod() != "PUT" || string(r.GetBody()) != `{"a":1}` || !r.GetBackground() || r.GetHeaders()["Authorization"] != "Bearer k" ||
		r.GetHeaders()["Content-Type"] != "application/json" || r.GetHeaders()["X-A"] != "1" || len(r.GetHeaders()) != 4 {
		t.Errorf("request %v", r)
	}
	if _, err := SendJSON(t.Context(), nil, Request{}); err == nil {
		t.Error("no error without a host")
	}
}

func TestUnwrapData(t *testing.T) {
	for in, want := range map[string]string{
		`{"data":{"a":1}}`: `{"a":1}`, `{"data": [1]}`: `[1]`, `{"data":"x"}`: `{"data":"x"}`, `{"a":1}`: `{"a":1}`, `[1]`: `[1]`, `<html>`: ``,
	} {
		if got := string(UnwrapData([]byte(in))); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestMapHTTPFailure(t *testing.T) {
	resp := func(st int, body string) *pluginv1.ExecutionHTTPResponse {
		return &pluginv1.ExecutionHTTPResponse{Status: int32(st), Body: []byte(body)}
	}
	for name, tc := range map[string]struct {
		r      *pluginv1.ExecutionHTTPResponse
		err    error
		status int
		code   string
	}{
		"401":           {resp(401, errorBody("bad_key", "no")), nil, 400, "bad_key"},
		"403":           {resp(403, ``), nil, 400, "hub_auth_rejected"},
		"404":           {resp(404, errorBody("account_not_found", "no")), nil, 404, "account_not_found"},
		"409":           {resp(409, ``), nil, 409, "hub_rejected"},
		"422":           {resp(422, ``), nil, 400, "hub_rejected"},
		"500":           {resp(500, `oops key-1234`), nil, 502, "upstream_error"},
		"302":           {resp(302, ``), nil, 502, "upstream_error"},
		"no connection": {&pluginv1.ExecutionHTTPResponse{TransportError: "dial http://u:p@h key-1234"}, nil, 502, "hub_unreachable"},
		"private":       {&pluginv1.ExecutionHTTPResponse{TransportError: "is a private, loopback address"}, nil, 400, "ssrf_private_upstream_blocked"},
		"not saved":     {nil, status.Error(codes.PermissionDenied, "not in ui.settings.upstreamFields"), 400, "hub_url_not_saved"},
		"host error":    {nil, errors.New("rpc key-1234"), 503, "unavailable"},
	} {
		got := MapHTTPFailure(newID, tc.r, tc.err, "key-1234")
		code, msg := decodeError(t, got)
		if int(got.GetStatus()) != tc.status || code != tc.code || msg == "" || strings.Contains(msg, "key-1234") || strings.Contains(msg, "u:p@") {
			t.Errorf("%s: %d %s %q", name, got.GetStatus(), code, msg)
		}
	}
	if got := MapHTTPFailure(newID, resp(204, ``), nil); got != nil {
		t.Errorf("a success is a failure: %v", got)
	}
}

func TestRedactSecrets(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		secrets  []string
	}{
		{"a gkh_ak_1 b", "a [REDACTED] b", []string{" gkh_ak_1 "}},
		{"q=a%2Fb%3D1", "q=[REDACTED]", []string{"a/b=1"}},
		{"abc", "abc", []string{"abc", "", MaskedSecret}},
		{"via socks5://u:p@h:1", "via socks5://***@h:1", nil},
		{"http%3A%2F%2Fu%3Ap%40h", "http%3A%2F%2F***%40h", nil},
		{"login user:pass1 failed", "login [REDACTED] failed", []string{"http://user:pass1@h:1"}},
	} {
		if got := RedactSecrets(tc.in, tc.secrets...); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestHandleTestConnection(t *testing.T) {
	const saved, savedKey = "https://hub.test", "gkh_adm_saved"
	hub := map[string]string{HubHealthzPath: `{"status":"ok"}`, HubOverviewPath: `{"data":{"total_accounts":3,"active":2}}`}
	for name, tc := range map[string]struct {
		body   string
		hub    map[string]string // path -> body; missing: 401
		status int
		code   string
		auth   string // key the hub was given
	}{
		"saved":              {``, hub, 200, "", savedKey},
		"masked key":         {`{"hub_api_key":"******"}`, hub, 200, "", savedKey},
		"another key":        {`{"hub_api_key":"gkh_adm_new"}`, hub, 200, "", "gkh_adm_new"},
		"no key":             {`{"hub_api_key":""}`, hub, 200, "", ""},
		"another address":    {`{"hub_base_url":"https://new.test","hub_api_key":"gkh_adm_new"}`, hub, 200, "", "gkh_adm_new"},
		"saved key, new url": {`{"hub_base_url":"https://evil.test"}`, hub, 400, "invalid_argument", ""},
		"masked, new url":    {`{"hub_base_url":"https://evil.test","hub_api_key":"******"}`, hub, 400, "invalid_argument", ""},
		"bad url":            {`{"hub_base_url":"ftp://x"}`, hub, 400, "invalid_argument", ""},
		"no url":             {`{"hub_base_url":""}`, hub, 400, "hub_not_configured", ""},
		"bad key":            {`{"hub_api_key":"a b"}`, hub, 400, "invalid_argument", ""},
		"bad json":           {`{`, hub, 400, "invalid_argument", ""},
		"key rejected":       {``, map[string]string{HubHealthzPath: `{"status":"ok"}`}, 400, "hub_auth_rejected", savedKey},
		"another service":    {``, map[string]string{HubHealthzPath: `<html>`}, 502, "not_a_hub", ""},
		"unhealthy":          {``, map[string]string{}, 502, "hub_unhealthy", ""},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost()
			auth := ""
			h.hub = func(r *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
				auth += strings.TrimPrefix(r.GetHeaders()["Authorization"], "Bearer ")
				body, ok := tc.hub["/"+strings.SplitN(r.GetUrl(), "/", 4)[3]]
				if !ok {
					return answer(http.StatusUnauthorized, errorBody("no", "no"))
				}
				return answer(200, body)
			}
			ct := ConnectionTest{Identity: newID, Host: h.fn(), Saved: func() (string, string) { return saved, savedKey }}
			resp, err := ct.HandleTestConnection(t.Context(), consoleRequest(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			code, msg := decodeError(t, resp)
			if int(resp.GetStatus()) != tc.status || auth != tc.auth || tc.status != 200 && code != tc.code {
				t.Fatalf("%d %s %s; the hub was given %q", resp.GetStatus(), code, msg, auth)
			}
			var out ConnectionTestResult
			if tc.status != 200 {
				return
			}
			if err := json.Unmarshal(UnwrapData(resp.GetBody()), &out); err != nil {
				t.Fatal(err)
			}
			if checked := tc.auth != ""; !out.HealthOK || out.AuthOK != checked || out.AuthChecked != checked ||
				checked && (*out.TotalAccounts != 3 || *out.ActiveAccounts != 2) {
				t.Errorf("result %+v", out)
			}
		})
	}
	req := consoleRequest(``)
	req.Caller = nil
	if resp, _ := (ConnectionTest{}).HandleTestConnection(t.Context(), req); resp.GetStatus() != 401 {
		t.Errorf("without a user: %d", resp.GetStatus())
	}
	if resp, _ := (ConnectionTest{}).HandleTestConnection(t.Context(), consoleRequest(``)); resp.GetStatus() != 503 {
		t.Errorf("before Init: %d", resp.GetStatus())
	}
}
