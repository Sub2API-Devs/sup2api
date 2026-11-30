package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

// Every plugin of the platform is built for the current plugin protocol, so
// its hostCompat starts no earlier than the first core of that protocol: the
// version the outdated-contract message sends an operator to look for. A
// plugin using a later core's additions (such as "exec" and "net.direct" in
// 0.1.321) starts at that core (AGENTS.md).
func TestPluginsStartAtTheFirstCoreOfTheProtocol(t *testing.T) {
	firstCore := semver.MustParse(protocol.FirstCoreVersion)
	firstExecCore := semver.MustParse("0.1.321")
	paths, err := filepath.Glob(filepath.Join("..", "..", "plugins", "*", "manifest.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no plugin manifests: %v", err)
	}
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var m manifest.Manifest
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var lower []string
		for _, term := range strings.Fields(m.HostCompat) {
			if v, ok := strings.CutPrefix(term, ">="); ok {
				lower = append(lower, v)
			}
		}
		minCore := firstCore
		if slices.ContainsFunc(m.HostPermissions, func(hp manifest.HostPermission) bool { return hp.ID == "exec" || hp.ID == "net.direct" }) && firstExecCore.GreaterThan(minCore) {
			minCore = firstExecCore
		}
		if len(lower) != 1 {
			t.Errorf("%s: hostCompat %q, want a single >= lower bound", path, m.HostCompat)
			continue
		}
		got, err := semver.StrictNewVersion(lower[0])
		if err != nil || got.LessThan(minCore) {
			t.Errorf("%s: hostCompat %q, want the lower bound >=%s", path, m.HostCompat, minCore)
		}
	}
}
