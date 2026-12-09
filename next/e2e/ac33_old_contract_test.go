package e2e

import (
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
	"github.com/tidwall/gjson"
)

// oldProtocolSource makes a guard build answer the go-plugin handshake with
// the plugin protocol before the current one: what a binary built with the
// SDK of the previous contract reports.
const oldProtocolSource = `package main

import "github.com/Sub2API-Devs/sup2api/next/sdk/protocol"

func init() { protocol.Handshake.ProtocolVersion = protocol.ProtocolVersion - 1 }
`

// oldAccountType is the accountTypes of a manifest of an older contract:
// one type with typ's fields, whose platform entry has platform's.
func oldAccountType(typ, platform map[string]any) []any {
	at := map[string]any{"id": "old", "label": map[string]any{"en": "Old"}, "platforms": []any{platform}}
	maps.Copy(at, typ)
	platform["platform"] = "anthropic"
	return []any{at}
}

// requireNothingRecorded fails when the refused upload of dp left a plugin
// or a version row.
func requireNothingRecorded(e *Env, admin *Session, dp DerivedPlugin) {
	e.T.Helper()
	if _, ok := e.Plugin(admin, dp.ID); ok {
		e.T.Fatalf("a refused upload left plugin %s", dp.ID)
	}
	e.RequireDocker()
	if rows := e.SQL(fmt.Sprintf(`SELECT count(*) FROM plugin_versions WHERE plugin_key=%s`, sqlText(dp.ID))); len(rows) != 1 || rows[0] != "0" {
		e.T.Fatalf("a refused upload left version rows: %v", rows)
	}
}

