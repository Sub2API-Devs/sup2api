package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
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
	if m.Key != "grok_build" || m.Version != grokbuild.Version || grokbuild.Version != "0.3.2" || m.Runtime != "grpc" {
		t.Fatalf("unexpected manifest identity: key=%s version=%s runtime=%s", m.Key, m.Version, m.Runtime)
	}
	// Core 0.3.5: QuotaResult.automatic_state and clear_reason_prefix (CONTRACTS §159.5).
	if m.HostCompat != ">=0.3.5 <0.4.0" {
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
	var sawTTS bool
	for _, ep := range m.Platforms[0].Endpoints {
		if ep.ID == "audio_tts" {
			sawTTS = true
			if ep.Request.ModelSource != "plugin" || ep.Request.ModelPath != "" {
				t.Errorf("audio_tts request = %+v, want modelSource=plugin", ep.Request)
			}
		}
	}
	if !sawTTS {
		t.Fatal("missing audio_tts endpoint")
	}

	perms := map[string]manifest.HostPermission{}
	for _, hp := range m.HostPermissions {
		if hp.Reason["en"] == "" || hp.Reason["zh"] == "" {
			t.Errorf("host permission %s missing localized reason: %+v", hp.ID, hp.Reason)
		}
		perms[hp.ID] = hp
	}
	for _, id := range []string{"platform.register", "gateway.endpoint", "routes.admin", "kv", "lock", "ui.native", "exec", "net.direct"} {
		if _, ok := perms[id]; !ok {
			t.Errorf("missing host permission %q", id)
		}
	}
	if _, ok := perms["net"]; ok {
		t.Errorf("platform plugin must not declare plain net: %+v", perms["net"])
	}
	if len(perms) != 8 {
		t.Errorf("host permissions = %v", perms)
	}
	if bins, ok := check.StringList(perms["exec"].Scope, "binaries"); !ok || !slices.Equal(bins, []string{"runtimes/{os}-{arch}/sub2api-grok-cli"}) {
		t.Errorf("exec scope = %v", perms["exec"].Scope)
	}
	if len(perms["net.direct"].Scope) != 0 {
		t.Errorf("net.direct scope = %v, want none", perms["net.direct"].Scope)
	}
}
