package grokbuild

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"

	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// HubIdentity is how the plugin and grok-hub name and sign what they exchange.
var HubIdentity = subhubclient.Identity{
	PluginKey:        "grok_build",
	HubDisplayName:   "Grok Hub",
	AdminKeyPrefix:   "gkh_adm_",
	AccountKeyPrefix: "gkh_ak_",
	HeaderPrefix:     "X-Grok-Hub-",
	GatewaySigV1Tag:  "",
	GatewaySigV2Tag:  "grok-hub-gw-v2",
}

// Paths of grok-hub besides those every hub serves.
const (
	hubImportPath        = "/api/v1/accounts/import"
	hubOAuthStartPath    = "/api/v1/oauth/grok/start"
	hubOAuthExchangePath = "/api/v1/oauth/grok/exchange"
	hubDeviceStartPath   = "/api/v1/oauth/device/start"
	hubDevicePollPath    = "/api/v1/oauth/device/poll"
	hubSSOConvertPath    = "/api/v1/oauth/sso/convert"
)

// isUUID reports whether s is a canonical RFC 9562 UUID. The official client
// makes an agent_id of version 5; those of earlier releases are of version 4.
func isUUID(s string) bool {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	raw, err := hex.DecodeString(s[0:8] + s[9:13] + s[14:18] + s[19:23] + s[24:36])
	return err == nil && raw[6]>>4 >= 1 && raw[6]>>4 <= 8 && raw[8]&0xc0 == 0x80
}

// accountAgentID is the agent_id releases before 0.4.0 used for an account
// that stored none. An import hands it to grok-hub, so that the account keeps
// the id it was seen with.
func accountAgentID(accountID int64) string {
	sum := sha256.Sum256([]byte("sub2api-grok-agent:v1:" + strconv.FormatInt(accountID, 10)))
	sum[6] = (sum[6] & 0x0f) | 0x40
	sum[8] = (sum[8] & 0x3f) | 0x80
	h := hex.EncodeToString(sum[:16])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
