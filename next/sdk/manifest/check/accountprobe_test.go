package check

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// accounts.probe is a high risk host permission without a scope: one that
// names a scope is refused like a scoped net.direct.
func TestAccountProbePermissionTakesNoScope(t *testing.T) {
	if manifest.HostPermissionRisk["accounts.probe"] != manifest.RiskHigh {
		t.Fatalf("accounts.probe risk: %q", manifest.HostPermissionRisk["accounts.probe"])
	}
	for _, tc := range []struct {
		scope map[string]any
		valid bool
	}{
		{nil, true},
		{map[string]any{}, true},
		{map[string]any{"types": "own"}, false},
		{map[string]any{"accounts": []any{"1"}}, false},
	} {
		v := &validator{m: &manifest.Manifest{HostPermissions: []manifest.HostPermission{{ID: "accounts.probe", Scope: tc.scope}}}, perms: map[string]*manifest.HostPermission{}}
		v.hostPermissions()
		if (len(v.errs) == 0) != tc.valid {
			t.Fatalf("scope %v: %v", tc.scope, v.errs)
		}
		if !tc.valid && v.errs[0].Code != "unsupported" {
			t.Fatalf("scope %v: %v", tc.scope, v.errs)
		}
	}
}
