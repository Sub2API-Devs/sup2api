package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/modelcheck"
	pluginv1 "github.com/Sub2API-Devs/sup2api/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/sdk/manifest/check"
	"github.com/Sub2API-Devs/sup2api/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/sdk/pluginsdk/pluginsdktest"
	"github.com/Sub2API-Devs/sup2api/sdk/protocol"
)

// TestManifestPassesCoreChecks runs manifest.json through the checks the
// server runs before it installs a plugin.
func TestManifestPassesCoreChecks(t *testing.T) {
	var m manifest.Manifest
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		t.Fatalf("manifest.json: %v", err)
	}
	fields, _ := check.Fields(check.Validate(&m, packageFiles(t), check.ValidateOptions{Tooling: true}))
	for _, f := range fields {
		t.Errorf("%s: %s (%s)", f.Field, f.Message, f.Code)
	}
}

// TestManifestShape checks manifest.json against the SDK types (no unknown
// fields), the routes and their permissions, and the UI the console renders.
func TestManifestShape(t *testing.T) {
	dec := json.NewDecoder(bytes.NewReader(manifestJSON))
	dec.DisallowUnknownFields()
	var m manifest.Manifest
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("manifest.json: %v", err)
	}
	if m.Key != "modelcheck" || m.Version != modelcheck.Version || m.Database == nil || model.Prefix != manifest.TablePrefix(m.Key) {
		t.Fatalf("identity = %s %s %+v", m.Key, m.Version, m.Database)
	}
	perms := map[string]*manifest.HostPermission{}
	for i, hp := range m.HostPermissions {
		perms[hp.ID] = &m.HostPermissions[i]
		if hp.Reason["en"] == "" || hp.Reason["zh"] == "" {
			t.Errorf("host permission %s needs an en and zh reason", hp.ID)
		}
	}
	if hp := perms[protocol.ProbePermission]; hp == nil || len(hp.Scope) != 0 {
		t.Errorf("accounts.probe must be requested without a scope: %+v", hp)
	}
	// Automatic recovery of accounts disabled by this plugin relies on
	// InspectableAccount.auto_disabled_by_caller (core 0.3.38), and the
	// single-row account action opens ModelCheckModal via
	// ui.accountActions[].component (UI 4.5).
	if m.HostCompat != ">=0.3.38 <0.4.0" || m.HostUICompat != "^4.5" {
		t.Errorf("hostCompat = %q hostUICompat = %q", m.HostCompat, m.HostUICompat)
	}
	// The reference data is built in (0.3.0): the plugin does not go online.
	if perms["net"] != nil {
		t.Errorf("net is requested: %+v", perms["net"])
	}
	type routeWant struct {
		perm     string
		accounts *manifest.RouteAccounts
	}
	want := map[string]routeWant{
		"GET /verifiers":         {perm: "modelcheck:read"},
		"GET /catalog":           {perm: "modelcheck:read"},
		"GET /config":            {perm: "modelcheck:read"},
		"PUT /config":            {perm: "modelcheck:manage"},
		"PUT /accounts/override": {perm: "modelcheck:manage"},
		"GET /results":           {perm: "modelcheck:read"},
		"GET /summary":           {perm: "modelcheck:read"},
		"GET /mismatched":        {perm: "modelcheck:read"},
		"GET /history":           {perm: "modelcheck:read"},
		"POST /run":              {perm: "modelcheck:manage"},
		"POST /probe":            {perm: "modelcheck:manage", accounts: &manifest.RouteAccounts{Action: "update", From: []string{"body:account_id"}}},
		"GET /probes":            {perm: "modelcheck:read", accounts: &manifest.RouteAccounts{Action: "read", From: []string{"query:account_id"}}},
		"POST /probe/cancel":     {perm: "modelcheck:manage", accounts: &manifest.RouteAccounts{Action: "update", From: []string{"body:account_id"}}},
	}
	if len(m.Routes) != len(want) {
		t.Errorf("%d routes, want %d", len(m.Routes), len(want))
	}
	p := modelcheck.New()
	for _, r := range m.Routes {
		sig := r.Method + " " + r.Path
		w := want[sig]
		sameAccounts := (w.accounts == nil && r.Accounts == nil) ||
			(w.accounts != nil && r.Accounts != nil && w.accounts.Action == r.Accounts.Action && slices.Equal(w.accounts.From, r.Accounts.From))
		if w.perm != r.Permission || r.Scope != "admin" || !sameAccounts {
			t.Errorf("route %s: permission %q scope %q accounts %+v", sig, r.Permission, r.Scope, r.Accounts)
		}
		// Without a host every route answers an error, but not "no route".
		resp, err := p.HandleHTTP(context.Background(), &pluginv1.HTTPRequest{Method: r.Method, Path: r.Path, RoutePath: r.Path})
		if err != nil || resp.GetStatus() == http.StatusNotFound {
			t.Errorf("route %s is not served: %v", sig, err)
		}
	}
	if len(m.UI.AccountActions) != 1 || m.UI.AccountActions[0].Component != "ModelCheckModal" ||
		m.UI.AccountActions[0].Route != "POST /run" || !m.UI.AccountActions[0].Bulk || len(m.UI.AccountActions[0].Confirm) != 0 {
		t.Errorf("account actions = %+v", m.UI.AccountActions)
	}
	slots := map[string]string{}
	for _, s := range m.UI.Slots {
		slots[s.Slot] = s.Component
	}
	if slots[manifest.SlotAccountListQuota] != "ModelCheckAccountBadge" || slots["account.list.toolbar"] != "ModelCheckMismatchChip" ||
		slots["account.detail.tabs"] != "ModelCheckAccountTab" || m.UI.Pages["dashboard"].Component != "ModelCheckDashboard" {
		t.Errorf("ui = %+v %+v", m.UI.Slots, m.UI.Pages)
	}
}

// TestManifestServes starts the plugin with its embedded manifest.
func TestManifestServes(t *testing.T) {
	h := pluginsdktest.Start(t, modelcheck.New(modelcheck.WithTasks(func(pluginsdk.Host) pluginsdk.Tasks { return nil })),
		pluginsdktest.Options{Manifest: manifestJSON, SkipHandshake: true})
	for _, c := range []string{manifest.CapAppJobs, manifest.CapAppBroadcast, manifest.CapHTTPRoutes} {
		if !slices.Contains(h.Info.GetCapabilities(), c) {
			t.Errorf("capability %s missing from %v", c, h.Info.GetCapabilities())
		}
	}
}

// packageFiles collects the files a package would carry.
func packageFiles(t *testing.T) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case p == ".":
			return nil
		case strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules":
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		case d.IsDir() || !d.Type().IsRegular() || strings.HasSuffix(p, ".go"):
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(p)] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}
