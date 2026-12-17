package pluginsdk

import (
	"context"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

// Account probes (CONTRACTS §163): a model verification plugin holding the
// "accounts.probe" grant lists the accounts of every plugin, sends each a
// diagnostic prompt on its own native dialogue protocol through the
// account's whole forwarding stack, and auto-disables the ones that do not
// answer as the model they claim. Cores before 0.3.11 answer Unimplemented.

// ListInspectableAccounts lists every group and every non-deleted account
// with the native dialogue protocols it may be probed on
// (protocol.ProbeProtocols), never a credential, a setting or a proxy.
func ListInspectableAccounts(ctx context.Context, h Host) (*pluginv1.ListInspectableAccountsResponse, error) {
	if err := requireHost(h); err != nil {
		return nil, err
	}
	return h.Client().ListInspectableAccounts(ctx, &pluginv1.ListInspectableAccountsRequest{})
}

// ProbeAccountModel sends one prompt to an account on a model, on a native
// dialogue protocol of the account, within timeout_seconds (0: the core's
// default, protocol.ProbeDefaultTimeout), and returns the decoded answer:
// ok only for a complete reply that ended normally (finish_reason "stop";
// otherwise "incomplete_answer", or "probe_timeout" with the text so far),
// with its usage. The core writes a free usage record whose source is the
// calling plugin; nothing is billed, recorded as the account's last test or
// put on the account. A failed upstream exchange is not an error: it comes
// back with ok false and the status and reason. The request is checked
// first (protocol.CheckProbe).
func ProbeAccountModel(ctx context.Context, h Host, in *pluginv1.ProbeAccountModelRequest) (*pluginv1.ProbeAccountModelResponse, error) {
	if err := requireHost(h); err != nil {
		return nil, err
	}
	if err := protocol.CheckProbe(in); err != nil {
		return nil, err
	}
	return h.Client().ProbeAccountModel(ctx, in)
}

// SetInspectedAccountAutoState disables an account automatically (the
// core prefixes the reason with "<plugin_key>: ") or lifts this plugin's
// own automatic disable; any other disable stays.
func SetInspectedAccountAutoState(ctx context.Context, h Host, in *pluginv1.SetInspectedAccountAutoStateRequest) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	if err := requireHost(h); err != nil {
		return nil, err
	}
	return h.Client().SetInspectedAccountAutoState(ctx, in)
}
