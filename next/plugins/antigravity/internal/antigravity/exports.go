// Package antigravity implements the sub2api-next Google Antigravity thin
// platform plugin adapter forwarding Gemini requests to antigravity-hub.
package antigravity

import (
	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	providers "github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/providers/gemini"
)

var _ pluginsdk.ProxyTester = (*Plugin)(nil)

const (
	// Version is the current Antigravity thin plugin semver (manifest.json).
	Version = "0.1.1"

	// PlatformID is the built-in core platform this plugin registers for.
	PlatformID = "gemini"

	// TypeOAuth is the plugin's account type ID.
	TypeOAuth = acctpkg.TypeOAuth

	// ProtocolGenerate and ProtocolCountTokens are the Gemini upstream protocols served.
	ProtocolGenerate    = providers.ProtocolGenerate
	ProtocolCountTokens = providers.ProtocolCountTokens

	// DefaultTestModel is the lightweight Gemini model probed by BuildTestRequest.
	DefaultTestModel = "gemini-2.5-flash"

	// Admin route paths declared in manifest.json.
	HubTestPath             = acctpkg.HubTestPath
	HubSettingsRoutePath    = acctpkg.HubSettingsRoutePath
	AccountRemotePath       = acctpkg.AccountRemotePath
	GoogleStartPath         = acctpkg.GoogleStartPath
	GoogleExchangePath      = acctpkg.GoogleExchangePath
	TokenImportPath         = acctpkg.TokenImportPath
	KeyVerifyPath           = acctpkg.KeyVerifyPath
	SubscriptionSummaryPath = acctpkg.SubscriptionSummaryPath
	IssueSummaryPath        = acctpkg.IssueSummaryPath
	IssueProbePath          = acctpkg.IssueProbePath
)

// Lower-cased gateway header names sent to antigravity-hub.
var (
	HeaderHubGatewaySig         = "x-antigravity-hub-gateway-sig"
	HeaderHubRequestID          = "x-antigravity-hub-request-id"
	HeaderHubClientProtocol     = "x-antigravity-hub-client-protocol"
	HeaderHubSessionFingerprint = "x-antigravity-hub-session-fingerprint"
	HeaderHubUpstreamModel      = "x-antigravity-hub-upstream-model"
	HeaderHubEndpoint           = "x-antigravity-hub-endpoint"
	HeaderHubAPIKeyID           = "x-antigravity-hub-api-key-id"
	HeaderHubUserID             = "x-antigravity-hub-user-id"
	HeaderHubIsProbe            = "x-antigravity-hub-is-probe"

	HubIdentity = hubcfg.HubIdentity
)
