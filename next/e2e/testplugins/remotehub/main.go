// Command remotehub is a test plugin of the e2e suite and of the core's own
// two-node tests: an account plugin whose accounts live on a separate
// service, "the hub", that the plugin's settings name (hub_base_url,
// hub_api_key). Every request of an account goes to the hub with the
// account's key, so the hub address is the plugin's (ui.settings.
// upstreamFields) and not the account's. It shows the parts of the contract
// that the plugins in next/plugins do not use together:
//
//   - a stream-only Responses route, Responses over the upstream's own
//     WebSocket (switched by a setting, UpstreamWebSocketReporter) and images;
//   - a header bound to the account that answered (accountBoundHeaders);
//   - quota from response headers, WebSocket events and a query;
//   - verdicts by the hub's error codes (CONTRACTS §179.3), a model's own
//     limit kept in KV and answered in CheckModelAvailability;
//   - console routes that log an account in, with the form's proxy
//     (ResolveProxyTicket), and that act on an account (Host.Account,
//     SendAccountRequest, SetAccountAutomaticState).
//
// The hub's interface, all under hub_base_url:
//
//	POST /hub/login/start {proxy_url?}   hub key  -> {session_id}
//	POST /hub/login/poll {session_id}    hub key  -> {status: pending|done, account_key?}
//	GET  /hub/account/usage              account  -> {windows: [{key, used_percent, reset_at}]}
//	GET  /hub/account/credits            account  -> {available}
//	POST /hub/account/credits/use        account  -> {}
//	POST /v1/responses, /v1/images/{generations,edits}; GET /v1/responses (WebSocket)
package main

import (
	_ "embed"

	"github.com/Sub2API-Devs/sup2api/sdk/pluginsdk"
)

//go:embed manifest.json
var manifestJSON []byte

func main() {
	pluginsdk.Serve(New(), pluginsdk.WithManifest(manifestJSON))
}
