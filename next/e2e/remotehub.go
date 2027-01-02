package e2e

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"time"
)

// RemoteHubPlugin is the test plugin whose accounts live on a hub, a service
// the plugin's settings name (testplugins/remotehub; the mock plays the hub,
// mock-upstream hub.go). An AccountSpec names the plugin by this key:
// singleAccount and imageTenant put the plugin id of the installed one in.
const RemoteHubPlugin = "remotehub"

// RemoteHubType is the plugin's account type.
const RemoteHubType = "hub_key"

// hubProxyHeader tells the hub the proxy of a request's account.
const hubProxyHeader = "x-hub-proxy-url"

// hubAdminKey is the key the plugin calls the hub with when no account is
// involved.
const hubAdminKey = "hub-admin-e2e"

// hubCreds are the credentials of an account the hub knows by key k.
func hubCreds(k string) map[string]any { return map[string]any{"account_key": k} }

// InstallRemoteHub installs the remotehub plugin for the test, pointed at the
// mock. Every Env made from e uses it; it goes when the test ends.
func (e *Env) InstallRemoteHub(admin *Session) {
	e.T.Helper()
	dp := e.NewDerivedPlugin(admin, RemoteHubPlugin)
	e.InstallVersion(admin, e.TestPluginPackage(RemoteHubPlugin, dp.Publisher, slices.Collect(maps.Values(e.NodePlatforms(admin)))...), nil)
	e.remoteHub = dp.ID
	admin.OK(e.T, http.MethodPut, "/plugins/"+dp.ID+"/settings", map[string]any{"values": map[string]any{
		"hub_base_url": e.MockInternalURL, "hub_api_key": hubAdminKey}})
	e.waitHubNodes(admin, func(hub string, _ bool) bool { return hub == e.MockInternalURL })
}

// hubRoute is the API path of a console route of the installed remotehub.
func (e *Env) hubRoute(path string) string {
	e.T.Helper()
	if e.remoteHub == "" {
		e.T.Fatal("InstallRemoteHub was not called")
	}
	return "/p/" + e.remoteHub + path
}

// onHub is spec with the id of the installed remotehub for its key.
func (e *Env) onHub(spec AccountSpec) AccountSpec {
	e.T.Helper()
	if spec.PluginKey == RemoteHubPlugin {
		if e.remoteHub == "" {
			e.T.Fatal("InstallRemoteHub was not called")
		}
		spec.PluginKey = e.remoteHub
	}
	return spec
}

// hubSettings merges change into the plugin's settings and waits for every
// node to run them.
func (e *Env) hubSettings(admin *Session, change map[string]any) {
	e.T.Helper()
	values := map[string]any{}
	if err := json.Unmarshal([]byte(admin.OK(e.T, http.MethodGet, "/plugins/"+e.remoteHub+"/settings", nil).Get("values").Raw), &values); err != nil {
		e.T.Fatalf("remotehub settings: %v", err)
	}
	maps.Copy(values, change)
	admin.OK(e.T, http.MethodPut, "/plugins/"+e.remoteHub+"/settings", map[string]any{"values": values})
	native, set := values["native_websocket_enabled"].(bool)
	native = native || !set
	e.waitHubNodes(admin, func(_ string, ws bool) bool { return ws == native })
}

// waitHubNodes waits until the plugin process of every node says ok to the
// settings it runs (they reach it through the event bus).
func (e *Env) waitHubNodes(admin *Session, ok func(hub string, websocket bool) bool) {
	e.T.Helper()
	Eventually(e.T, 30*time.Second, 250*time.Millisecond, "the remotehub settings on every node", func() bool {
		for _, node := range e.NodeURLs {
			r := e.PluginRoute(admin, node, http.MethodGet, e.remoteHub, "/status", nil)
			if r.Status != http.StatusOK || !ok(r.Data().Get("hub_base_url").String(), r.Data().Get("websocket").Bool()) {
				return false
			}
		}
		return true
	})
}
