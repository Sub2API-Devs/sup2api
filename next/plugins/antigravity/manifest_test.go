package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/antigravity"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest/check"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

func TestManifestPassesCoreChecks(t *testing.T) {
	var m manifest.Manifest
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		t.Fatalf("manifest.json: %v", err)
	}
	fields, _ := check.Fields(check.Validate(&m, packageFiles(t), check.ValidateOptions{Tooling: true}))
	for _, f := range fields {
		t.Errorf("%s: %s (%s)", f.Field, f.Message, f.Code)
	}
}

func TestManifestShape(t *testing.T) {
	dec := json.NewDecoder(bytes.NewReader(manifestJSON))
	dec.DisallowUnknownFields()
	var m manifest.Manifest
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("manifest.json: %v", err)
	}
	if m.Key != "antigravity" || m.Version != antigravity.Version || m.Publisher != "sub2api" ||
		m.Runtime != "grpc" || m.APIVersion != manifest.APIVersion {
		t.Fatalf("key/version/publisher/runtime = %s %s %s %s", m.Key, m.Version, m.Publisher, m.Runtime)
	}
	if m.HostCompat != ">=0.3.34 <0.4.0" || m.HostUICompat != "^4.5" {
		t.Fatalf("hostCompat = %q hostUICompat = %q", m.HostCompat, m.HostUICompat)
	}
	if m.Icon != "assets/antigravity.svg" {
		t.Fatalf("icon = %q", m.Icon)
	}
	if len(m.Platforms) != 0 || m.Database != nil || len(m.ExternalServices) != 0 {
		t.Fatalf("platforms=%+v database=%+v externalServices=%+v, want empty", m.Platforms, m.Database, m.ExternalServices)
	}
	if !strings.Contains(m.Description["en"], "do not pool several people's accounts or resell") ||
		!strings.Contains(m.Description["zh"], "不得把多人账号做成号池对外出售") {
		t.Fatalf("description must state the own-use boundary: %v", m.Description)
	}

	wantCaps := []string{manifest.CapPlatformAdapter, manifest.CapHTTPRoutes, manifest.CapAppEvents}
	var caps []string
	for _, c := range m.Capabilities {
		caps = append(caps, c.ID)
	}
	if !slices.Equal(caps, wantCaps) {
		t.Fatalf("capabilities = %v, want %v", caps, wantCaps)
	}
	wantEvents := []string{"account.created", "account.updated", "account.deleted"}
	if m.Events == nil || !slices.Equal(m.Events.Subscribe, wantEvents) || m.Events.BatchSize != 100 {
		t.Fatalf("events = %+v", m.Events)
	}

	if len(m.AccountTypes) != 1 || m.AccountTypes[0].ID != antigravity.TypeOAuth {
		t.Fatalf("accountTypes = %+v", m.AccountTypes)
	}
	at := m.AccountTypes[0]
	if at.Form.Mode != "native" || at.Form.Component != "AntigravityAuthForm" {
		t.Fatalf("account form = %+v", at.Form)
	}
	if len(at.UpstreamFields) != 0 || !slices.Equal(at.SensitiveFields, []string{"account_api_key", "refresh_token", "access_token"}) {
		t.Fatalf("upstreamFields=%v sensitiveFields=%v", at.UpstreamFields, at.SensitiveFields)
	}
	if !at.ModelAvailability || !at.ProxyTest || at.Quota == nil || !at.Quota.Query || len(at.Quota.Windows) != 2 ||
		at.Quota.Windows[0].Key != "5h" || at.Quota.Windows[1].Key != "7d" {
		t.Fatalf("modelAvailability=%v proxyTest=%v quota=%+v", at.ModelAvailability, at.ProxyTest, at.Quota)
	}
	wantModels := []string{
		"gemini-4-carbon",
		"gemini-4-carbon-high",
		"gemini-4-argon",
		"gemini-4-hydrogen",
		"gemini-3.8-flash",
		"gemini-3.1-pro-preview",
		"gemini-3-pro-preview",
		"gemini-3-flash-preview",
		"gemini-2.5-pro",
		"gemini-2.5-flash",
		"gemini-2.5-flash-lite",
		"claude-opus-5-5",
		"claude-sonnet-5-5",
	}
	if !slices.Equal(at.DefaultModels, wantModels) {
		t.Fatalf("defaultModels = %v, want %v", at.DefaultModels, wantModels)
	}
	if !slices.Equal(at.SuggestedProtocols, []string{"openai.chat", "openai.responses", "anthropic.messages"}) {
		t.Fatalf("suggestedProtocols = %v", at.SuggestedProtocols)
	}
	wantEndpoints := []string{
		"generate_content",
		"stream_generate_content",
		"count_tokens",
		"generate_content_v1",
		"stream_generate_content_v1",
		"count_tokens_v1",
	}
	if len(at.Platforms) != 1 || at.Platforms[0].Platform != "gemini" ||
		at.Platforms[0].Answer != manifest.AnswerPassthrough ||
		!slices.Equal(at.Platforms[0].Endpoints, wantEndpoints) {
		t.Fatalf("platforms = %+v", at.Platforms)
	}

	pluginsdktest.SettingsSecrets(t, manifestJSON, manifest.SecretField{Path: []string{"hub_api_key"}, Credential: true})
	if st := m.UI.Settings; st == nil || st.Mode != "native" || st.Component != "AntigravitySettings" ||
		!slices.Equal(st.UpstreamFields, []string{"hub_base_url"}) {
		t.Fatalf("ui.settings = %+v", st)
	}

	wantSlots := [][3]string{
		{"account.list.quota", "AntigravityPlanBadge", "antigravity:view"},
		{"account.list.quota", "AntigravityIssueBadge", "antigravity:view"},
		{"account.detail.tabs", "AntigravityAccountTab", "antigravity:view"},
	}
	if len(m.UI.Slots) != len(wantSlots) {
		t.Fatalf("slots = %+v", m.UI.Slots)
	}
	for i, sl := range m.UI.Slots {
		if [3]string{sl.Slot, sl.Component, sl.Permission} != wantSlots[i] || !slices.Equal(sl.AccountTypes, []string{antigravity.TypeOAuth}) {
			t.Errorf("slot %d = %+v", i, sl)
		}
	}
	if len(m.UI.AccountActions) != 1 {
		t.Fatalf("accountActions = %+v", m.UI.AccountActions)
	}
	act := m.UI.AccountActions[0]
	if act.ID != "issue-recovery" || act.Component != "AntigravityIssueModal" || act.Route != "" ||
		act.Permission != "antigravity:manage" || !check.KnownIcon(act.Icon) ||
		!slices.Equal(act.AccountTypes, []string{antigravity.TypeOAuth}) {
		t.Fatalf("accountAction = %+v", act)
	}

	perms := map[string]manifest.HostPermission{}
	for _, perm := range m.HostPermissions {
		perms[perm.ID] = perm
	}
	wantPerms := []string{"platform.register", "accounts.auto_state", "kv", "events", "routes.admin", "ui.native"}
	for _, id := range wantPerms {
		if _, ok := perms[id]; !ok {
			t.Errorf("missing hostPermission %s", id)
		}
	}
	for _, forbidden := range []string{"exec", "net", "net.direct", "accounts.probe", "broadcast"} {
		if _, ok := perms[forbidden]; ok {
			t.Errorf("forbidden hostPermission %s declared", forbidden)
		}
	}
	if len(perms) != len(wantPerms) {
		t.Errorf("hostPermissions = %v", perms)
	}

	wantRoutes := []struct {
		method, path, permission string
		accounts                 *manifest.RouteAccounts
	}{
		{http.MethodPost, antigravity.HubTestPath, "antigravity:manage", nil},
		{http.MethodGet, antigravity.HubSettingsRoutePath, "antigravity:view", nil},
		{http.MethodPut, antigravity.HubSettingsRoutePath, "antigravity:manage", nil},
		{http.MethodPost, antigravity.AccountRemotePath, "antigravity:view", &manifest.RouteAccounts{Action: manifest.AccountsRead, From: []string{"body:account_id"}}},
		{http.MethodPost, antigravity.GoogleStartPath, "antigravity:manage", nil},
		{http.MethodPost, antigravity.GoogleExchangePath, "antigravity:manage", nil},
		{http.MethodPost, antigravity.TokenImportPath, "antigravity:manage", nil},
		{http.MethodPost, antigravity.KeyVerifyPath, "antigravity:manage", nil},
		{http.MethodPost, antigravity.SubscriptionSummaryPath, "antigravity:view", &manifest.RouteAccounts{Action: manifest.AccountsRead, From: []string{"body:account_ids"}}},
		{http.MethodPost, antigravity.IssueSummaryPath, "antigravity:view", &manifest.RouteAccounts{Action: manifest.AccountsRead, From: []string{"body:account_ids"}}},
		{http.MethodPost, antigravity.IssueProbePath, "antigravity:manage", &manifest.RouteAccounts{Action: manifest.AccountsUpdate, From: []string{"body:account_id"}}},
	}
	if len(m.Routes) != len(wantRoutes) {
		t.Fatalf("routes = %+v", m.Routes)
	}
	p, err := antigravity.New(manifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range m.Routes {
		if r.Method != wantRoutes[i].method || r.Path != wantRoutes[i].path || r.Scope != "admin" || r.Permission != wantRoutes[i].permission {
			t.Errorf("route %d = %+v", i, r)
		}
		if got := manifest.EffectiveRouteAccounts(&m, r); !reflect.DeepEqual(got, wantRoutes[i].accounts) {
			t.Errorf("route %s accounts = %+v, want %+v", r.Path, got, wantRoutes[i].accounts)
		}
		resp, err := p.HandleHTTP(context.Background(), &pluginv1.HTTPRequest{Method: r.Method, Path: r.Path, RoutePath: r.Path, Body: []byte(`{}`)})
		if err != nil || resp.GetStatus() == http.StatusNotFound {
			t.Errorf("route %s %s is not served: %v %s", r.Method, r.Path, err, resp.GetBody())
		}
	}
}

func TestManifestServes(t *testing.T) {
	p, err := antigravity.New(manifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{Manifest: manifestJSON})
	if h.Info.GetPluginKey() != "antigravity" {
		t.Fatalf("info = %v", h.Info)
	}
	for _, c := range []string{manifest.CapPlatformAdapter, manifest.CapHTTPRoutes, manifest.CapAppEvents} {
		if !slices.Contains(h.Info.GetCapabilities(), c) {
			t.Errorf("capability %s missing from %v", c, h.Info.GetCapabilities())
		}
	}
	if health, err := p.Health(context.Background()); err != nil || !health.GetHealthy() {
		t.Fatalf("Health() = %v, %v; want healthy", health, err)
	}
}

func packageFiles(t *testing.T) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case p == ".":
			return nil
		case strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules":
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		case d.IsDir() || !d.Type().IsRegular() || strings.HasSuffix(p, ".go"):
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(p)] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}
