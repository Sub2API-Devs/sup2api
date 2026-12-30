package httpapi_test

import "github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"

// codexIdentity is the identity of the deployed Codex Hub. Its values are persisted or spoken on the wire, so the
// tests using it pin byte compatibility; do not "clean them up".
func codexIdentity() hubcore.HubIdentity {
	return hubcore.HubIdentity{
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
}
