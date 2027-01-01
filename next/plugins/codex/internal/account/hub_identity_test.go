package account

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// hubHolding is a harness whose codex-hub answers with settings; sent is the last body put to it.
func hubHolding(t *testing.T, settings string) (h *accountTestHarness, sent *gjson.Result) {
	h, sent = startAccountHarness(t), &gjson.Result{}
	h.settings.HubAPIKey = "cxh_adm_identity"
	h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if in.GetMethod() == http.MethodPut {
			*sent = gjson.ParseBytes(in.GetBody())
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{}`)}, nil
		}
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":` + settings + `}`)}, nil
	}
	return h, sent
}

// A hub older than the required identity answers an empty one and sends the built-in one.
func TestIdentityOfTheHubIsShown(t *testing.T) {
	builtIn := persona.Agent{UserAgent: persona.DefaultUserAgent, Originator: persona.DefaultOriginator}
	for name, tc := range map[string]struct {
		hub, ua, originator string
		sends               persona.Agent
	}{
		"older hub, empty":      {`"configured_user_agent":"","configured_originator":"","user_agent":"resolved/1"`, persona.DefaultUserAgent, "", builtIn},
		"no identity fields":    {`"telemetry_enabled":false`, persona.DefaultUserAgent, "", builtIn},
		"default":               {`"configured_user_agent":"` + persona.DefaultUserAgent + `","configured_originator":"Codex Desktop"`, persona.DefaultUserAgent, "Codex Desktop", builtIn},
		"User-Agent only":       {`"configured_user_agent":"codex-tui/0.180.0 (Linux; x86_64) xterm","configured_originator":""`, "codex-tui/0.180.0 (Linux; x86_64) xterm", "", persona.Agent{UserAgent: "codex-tui/0.180.0 (Linux; x86_64) xterm", Originator: "codex-tui"}},
		"User-Agent, no key":    {`"configured_user_agent":"ua/1"`, "ua/1", "", persona.Agent{UserAgent: "ua/1", Originator: persona.DefaultOriginator}},
		"older hub, originator": {`"configured_user_agent":"","configured_originator":"ops"`, persona.DefaultUserAgent, "ops", persona.Agent{UserAgent: persona.DefaultUserAgent, Originator: "ops"}},
	} {
		t.Run(name, func(t *testing.T) {
			h, sent := hubHolding(t, `{"session_pool_size":4,`+tc.hub+`}`)
			shown := gjson.GetBytes(h.Do(http.MethodGet, HubSettingsRoutePath, nil, nil).GetBody(), "data.settings")
			if shown.Get("user_agent").Str != tc.ua || shown.Get("originator").Str != tc.originator {
				t.Errorf("shown %s", shown.Raw)
			}
			if got := h.svc.EffectiveRemoteSettings().ResolveDefaultAgent(); got != tc.sends {
				t.Errorf("accounts send %+v, want %+v", got, tc.sends)
			}
			// Saving another setting leaves the identity as it is.
			r := h.Do(http.MethodPut, HubSettingsRoutePath, nil, map[string]any{"session_pool_size": 9})
			if r.GetStatus() != http.StatusOK || sent.Get("session_pool_size").Int() != 9 ||
				sent.Get("user_agent").Str != tc.ua || sent.Get("originator").Str != tc.originator {
				t.Errorf("PUT = %d %s, sent %s", r.GetStatus(), r.GetBody(), sent.Raw)
			}
		})
	}
}

func TestPutHubSettingsRefusesAnEmptyUserAgent(t *testing.T) {
	h, sent := hubHolding(t, `{"session_pool_size":4}`)
	r := h.Do(http.MethodPut, HubSettingsRoutePath, nil, map[string]any{"user_agent": " ", "originator": ""})
	if body := string(r.GetBody()); r.GetStatus() != http.StatusBadRequest ||
		!strings.Contains(body, `"user_agent"`) || !strings.Contains(body, "user_agent 不能为空") || sent.Raw != "" {
		t.Errorf("PUT = %d %s, sent %s", r.GetStatus(), r.GetBody(), sent.Raw)
	}
}
