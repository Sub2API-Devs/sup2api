package identity_test

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func TestIdentityLockedContract(t *testing.T) {
	if err := identity.Identity.Validate(); err != nil {
		t.Fatalf("Identity.Validate() failed: %v", err)
	}
	want := hubcore.HubIdentity{
		Key:              "antigravity",
		ServiceName:      "antigravity-hub",
		DisplayName:      "Antigravity Hub",
		EnvPrefix:        "ANTIGRAVITY_HUB_",
		DefaultAddr:      ":18920",
		DefaultSchema:    "antigravity_hub",
		MigrateLock:      "antigravity_hub_migrate",
		AADNamespace:     "antigravity_hub",
		AccountTable:     "accounts",
		DefaultRedisDB:   1,
		RedisPrefix:      "aghub:",
		LeaseKey:         "antigravity_hub:singleton_lease",
		AdminKeyPrefix:   "agh_adm_",
		AccountKeyPrefix: "agh_ak_",
		SessionPrefix:    "s2h_",
		HeaderPrefix:     "X-Antigravity-Hub-",
		GatewaySigV1Tag:  "",
		GatewaySigV2Tag:  "antigravity-hub-gw-v2",
		CLIBinaryName:    "",
		BridgeTokenEnv:   "",
	}
	if identity.Identity != want {
		t.Fatalf("Identity mismatch:\ngot:  %#v\nwant: %#v", identity.Identity, want)
	}
	if got := identity.Identity.HeaderUpstreamModel(); got != "X-Antigravity-Hub-Upstream-Model" {
		t.Fatalf("HeaderUpstreamModel() = %q", got)
	}
}
