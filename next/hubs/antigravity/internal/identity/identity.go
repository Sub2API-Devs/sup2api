// Package identity defines the immutable HubIdentity constants of antigravity-hub.
package identity

import "github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"

// Identity locks down the key prefixes, storage namespaces, and gateway signature tags shared with the thin plugin.
var Identity = hubcore.HubIdentity{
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
