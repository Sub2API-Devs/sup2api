package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/plugins/grok-build/internal/grokbuild"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest/check"
)

func TestManifestPassesCoreChecks(t *testing.T) {
	dec := json.NewDecoder(bytes.NewReader(manifestJSON))
	dec.DisallowUnknownFields()
	var m manifest.Manifest
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("manifest.json decode: %v", err)
	}
	if m.Key != "grok_build" || m.Version != grokbuild.Version || grokbuild.Version != "0.4.1" || m.Runtime != "grpc" {
		t.Fatalf("unexpected manifest identity: key=%s version=%s runtime=%s", m.Key, m.Version, m.Runtime)
	}
	// Core 0.3.33: the first to take the form of /grok/v1/stt (request.multipart, CONTRACTS §180).
	if m.HostCompat != ">=0.3.33 <0.4.0" {
		t.Fatalf("hostCompat = %s", m.HostCompat)
	}
	wantRes := manifest.Resources{MemoryMB: 128, CPU: 0.5, MaxThreads: 128, MaxOpenFiles: 4096}
	if m.Resources == nil || *m.Resources != wantRes {
		t.Fatalf("resources = %+v, want %+v", m.Resources, wantRes)
	}
	files := map[string][]byte{}
	if svg, err := os.ReadFile(filepath.Join("assets", "grok.svg")); err == nil {
		files["assets/grok.svg"] = svg
	}
	fields, _ := check.Fields(check.Validate(&m, files, check.ValidateOptions{Tooling: true}))
	for _, f := range fields {
		t.Errorf("%s: %s (%s)", f.Field, f.Message, f.Code)
	}

	// Only the 3 official Grok Build login types exist (grok_apikey removed).
	var gotTypes []string
	for _, at := range m.AccountTypes {
		gotTypes = append(gotTypes, at.ID)
		if !slices.Contains(at.DefaultModels, "grok-voice") {
			t.Errorf("%s defaultModels missing grok-voice: %v", at.ID, at.DefaultModels)
		}
	}
	// Every type queries its credits on a force refresh only (no autoRefresh),
	// keyed by billing period (quota.go periodWindowKey).
	for _, at := range m.AccountTypes {
		q := at.Quota
		if q == nil || !q.Query || q.AutoRefresh || len(q.Headers) != 0 || len(q.Events) != 0 {
			t.Errorf("%s quota = %+v, want query without autoRefresh", at.ID, q)
			continue
		}
		var keys []string
		for _, w := range q.Windows {
			keys = append(keys, w.Key)
			if w.Label["en"] == "" || w.Label["zh"] == "" || w.ShortLabel["en"] == "" || w.ShortLabel["zh"] == "" {
				t.Errorf("%s window %s labels = %+v / %+v", at.ID, w.Key, w.Label, w.ShortLabel)
			}
		}
		if !slices.Equal(keys, []string{"weekly", "monthly", "daily", "period"}) {
			t.Errorf("%s quota windows = %v", at.ID, keys)
		}
	}
	wantTypes := []string{grokbuild.TypeOAuth, grokbuild.TypeDevice, grokbuild.TypeSSO}
	if !slices.Equal(gotTypes, wantTypes) {
		t.Fatalf("accountTypes = %v, want %v", gotTypes, wantTypes)
	}

	if len(m.Platforms) != 1 || m.Platforms[0].ID != "grok_media" {
		t.Fatalf("platforms = %+v", m.Platforms)
	}
	var sawTTS, sawSTT bool
	for _, ep := range m.Platforms[0].Endpoints {
		if ep.ID == "audio_stt" {
			sawSTT = true
			if ep.Request.ModelSource != "plugin" || !ep.Request.Multipart {
				t.Errorf("audio_stt request = %+v, want modelSource=plugin and multipart", ep.Request)
			}
		} else if ep.Request.Multipart {
			t.Errorf("%s takes forms", ep.ID)
		}
		if ep.ID == "audio_tts" {
			sawTTS = true
			if ep.Request.ModelSource != "plugin" || ep.Request.ModelPath != "" {
				t.Errorf("audio_tts request = %+v, want modelSource=plugin", ep.Request)
			}
		}
	}
	if !sawTTS || !sawSTT {
		t.Fatalf("missing audio endpoints: tts %v, stt %v", sawTTS, sawSTT)
	}

	perms := map[string]manifest.HostPermission{}
	for _, hp := range m.HostPermissions {
		if hp.Reason["en"] == "" || hp.Reason["zh"] == "" {
			t.Errorf("host permission %s missing localized reason: %+v", hp.ID, hp.Reason)
		}
		perms[hp.ID] = hp
	}
	want := []string{"platform.register", "gateway.endpoint", "accounts.auto_state", "kv", "lock", "events", "routes.admin", "ui.native"}
	for _, id := range want {
		if _, ok := perms[id]; !ok {
			t.Errorf("missing host permission %q", id)
		}
	}
	// No process, no network of its own: everything goes to grok-hub through the host.
	if len(perms) != len(want) || len(m.ExternalServices) != 0 {
		t.Errorf("host permissions = %v, external services = %v", perms, m.ExternalServices)
	}
	if scope := perms["accounts.auto_state"].Scope; len(scope) != 1 || scope["types"] != "own" {
		t.Errorf("accounts.auto_state scope = %v", scope)
	}
}

