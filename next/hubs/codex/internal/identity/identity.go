// Package identity holds the names of the deployed codex-hub service.
package identity

import "github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"

// CodexIdentity names codex-hub to the shared Hub packages. Its values are stored (ciphertext AAD, Valkey keys, issued
// keys) or spoken by deployed plugins, so none of them may ever change; compat_golden_test.go pins them.
var CodexIdentity = hubcore.HubIdentity{
	Key:              "codex",
	ServiceName:      "codex-hub",
	DisplayName:      "Codex Hub",
	EnvPrefix:        "CODEX_HUB_",
	DefaultAddr:      ":18900",
	DefaultSchema:    "codex_hub",
	MigrateLock:      "codex_hub_migrate",
	AADNamespace:     "codex_hub",
	AccountTable:     "gpt_accounts",
	DefaultRedisDB:   1,
	RedisPrefix:      "cxhub:",
	LeaseKey:         "codex_hub:singleton_lease",
	AdminKeyPrefix:   "cxh_adm_",
	AccountKeyPrefix: "cxh_ak_",
	SessionPrefix:    "s2h_",
	HeaderPrefix:     "X-Codex-Hub-",
	GatewaySigV1Tag:  "codex-hub-gw-v1",
	GatewaySigV2Tag:  "codex-hub-gw-v2",
	CLIBinaryName:    "sub2api-codex-cli",
	BridgeTokenEnv:   "SUB2API_CODEX_BRIDGE_TOKEN",
}
