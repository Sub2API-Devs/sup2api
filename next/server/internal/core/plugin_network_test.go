package core

import (
	"context"
	"net/url"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

type stubNetworkAccess struct {
	blocked string
}

func (s stubNetworkAccess) PluginRequestRefusal(_ context.Context, _ string, target *url.URL) string {
	if target.Hostname() == s.blocked {
		return "blocked by policy"
	}
	return ""
}

func TestCheckPluginUpstreamWithSettings(t *testing.T) {
	ctx := context.Background()
	m := &manifest.Manifest{
		ExternalServices: []string{"api.example.com"},
		AccountTypes:     []manifest.AccountType{{ID: "oauth", UpstreamFields: []string{}}},
		UI: &manifest.UI{
			Settings: &manifest.Form{
				Mode:           "native",
				Component:      "Settings",
				UpstreamFields: []string{"hub_base_url"},
			},
		},
	}
	settingsJSON := `{"hub_base_url":"https://hub.example.com:18900"}`

	if ce := CheckPluginUpstream(ctx, nil, "codex", m, "https://hub.example.com:18900/v1/responses", "oauth"); ce == nil || ce.Details["reason"] != ReasonUpstreamHostNotAllowed {
		t.Fatalf("CheckPluginUpstream without settings should refuse hub host: %v", ce)
	}
	if ce := CheckPluginUpstreamWithSettings(ctx, nil, "codex", m, settingsJSON, "https://hub.example.com:18900/v1/responses", "oauth"); ce != nil {
		t.Fatalf("CheckPluginUpstreamWithSettings rejected configured hub host: %v", ce)
	}
	if ce := CheckPluginUpstreamWithSettings(ctx, stubNetworkAccess{blocked: "hub.example.com"}, "codex", m, settingsJSON, "https://hub.example.com:18900/v1/responses", "oauth"); ce == nil || ce.Details["reason"] != ReasonUpstreamHostBlocked {
		t.Fatalf("CheckPluginUpstreamWithSettings missed network access block: %v", ce)
	}
}

func TestCheckPluginSettingsUpstream(t *testing.T) {
	ctx := context.Background()
	m := &manifest.Manifest{
		ExternalServices: []string{"api.example.com"},
		AccountTypes:     []manifest.AccountType{{ID: "oauth", UpstreamFields: []string{"base_url"}}},
		UI: &manifest.UI{
			Settings: &manifest.Form{
				Mode:           "native",
				Component:      "Settings",
				UpstreamFields: []string{"hub_base_url"},
			},
		},
	}
	settingsJSON := `{"hub_base_url":"https://hub.example.com:18900"}`

	if ce := CheckPluginSettingsUpstream(ctx, nil, "codex", m, settingsJSON, "https://hub.example.com:18900/api/v1/settings"); ce != nil {
		t.Fatalf("CheckPluginSettingsUpstream rejected configured hub host: %v", ce)
	}
	// externalServices hosts are NOT admitted for SendPluginRequest.
	if ce := CheckPluginSettingsUpstream(ctx, nil, "codex", m, settingsJSON, "https://api.example.com/v1/models"); ce == nil || ce.Details["reason"] != ReasonUpstreamHostNotAllowed {
		t.Fatalf("CheckPluginSettingsUpstream must refuse externalServices host: %v", ce)
	}
	// Subdomain or unconfigured settings are refused.
	for _, tc := range []struct {
		cfg string
		url string
	}{
		{settingsJSON, "https://sub.hub.example.com:18900/api/v1/settings"},
		{`{}`, "https://hub.example.com:18900/api/v1/settings"},
		{settingsJSON, "not-a-url"},
	} {
		if ce := CheckPluginSettingsUpstream(ctx, nil, "codex", m, tc.cfg, tc.url); ce == nil || ce.Details["reason"] != ReasonUpstreamHostNotAllowed {
			t.Fatalf("CheckPluginSettingsUpstream(%q, %q) = %v, want %s", tc.cfg, tc.url, ce, ReasonUpstreamHostNotAllowed)
		}
	}
	if ce := CheckPluginSettingsUpstream(ctx, stubNetworkAccess{blocked: "hub.example.com"}, "codex", m, settingsJSON, "https://hub.example.com:18900/api/v1/settings"); ce == nil || ce.Details["reason"] != ReasonUpstreamHostBlocked {
		t.Fatalf("CheckPluginSettingsUpstream missed network access block: %v", ce)
	}
}
