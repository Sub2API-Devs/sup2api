package subhubclient

import (
	"context"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// Paths of the hub API every hub serves. HubAccountsPrefix is followed by the
// remote account id.
const (
	HubAccountInfoPath       = "/api/v1/account/info"
	HubAccountSelfPath       = "/api/v1/account/self"
	HubAccountUsagePath      = "/api/v1/account/usage"
	HubAccountsSummariesPath = "/api/v1/accounts/summaries"
	HubAccountsPrefix        = "/api/v1/accounts/"
	HubSettingsPath          = "/api/v1/settings"
	HubOverviewPath          = "/api/v1/overview"
	HubHealthzPath           = "/healthz"
)

// HeaderProxyTicket is the console header carrying the proxy ticket of an
// authorization flow.
const HeaderProxyTicket = "X-Sub2API-Proxy-Ticket"

// MaskedSecret is what the console sends for a secret it did not change.
const MaskedSecret = "******"

// Identity is what distinguishes one hub from another.
type Identity struct {
	PluginKey        string // key of the plugin, as in its manifest
	HubDisplayName   string // name shown to administrators, e.g. "Grok Hub"
	AdminKeyPrefix   string // prefix of the hub's management keys
	AccountKeyPrefix string // prefix of the hub's per-account keys
	HeaderPrefix     string // prefix of the hub's request headers, e.g. "X-Grok-Hub-"
	GatewaySigV1Tag  string // only for a hub with released versions that know v1 alone
	GatewaySigV2Tag  string // e.g. "grok-hub-gw-v2"
}

// ServiceName is the display name as a service is called in logs and hosts:
// "Grok Hub" is "grok-hub".
func (id Identity) ServiceName() string {
	return strings.ToLower(strings.Join(strings.Fields(id.HubDisplayName), "-"))
}

func (id Identity) header(name string) string { return id.HeaderPrefix + name }

// Names of the request headers between plugin and hub.

func (id Identity) HeaderGatewaySig() string         { return id.header("Gateway-Sig") }
func (id Identity) HeaderGatewaySigV2() string       { return id.header("Gateway-Sig-V2") }
func (id Identity) HeaderVerifyKeyHash() string      { return id.header("Verify-Key-Hash") }
func (id Identity) HeaderRequestID() string          { return id.header("Request-Id") }
func (id Identity) HeaderClientProtocol() string     { return id.header("Client-Protocol") }
func (id Identity) HeaderSessionFingerprint() string { return id.header("Session-Fingerprint") }
func (id Identity) HeaderUpstreamModel() string      { return id.header("Upstream-Model") }
func (id Identity) HeaderEndpoint() string           { return id.header("Endpoint") }
func (id Identity) HeaderAPIKeyID() string           { return id.header("Api-Key-Id") }
func (id Identity) HeaderUserID() string             { return id.header("User-Id") }
func (id Identity) HeaderIsProbe() string            { return id.header("Is-Probe") }
func (id Identity) HeaderAccountID() string          { return id.header("Account-Id") }

// HostFunc returns the plugin's host, nil before Init. The stores of this
// package take one so that they can be built before the host is known.
type HostFunc func() pluginsdk.Host

func (f HostFunc) host() pluginsdk.Host {
	if f == nil {
		return nil
	}
	return f()
}

func (f HostFunc) kv() (pluginsdk.KV, error) {
	h := f.host()
	if h == nil || h.KV() == nil {
		return nil, pluginsdk.ErrHostNotReady
	}
	return h.KV(), nil
}

func (f HostFunc) warn(ctx context.Context, msg string, args ...any) {
	h := f.host()
	if h == nil || h.Logger() == nil {
		return
	}
	h.Logger().WarnContext(ctx, msg, args...)
}
