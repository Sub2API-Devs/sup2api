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
	if m.Key != "grok_build" || m.Version != grokbuild.Version || m.Runtime != "grpc" {
		t.Fatalf("unexpected manifest identity: key=%s version=%s runtime=%s", m.Key, m.Version, m.Runtime)
	}
	// Core 0.1.321 is the first release supporting exec + net.direct CLI transport bridges.
	if m.HostCompat != ">=0.1.321 <0.2.0" {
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
