package identity_test

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// Every value is stored or spoken by a deployed peer: a failure here means existing data or plugins would break.
func TestIdentityNeverChanges(t *testing.T) {
	want := hubcore.HubIdentity{
		Key: "grok", ServiceName: "grok-hub", DisplayName: "Grok Hub", EnvPrefix: "GROK_HUB_",
		DefaultAddr: ":18910", DefaultSchema: "grok_hub", MigrateLock: "grok_hub_migrate",
		AADNamespace: "grok_hub", AccountTable: "accounts", DefaultRedisDB: 1, RedisPrefix: "gkhub:",
		LeaseKey: "grok_hub:singleton_lease", AdminKeyPrefix: "gkh_adm_", AccountKeyPrefix: "gkh_ak_",
		SessionPrefix: "s2h_", HeaderPrefix: "X-Grok-Hub-", GatewaySigV2Tag: "grok-hub-gw-v2",
		CLIBinaryName: "sub2api-grok-cli", BridgeTokenEnv: "SUB2API_GROK_BRIDGE_TOKEN",
	}
	if identity.GrokIdentity != want {
		t.Fatalf("identity = %+v", identity.GrokIdentity)
	}
	if err := identity.GrokIdentity.Validate(); err != nil {
		t.Fatal(err)
	}
}
