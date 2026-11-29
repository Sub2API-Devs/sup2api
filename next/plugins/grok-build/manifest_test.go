package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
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
	// The core's Rust transport bridge (groktransport, CONTRACTS §144) is
	// first in core 0.1.321.
	if m.HostCompat != ">=0.1.321 <0.2.0" {
		t.Fatalf("hostCompat = %s", m.HostCompat)
	}
	files := map[string][]byte{}
	if svg, err := os.ReadFile(filepath.Join("assets", "grok.svg")); err == nil {
		files["assets/grok.svg"] = svg
	}
	fields, _ := check.Fields(check.Validate(&m, files, check.ValidateOptions{Tooling: true}))
	for _, f := range fields {
		t.Errorf("%s: %s (%s)", f.Field, f.Message, f.Code)
	}
}
