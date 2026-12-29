package account

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const hubSecret = "cxh_ak_secret_0123456789"

// Codex Hub answers {"error":{"message":"English / 中文: detail"}}. The page splits a
// message at " / ", so the JSON around it must not reach the text.
func TestHubFailuresCarryTheMessageNotTheJSON(t *testing.T) {
	body := `{"error":{"code":"upstream_error","message":"usage query failed / 查询上游用量失败: key ` + hubSecret + `"}}`
	want := func(en, zh string) string {
		return en + " / " + zh + ": usage query failed / 查询上游用量失败: key "
	}
	for _, tc := range []struct {
		name string
		text func(body string) string
		want string
	}{
		{"account request", func(b string) string {
			r := hubAccountFailure(&pluginv1.ExecutionHTTPResponse{Status: 502, Body: []byte(b)}, hubSecret)
			return gjson.GetBytes(r.GetBody(), "error.message").Str
		}, want("Codex Hub answered status 502", "Codex Hub 返回状态 502")},
		{"health probe", func(b string) string {
			h := startAccountHarness(t)
			h.fetchFn = func(context.Context, *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
				return &pluginv1.ExecutionHTTPResponse{Status: 502, Body: []byte(b)}, nil
			}
			r := h.Do(http.MethodPost, HubTestPath, nil, map[string]any{"hub_base_url": "https://hub.codex.test", "hub_api_key": hubSecret})
			return gjson.GetBytes(r.GetBody(), "error.message").Str
		}, want("Codex Hub returned HTTP 502", "Codex Hub 返回 HTTP 502")},
		{"usage", func(b string) string {
			return usageStatusMessage(502, []byte(b), hubSecret)
		}, want("usage endpoint status 502", "用量接口返回状态 502")},
		{"settings push", func(b string) string {
			h := startAccountHarness(t)
			h.fetchFn = func(context.Context, *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
				return &pluginv1.ExecutionHTTPResponse{Status: 502, Body: []byte(b)}, nil
			}
			return h.svc.PushSettingsToHub(context.Background(), "https://hub.codex.test", hubSecret, persona.DefaultSettings()).Error()
		}, want("Codex Hub returned HTTP 502", "Codex Hub 返回 HTTP 502")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.text(body)
			if !strings.HasPrefix(got, tc.want) || strings.ContainsAny(got, `{}"`) || strings.Contains(got, hubSecret) {
				t.Errorf("text = %q, want %q and a redacted key", got, tc.want)
			}
			// Without a message the start of the body is all there is to show.
			if got := tc.text("<html>bad gateway " + hubSecret); !strings.Contains(got, "<html>bad gateway") || strings.Contains(got, hubSecret) {
				t.Errorf("text without a message = %q", got)
			}
		})
	}
}

// Bodies of codex-hub's handleHealthz and handleOverview.
const (
	hubHealthzBody  = `{"bridge_healthy":true,"db_healthy":true,"status":"ok","valkey_healthy":true}`
	hubOverviewBody = `{"data":{"active":4,"auth_expired":0,"error":0,"rate_limited":1,"telemetry_online":2,"total_accounts":5}}`
)

// Any web server can answer 200: the test passes only for the answers of a Codex Hub.
func TestHubTestRefusesOtherServices(t *testing.T) {
	const address = "check the service URL / "
	for _, tc := range []struct {
		name, key, healthz, overview string
		ok                           bool
	}{
		{"hub with key", "cxh_adm_1", hubHealthzBody, hubOverviewBody, true},
		{"hub without key", "", hubHealthzBody, "", true},
		{"empty hub", "cxh_adm_1", hubHealthzBody, `{"data":{"total_accounts":0,"active":0}}`, true},
		{"hub behind a proxy answering /healthz itself", "cxh_adm_1", "ok", hubOverviewBody, true},
		{"page with key", "cxh_adm_1", "<html>", "<html>", false},
		{"page without key", "", "<html>", "", false},
		{"other JSON with key", "cxh_adm_1", `{"status":"ok"}`, `{"data":{"total":5,"active":4}}`, false},
		{"list with key", "cxh_adm_1", `{"status":"ok"}`, `{"data":[]}`, false},
		{"other JSON without key", "", `{"status":"ok"}`, "", false},
		{"empty answer without key", "", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startAccountHarness(t)
			h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
				body := tc.healthz
				if strings.HasSuffix(in.GetUrl(), subhubclient.HubOverviewPath) {
					body = tc.overview
				}
				return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(body)}, nil
			}
			r := h.Do(http.MethodPost, HubTestPath, nil, map[string]any{"hub_base_url": "https://hub.codex.test", "hub_api_key": tc.key})
			if tc.ok {
				if r.GetStatus() != http.StatusOK {
					t.Fatalf("a Codex Hub is refused: %d %s", r.GetStatus(), r.GetBody())
				}
				return
			}
			if msg := gjson.GetBytes(r.GetBody(), "error.message").Str; r.GetStatus() != http.StatusBadGateway ||
				!strings.Contains(msg, address) || !strings.HasSuffix(msg, "请检查服务地址") {
				t.Fatalf("another service passes: %d %s", r.GetStatus(), r.GetBody())
			}
		})
	}
}