// AC 33: packages built for an older plugin contract are refused, those the
// core can tell with one fixed message (DESIGN §9.2; design #25 §PA.1).
//   - A manifest of an older contract is refused at upload with that
//     message, and no version row is left: runtime "none", an
//     accountTypes[].upstream block, a removed capability (the contract
//     before forwarding v2), and what protocol 3 retired on an account
//     type's platform entry: adapted, adaptOptions, or no answer.
//   - A package whose manifest shows nothing of an older contract (a plugin
//     without account types) is kept out by its hostCompat, which ends
//     before the first core of the protocol: an ordinary field error.
//   - With only hostCompat edited and the binary not rebuilt, the package is
//     uploaded (its manifest is current) but refused when it is loaded, at
//     the handshake, with the one message, and the plugin list shows why.
func TestAC33_OldContractPackagesRefused(t *testing.T) {
	e := Setup(t)
	admin := e.Admin()
	hostVersion := e.NodeHealth(1).Get("version").String()
	if hostVersion == "" {
		t.Fatal("/healthz has no version")
	}

	for name, edit := range map[string]func(m map[string]any){
		"runtime none": func(m map[string]any) { m["runtime"] = "none"; delete(m, "entry") },
		"upstream block": func(m map[string]any) {
			m["accountTypes"] = oldAccountType(map[string]any{"upstream": map[string]any{"preset": "anthropic"}}, map[string]any{"answer": "passthrough"})
		},
		"removed capability": func(m map[string]any) {
			m["capabilities"] = append(m["capabilities"].([]any), map[string]any{"id": "platform.execute.v1"})
		},
		"adapted endpoints": func(m map[string]any) {
			m["accountTypes"] = oldAccountType(nil, map[string]any{"answer": "passthrough", "adapted": map[string]any{"chat_completions": map[string]any{}}})
		},
		"adapt options": func(m map[string]any) {
			m["accountTypes"] = oldAccountType(nil, map[string]any{"answer": "passthrough", "adaptOptions": map[string]any{"model": "claude-sonnet-4-5"}})
		},
		"account platform without answer": func(m map[string]any) { m["accountTypes"] = oldAccountType(nil, map[string]any{}) },
	} {
		t.Run(name, func(t *testing.T) {
			e := e.With(t)
			dp := e.NewDerivedPlugin(admin, "e2eold")
			pkg := dp.Package(e, edit)
			version := fmt.Sprint(pkg.Manifest(t)["version"])
			r := e.UploadPlugin(admin, dp.Key+".s2plugin", pkg.Bytes(t))
			want := protocol.OutdatedContractMessage(manifest.DisplayID(dp.ID), version, hostVersion)
			if r.Status != http.StatusBadRequest || r.JSON().Get("error.message").String() != want {
				t.Fatalf("upload: %s\nwant 400 with %q", r, want)
			}
			if f, ok := Find(r.JSON().Get("error.details.fields").Array(), "code", "outdated_contract"); !ok || f.Get("message").String() != want {
				t.Fatalf("upload field error: %s", r.Body)
			}
			requireNothingRecorded(e, admin, dp)
		})
	}

	t.Run("hostCompat of the previous protocol refused at upload", func(t *testing.T) {
		e := e.With(t)
		dp := e.NewDerivedPlugin(admin, "e2eoldhost")
		// Every plugin of the previous protocol ends its range before the
		// first core of this one.
		pkg := dp.Package(e, func(m map[string]any) { m["hostCompat"] = ">=0.1.0 <" + protocol.FirstCoreVersion })
		r := e.UploadPlugin(admin, dp.Key+".s2plugin", pkg.Bytes(t))
		if r.Status != http.StatusBadRequest || r.ErrCode() != "invalid_argument" {
			t.Fatalf("upload: %s\nwant 400 invalid_argument", r)
		}
		fields := r.JSON().Get("error.details.fields").Array()
		if f, ok := Find(fields, "field", "hostCompat"); !ok || f.Get("code").String() != "incompatible" || !strings.Contains(f.Get("message").String(), hostVersion) {
			t.Fatalf("upload field error: %s", r.Body)
		}
		// Its manifest declares nothing an older contract did.
		if _, ok := Find(fields, "code", "outdated_contract"); ok {
			t.Fatalf("a manifest of the current contract is called outdated: %s", r.Body)
		}
		requireNothingRecorded(e, admin, dp)
	})

	t.Run("binary of the previous protocol refused at load", func(t *testing.T) {
		e := e.With(t)
		dp := e.NewDerivedPlugin(admin, "e2eoldbin")
		// The manifest is the current one, hostCompat included: what editing
		// hostCompat alone, without building again, makes of an old package.
		pkg := dp.Package(e)
		m := pkg.Manifest(t)
		version := fmt.Sprint(m["version"])
		for p := range pkg {
			if rest, ok := strings.CutPrefix(p, "runtimes/"); ok {
				osArch, _, _ := strings.Cut(rest, "/")
				goos, goarch, _ := strings.Cut(osArch, "-")
				pkg[p] = buildGuardBinary(t, goos, goarch, dp.ID, version, map[string]string{"zz_e2e_old_protocol.go": oldProtocolSource})
			}
		}
		pkg.Sign(t, dp.Signer)
		rev := e.UploadPackage(admin, pkg)
		e.ConsentAll(admin, rev, []string{"admin"})
		t.Cleanup(func() {
			admin.API(t, http.MethodPost, "/plugins/"+dp.ID+"/disable", nil)
			Eventually(t, 60*time.Second, time.Second, "uninstall "+dp.ID, func() bool {
				r := admin.API(t, http.MethodDelete, "/plugins/"+dp.ID, nil, Query("purge", "true"))
				return r.Status == 200 || r.Status == 204 || r.Status == 404
			})
		})
		admin.API(t, http.MethodPost, "/plugins/"+dp.ID+"/enable", nil)
		want := protocol.OutdatedContractMessage(manifest.DisplayID(dp.ID), version, hostVersion)
		// The nodes refuse to prepare the version, with the one message, and
		// the plugin list says so; the refusal the console shows outlives
		// the failed rollout: the rollout kept the code with each node's
		// outcome.
		var listed gjson.Result
		Eventually(t, 90*time.Second, time.Second, func() string { return "refusal in the plugin list: " + listed.Raw }, func() bool {
			listed, _ = Find(admin.ListAll(t, "/plugins"), "key", dp.ID)
			return listed.Get("refusal.code").String() == "outdated_contract"
		})
		if listed.Get("status").String() == "enabled" {
			t.Fatalf("the refused plugin is enabled: %s", listed.Raw)
		}
		if r := listed.Get("refusal"); r.Get("code").String() != "outdated_contract" || r.Get("version").String() != version ||
			r.Get("host_version").String() != hostVersion || r.Get("message").String() != want ||
			r.Get("protocol_version").Int() != protocol.ProtocolVersion || r.Get("first_core_version").String() != protocol.FirstCoreVersion {
			t.Fatalf("refusal: %s", listed.Raw)
		}
		d, _ := e.Plugin(admin, dp.ID)
		for node, st := range PluginNodeStates(d) {
			if st == "active" {
				t.Fatalf("%s runs the refused plugin: %s", node, d.Raw)
			}
		}
	})
}
