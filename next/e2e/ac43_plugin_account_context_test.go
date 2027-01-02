package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/sdk/protocol"
)

// AC 43: a plugin receives the accounts of its own account types without a
// grant (CONTRACTS §124). A remotehub account behind the mock's proxy: the
// credit list route reads it with HostService.GetAccount, which writes a
// plugin.account.read audit row naming no value, and the hub request
// the plugin describes, sent by the core, tells the hub that proxy. A
// package still asking for accounts.credentials or accounts.read is refused
// at upload with the outdated-contract message.
func TestAC43_PluginAccountContext(t *testing.T) {
	e := Setup(t)
	admin := e.Admin()
	m := e.Mock()

	t.Run("the credits route reads the account with its proxy", func(t *testing.T) {
		e := e.With(t)
		e.RequireDocker()
		e.InstallRemoteHub(admin)
		proxyID := createMockProxy(t, e, admin)
		t.Cleanup(func() { admin.API(t, http.MethodDelete, fmt.Sprintf("/proxies/%d", proxyID), nil) })
		token := "hk-" + e.Name("token")
		id := e.CreateAccount(admin, AccountSpec{PluginKey: e.remoteHub, Type: RemoteHubType, Credentials: hubCreds(token),
			Extra: map[string]any{"proxy_id": proxyID}})
		t.Cleanup(func() { admin.API(t, http.MethodDelete, fmt.Sprintf("/accounts/%d", id), nil) })

		mark := m.Mark(t)
		r := admin.API(t, http.MethodPost, e.hubRoute("/credits/list"), map[string]any{"account_id": id})
		if r.Status != http.StatusOK {
			t.Fatalf("credits: %s", r)
		}
		calls := callsTo(t, m, mark, "/hub/account/credits")
		if len(calls) != 1 || calls[0].Header(hubProxyHeader) != e.MockInternalURL || calls[0].APIKey != token {
			t.Fatalf("hub requests with the account's proxy: %+v", calls)
		}

		rows := e.SQL(fmt.Sprintf(`SELECT user_id IS NULL, detail::text FROM audit_logs WHERE action = 'plugin.account.read' AND target_type = 'account' AND target_id = %s ORDER BY id`, sqlText(itoa(id))))
		if len(rows) != 1 {
			t.Fatalf("plugin.account.read rows = %v, want one", rows)
		}
		for _, want := range []string{fmt.Sprintf(`"plugin_key": %q`, e.remoteHub), `"account_type": "hub_key"`, `"via": "host.GetAccount"`} {
			if !strings.Contains(rows[0], want) {
				t.Fatalf("audit row %q lacks %s", rows[0], want)
			}
		}
		for _, secret := range []string{token, "proxy"} {
			if strings.Contains(rows[0], secret) {
				t.Fatalf("audit row %q names a value (%s)", rows[0], secret)
			}
		}
	})

	t.Run("account grants refused at upload", func(t *testing.T) {
		hostVersion := e.NodeHealth(1).Get("version").String()
		for _, grant := range []map[string]any{
			{"id": "accounts.credentials", "scope": map[string]any{"types": "own"}},
			{"id": "accounts.read"},
		} {
			e := e.With(t)
			dp := e.NewDerivedPlugin(admin, "e2eacct")
			pkg := dp.Package(e, func(m map[string]any) {
				hp, _ := m["hostPermissions"].([]any)
				m["hostPermissions"] = append(hp, grant)
			})
			version := fmt.Sprint(pkg.Manifest(t)["version"])
			r := e.UploadPlugin(admin, dp.Key+".s2plugin", pkg.Bytes(t))
			if want := protocol.OutdatedContractMessage(manifest.DisplayID(dp.ID), version, hostVersion); r.Status != http.StatusBadRequest || r.JSON().Get("error.message").String() != want {
				t.Fatalf("upload with %v: %s\nwant 400 with %q", grant["id"], r, want)
			}
		}
	})
}
