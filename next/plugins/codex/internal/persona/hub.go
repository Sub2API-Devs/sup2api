package persona

import subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"

// HubIdentity is what distinguishes codex-hub from the other hubs: its names,
// key and header prefixes and gateway signature tags.
var HubIdentity = subhubclient.Identity{
	PluginKey:        "codex",
	HubDisplayName:   "Codex Hub",
	AdminKeyPrefix:   "cxh_adm_",
	AccountKeyPrefix: "cxh_ak_",
	HeaderPrefix:     "X-Codex-Hub-",
	GatewaySigV1Tag:  "codex-hub-gw-v1",
	GatewaySigV2Tag:  "codex-hub-gw-v2",
}

// NormalizeBaseURL validates and normalizes a Codex Hub base URL.
func NormalizeBaseURL(raw string) (string, error) { return subhubclient.NormalizeBaseURL(raw) }