// The hub's address is an address of the plugin settings, not of an account,
// and every secret of an account is masked.
func TestManifestIsAThinHubPlugin(t *testing.T) {
	var m manifest.Manifest
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		t.Fatal(err)
	}
	st := m.UI.Settings
	if st == nil || !slices.Equal(st.UpstreamFields, []string{"hub_base_url"}) || len(st.Secrets) != 1 || st.Secrets[0].Path != "hub_api_key" {
		t.Errorf("ui.settings = %+v", st)
	}
	subscribed := []string{"account.created", "account.updated", "account.deleted"}
	if m.Events == nil || !slices.Equal(m.Events.Subscribe, subscribed) || m.Events.BatchSize != 100 {
		t.Errorf("events = %+v", m.Events)
	}
	for _, at := range m.AccountTypes {
		if len(at.UpstreamFields)+len(at.SettingsFields)+len(at.GuardedSettings) != 0 || at.Refresh != nil || !at.ModelAvailability {
			t.Errorf("%s still has upstream, settings or refresh of its own: %+v", at.ID, at)
		}
		if !slices.Equal(at.SensitiveFields, []string{"account_api_key", "access_token", "refresh_token", "id_token"}) {
			t.Errorf("%s sensitiveFields = %v", at.ID, at.SensitiveFields)
		}
		for _, pl := range at.Platforms {
			if pl.Platform == "openai" && !slices.Equal(pl.PassHeaders, []string{"session-id", "x-claude-code-session-id", "x-client-request-id"}) {
				t.Errorf("%s passHeaders = %v", at.ID, pl.PassHeaders)
			}
		}
	}
	routes := map[string]manifest.Route{}
	for _, r := range m.Routes {
		routes[r.Method+" "+r.Path] = r
	}
	for name, action := range map[string]string{"POST /account/remote": "read", "POST /billing/probe": "read", "POST /account/import-legacy": "update"} {
		if r := routes[name]; r.Accounts == nil || r.Accounts.Action != action || !slices.Equal(r.Accounts.From, []string{"body:account_id"}) {
			t.Errorf("%s accounts = %+v, want %s", name, r.Accounts, action)
		}
	}
	if r := routes["POST /issue/summary"]; r.Scope != "admin" || r.Permission != "grok_build:view" || r.Accounts == nil ||
		r.Accounts.Action != "read" || !slices.Equal(r.Accounts.From, []string{"body:account_ids"}) {
		t.Errorf("/issue/summary = %+v, accounts %+v", r, r.Accounts)
	}
	if r := routes["POST /proxy/test"]; r.Scope != "admin" || r.Permission != "grok_build:manage" {
		t.Errorf("/proxy/test = %+v", r)
	}
	types := []string{grokbuild.TypeOAuth, grokbuild.TypeDevice, grokbuild.TypeSSO}
	slots := map[string]manifest.Slot{}
	for _, s := range m.UI.Slots {
		slots[s.Component] = s
	}
	if s := slots["GrokBuildIssueBadge"]; len(m.UI.Slots) != 2 || s.Slot != "account.list.quota" || s.Permission != "grok_build:view" || !slices.Equal(s.AccountTypes, types) {
		t.Errorf("slots = %+v", m.UI.Slots)
	}
	if len(routes) != 14 {
		t.Errorf("routes = %d", len(routes))
	}
	if word := regexp.MustCompile(`(?i)遥测|伪装|仿真|模拟|telemetry|disguise|impersonat|spoof|simulat`).Find(manifestJSON); word != nil {
		t.Errorf("the manifest says %q", word)
	}
}
