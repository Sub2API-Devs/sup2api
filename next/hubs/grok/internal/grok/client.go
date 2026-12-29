// Package grok knows the protocol of the official Grok Build client: endpoints, identity headers, request bodies, token
// answers, billing and errors. It does no I/O.
package grok

import (
	"cmp"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/apikey"
)

// The official client this Hub presents itself as: xai-org/grok-build 1.0.45 on Linux, wherever the Hub itself runs.
const (
	DefaultClientVersion    = "1.0.45"
	DefaultClientIdentifier = "grok-shell"
	clientPlatform          = "(linux; x86_64)"

	ClientID         = "b1a00492-073a-47ea-816f-4c329264a828"
	Referrer         = "grok-build"
	Scope            = "openid profile email offline_access grok-cli:access api:access conversations:read conversations:write workspaces:read workspaces:write"
	TeamScope        = "profile offline_access grok-cli:access api:access team:read conversations:read conversations:write workspaces:read workspaces:write"
	DefaultTestModel = "grok-4.6"
	CLIProxyHost     = "cli-chat-proxy.grok.com"
	OfficialAPIBase  = "https://api.x.ai/v1"

	// The media tools of the official client name themselves, not the shell.
	mediaUserAgent = "xai-grok-build/"

	tokenAuth     = "xai-grok-cli"
	authResponse  = "authenticate-response"
	clientMode    = "interactive"
	clientSurface = "cli"

	browserUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	formType    = "application/x-www-form-urlencoded"
	eventStream = "text/event-stream"
	anyType     = "*/*"
)

// How an account was authorized. The plugin uses the same names.
const (
	AuthTypeOAuth  = "grok_oauth"
	AuthTypeDevice = "grok_device"
	AuthTypeSSO    = "grok_sso"
	AuthTypeImport = "import"
)

// ValidAuthType reports whether t is one of the AuthType constants.
func ValidAuthType(t string) bool {
	return t == AuthTypeOAuth || t == AuthTypeDevice || t == AuthTypeSSO || t == AuthTypeImport
}

// apiHosts are the hosts an account's base URL may name, all under /v1.
var apiHosts = []string{CLIProxyHost, "api.x.ai", "us-east-1.api.x.ai", "us-west-2.api.x.ai", "eu-west-1.api.x.ai"}

// Endpoints are the upstream roots. CLIBase and APIBase end in /v1.
type Endpoints struct {
	Auth         string
	Accounts     string
	CLIBase      string
	APIBase      string // serves images, videos and speech when the account uses the CLI's own backend
	AllowPrivate bool   // accept any base URL, for tests and private mirrors
}

// OfficialEndpoints returns the endpoints of xAI.
func OfficialEndpoints() Endpoints {
	return Endpoints{Auth: "https://auth.x.ai", Accounts: "https://accounts.x.ai", CLIBase: "https://" + CLIProxyHost + "/v1", APIBase: OfficialAPIBase}
}

// TargetBaseURL returns the API root for a call of kind k by an account whose configured base URL is accBaseURL, or "".
// The official client never sends media to its chat backend. A replaced CLIBase (a mirror, a test server) gets
// everything, unless APIBase was replaced too.
func (e Endpoints) TargetBaseURL(accBaseURL string, k Kind) string {
	usesCLIProxy := accBaseURL == "" || isCLIProxyHost(accBaseURL)
	ownAPI := e.APIBase != "" && e.APIBase != OfficialAPIBase
	if k.IsMedia() && usesCLIProxy && (ownAPI || isCLIProxyHost(e.CLIBase)) {
		return cmp.Or(e.APIBase, OfficialAPIBase)
	}
	return cmp.Or(accBaseURL, e.CLIBase)
}

func isCLIProxyHost(target string) bool {
	u, err := url.Parse(target)
	return err == nil && strings.EqualFold(u.Hostname(), CLIProxyHost)
}

// ErrBaseURL explains which base URLs are accepted.
var ErrBaseURL = errors.New("base_url must be https://cli-chat-proxy.grok.com/v1, https://api.x.ai/v1 or a regional api.x.ai endpoint / base_url 只能是 cli-chat-proxy.grok.com 或 api.x.ai（含区域端点）的 /v1 地址")

// NormalizeBaseURL validates an account's base URL. An access token is sent there, so only xAI's own hosts pass.
func (e Endpoints) NormalizeBaseURL(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	base, err := apikey.NormalizeBaseURL(raw)
	if err != nil {
		return "", ErrBaseURL
	}
	if base == e.CLIBase || e.AllowPrivate {
		return base, nil
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Port() != "" || !slices.Contains(apiHosts, strings.ToLower(u.Hostname())) {
		return "", ErrBaseURL
	}
	if u.Path != "" && u.Path != "/v1" {
		return "", ErrBaseURL
	}
	return "https://" + strings.ToLower(u.Hostname()) + "/v1", nil
}

// IsCLIProxy reports whether target is served by the CLI's own backend, which expects more headers than api.x.ai.
func (e Endpoints) IsCLIProxy(target string) bool {
	if target == e.CLIBase || strings.HasPrefix(target, e.CLIBase+"/") {
		return true
	}
	return isCLIProxyHost(target)
}

// ClientIdentity is what the client says about itself.
type ClientIdentity struct {
	Version    string
	Identifier string
	UserAgent  string
}

// Resolve fills the empty fields of an account's identity from the Hub's settings, then from the official client. A
// user agent is built from the version and identifier unless one is set at the same level or below.
func (c ClientIdentity) Resolve(settings ClientIdentity) ClientIdentity {
	out := ClientIdentity{
		Version:    cmp.Or(c.Version, settings.Version, DefaultClientVersion),
		Identifier: cmp.Or(c.Identifier, settings.Identifier, DefaultClientIdentifier),
		UserAgent:  c.UserAgent,
	}
	if out.UserAgent == "" && c.Version == "" && c.Identifier == "" {
		out.UserAgent = settings.UserAgent
	}
	if out.UserAgent == "" {
		out.UserAgent = userAgent(out.Identifier, out.Version)
	}
	return out
}

func userAgent(identifier, version string) string {
	own := identifier + "/" + version + " "
	if identifier != DefaultClientIdentifier {
		// Another front end names itself first; the shell behind it is still the official build.
		own += DefaultClientIdentifier + "/" + DefaultClientVersion + " "
	}
	return own + clientPlatform
}

// Valid reports whether every field may be sent as a header.
func (c ClientIdentity) Valid() bool {
	return paramoverride.ValidHeaderValue(c.Version) && paramoverride.ValidHeaderValue(c.Identifier) && paramoverride.ValidHeaderValue(c.UserAgent)
}
