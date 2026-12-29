// Package identity holds the names of the deployed grok-hub service.
package identity

import "github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"

// GrokIdentity names grok-hub to the shared Hub packages. Its values are stored (ciphertext AAD, Valkey keys, issued
// keys) or spoken by deployed plugins, so none of them may ever change; identity_test.go pins them.
var GrokIdentity = hubcore.HubIdentity{
	Key:              "grok",
	ServiceName:      "grok-hub",
	DisplayName:      "Grok Hub",
	EnvPrefix:        "GROK_HUB_",
	DefaultAddr:      ":18910",
	DefaultSchema:    "grok_hub",
	MigrateLock:      "grok_hub_migrate",
	AADNamespace:     "grok_hub",
	AccountTable:     "accounts",
	DefaultRedisDB:   1,
	RedisPrefix:      "gkhub:",
	LeaseKey:         "grok_hub:singleton_lease",
	AdminKeyPrefix:   "gkh_adm_",
	AccountKeyPrefix: "gkh_ak_",
	SessionPrefix:    "s2h_",
	HeaderPrefix:     "X-Grok-Hub-",
	GatewaySigV2Tag:  "grok-hub-gw-v2", // no v1 tag: grok-hub never accepted v1 signatures
	CLIBinaryName:    "sub2api-grok-cli",
	BridgeTokenEnv:   "SUB2API_GROK_BRIDGE_TOKEN",
}
