package subhubclient

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

// The gateway signature proves to a hub that a request on an account key comes
// from the gateway holding the management key. It is keyed with the hash of
// the management key, which is all the hub stores of it. v1 covers the
// account key and the probe flag; v2 the caller as well.

// NormalizeKeyHash is the lower-case hex SHA-256 of a key, or the hash itself
// when keyOrHash already is one ("" for an empty key).
func NormalizeKeyHash(keyOrHash string) string {
	s := strings.TrimSpace(keyOrHash)
	if s == "" {
		return ""
	}
	if len(s) == sha256.Size*2 {
		if _, err := hex.DecodeString(s); err == nil {
			return strings.ToLower(s)
		}
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// ComputeGatewaySigV1 signs "<v1Tag>|<account key hash>|<0|1>" ("" without a
// tag or either key).
func ComputeGatewaySigV1(v1Tag, adminKeyOrHash, accountKeyOrHash string, isProbe bool) string {
	return signGateway(v1Tag, adminKeyOrHash, accountKeyOrHash, probeFlag(isProbe))
}

// ComputeGatewaySigV2 signs
// "<v2Tag>|<account key hash>|<0|1>|<user id>|<api key id>" ("" without a tag
// or either key); negative ids count as 0.
func ComputeGatewaySigV2(v2Tag, adminKeyOrHash, accountKeyOrHash string, isProbe bool, userID, apiKeyID int64) string {
	return signGateway(v2Tag, adminKeyOrHash, accountKeyOrHash, probeFlag(isProbe),
		strconv.FormatInt(max(userID, 0), 10), strconv.FormatInt(max(apiKeyID, 0), 10))
}

func probeFlag(isProbe bool) string {
	if isProbe {
		return "1"
	}
	return "0"
}

func signGateway(tag, adminKeyOrHash, accountKeyOrHash string, fields ...string) string {
	adminHash, acctHash := NormalizeKeyHash(adminKeyOrHash), NormalizeKeyHash(accountKeyOrHash)
	if tag == "" || adminHash == "" || acctHash == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(adminHash))
	mac.Write([]byte(strings.Join(append([]string{tag, acctHash}, fields...), "|")))
	return hex.EncodeToString(mac.Sum(nil))
}

// GatewaySigHeaders are the signature headers of one request, for a request
// built without an Upstream (BuildTestRequest). A hub with a v1 tag gets v1
// under the name its released versions read and v2 next to it, so either side
// can be upgraded first; any other hub gets v2 alone, under the first name.
func GatewaySigHeaders(id Identity, hubAPIKey, accountAPIKey string, isProbe bool, userID, apiKeyID int64) map[string]string {
	out := map[string]string{}
	v1 := ComputeGatewaySigV1(id.GatewaySigV1Tag, hubAPIKey, accountAPIKey, isProbe)
	v2 := ComputeGatewaySigV2(id.GatewaySigV2Tag, hubAPIKey, accountAPIKey, isProbe, userID, apiKeyID)
	v2Name := id.HeaderGatewaySig()
	if id.GatewaySigV1Tag != "" {
		v2Name = id.HeaderGatewaySigV2()
	}
	if v1 != "" {
		out[id.HeaderGatewaySig()] = v1
	}
	if v2 != "" {
		out[v2Name] = v2
	}
	return out
}

// ApplyGatewayHeaders sets the credential, the signature and the context
// headers of a request to the hub. What the signature covers is authoritative,
// and removed when the request has none, so that neither a client's header nor
// an operator's override can name another caller; the rest are defaults.
func ApplyGatewayHeaders(id Identity, u *pluginsdk.Upstream, meta *pluginv1.RequestMeta, effModel, hubAPIKey, accountAPIKey string, isProbe bool) {
	accountKey := strings.TrimSpace(accountAPIKey)
	if accountKey != "" {
		u.Header("Authorization", "Bearer "+accountKey)
	}
	for name, value := range map[string]string{
		id.HeaderRequestID():          meta.GetRequestId(),
		id.HeaderClientProtocol():     cmp.Or(meta.GetClientProtocol(), meta.GetProtocol()),
		id.HeaderSessionFingerprint(): meta.GetSessionFingerprint(),
		id.HeaderUpstreamModel():      effModel,
		id.HeaderEndpoint():           cmp.Or(meta.GetUpstreamEndpoint(), meta.GetEndpoint()),
	} {
		if v := strings.TrimSpace(value); protocol.ValidHeader(name, v) {
			u.DefaultHeader(name, v)
		}
	}
	probe := ""
	if isProbe {
		probe = "1"
	}
	setOrRemove(u, id.HeaderIsProbe(), probe)
	setOrRemove(u, id.HeaderAPIKeyID(), positiveID(meta.GetApiKeyId()))
	setOrRemove(u, id.HeaderUserID(), positiveID(meta.GetUserId()))
	u.HeaderMap(GatewaySigHeaders(id, hubAPIKey, accountKey, isProbe, meta.GetUserId(), meta.GetApiKeyId()))
}

func setOrRemove(u *pluginsdk.Upstream, name, value string) {
	if value == "" {
		u.RemoveHeader(name)
		return
	}
	u.Header(name, value)
}

func positiveID(id int64) string {
	if id <= 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

// hopHeaders end at this hop, besides protocol.RelayTransportHeaders.
var hopHeaders = map[string]bool{
	"authorization":       true,
	"keep-alive":          true,
	"proxy-authenticate":  true,
	"proxy-authorization": true,
	"proxy-connection":    true,
	"te":                  true,
	"trailer":             true,
	"upgrade":             true,
}

// ApplyInboundPassHeaders passes the client headers the host handed over on
// to the hub as defaults, without credentials, hop-by-hop headers and any
// header of the hub's own prefix, which only the plugin may set.
func ApplyInboundPassHeaders(id Identity, u *pluginsdk.Upstream, inbound map[string]string) {
	own := strings.ToLower(id.HeaderPrefix)
	for name, value := range inbound {
		name, value = strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(value)
		switch {
		case name == "" || value == "" || !protocol.ValidHeader(name, value):
		case hopHeaders[name] || protocol.RelayTransportHeaders[name]:
		case own != "" && strings.HasPrefix(name, own):
		default:
			u.DefaultHeader(name, value)
		}
	}
}
