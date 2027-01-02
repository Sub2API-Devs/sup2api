package e2e

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// AC 15: manual uploads accept unsigned and legacy-signed packages while
// rejecting same-version content mismatches; the store refuses revoked
// publishers and enforces community trust rules (no ui.native).
func TestAC15_SignatureAndTrust(t *testing.T) {
	e := Setup(t)
	admin := e.Admin()

	t.Run("unsigned and legacy signed uploads succeed while content mismatch is rejected", func(t *testing.T) {
		e := e.With(t)
		dp := e.NewDerivedPlugin(admin, "e2e_unsig")
		pkg := dp.Package(e, func(m map[string]any) { m["version"] = "1.0.0" })
		r := e.UploadPlugin(admin, "e2e_unsig-1.0.0.s2plugin", pkg.Bytes(t))
		if r.Status != http.StatusOK {
			t.Fatalf("unsigned upload: %s", r)
		}
		rev := reviewOf(e, r.Data())
		if rev.Get("trust").String() != "verified" || rev.Get("signature_status").String() != "unsigned" {
			t.Fatalf("review trust: %s", rev.Raw)
		}
		t.Cleanup(func() {
			if _, ok := e.Plugin(admin, dp.ID); ok {
				e.Uninstall(admin, dp.ID, true)
			}
		})
		// Uploading the same version with different content is rejected (409).
		diff := dp.Package(e, func(m map[string]any) {
			m["version"] = "1.0.0"
			m["description"] = map[string]any{"en": "altered"}
		})
		if r := e.UploadPlugin(admin, "e2e_unsig-1.0.0-diff.s2plugin", diff.Bytes(t)); r.Status != http.StatusConflict {
			t.Fatalf("same version different content accepted: %s", r)
		}
		// Packages carrying a legacy signature.json are accepted cleanly.
		legacy := dp.Package(e, func(m map[string]any) { m["version"] = "1.0.1" })
		legacy["signature.json"] = []byte(`{"publisher":"legacy","keyId":"old","algorithm":"ed25519","digest":"sha256:00","signature":"00"}`)
		if r := e.UploadPlugin(admin, "e2e_unsig-1.0.1.s2plugin", legacy.Bytes(t)); r.Status != http.StatusOK {
			t.Fatalf("legacy signed upload: %s", r)
		}
	})

	t.Run("revoked publisher in store index is refused", func(t *testing.T) {
		e := e.With(t)
		e.RequireDocker()
		dp := e.NewDerivedPlugin(admin, "e2e_revoke")
		ch := e.NewPlatformChannel(admin, dp)
		ch.Status = "revoked"
		pkgBytes := dp.Package(e, func(m map[string]any) { m["version"] = "1.0.0" }).Bytes(t)
		arts := PlatformPackages{}
		for _, plat := range slices.Compact(slices.Sorted(maps.Values(e.NodePlatforms(admin)))) {
			arts[plat] = pkgBytes
		}
		ch.AddVersion("1.0.0", arts)
		r := e.InstallFromChannel(admin, ch.ID, dp.Publisher, dp.Key, "1.0.0")
		if r.Status != http.StatusForbidden || !strings.Contains(strings.ToLower(string(r.Body)), "revoked") {
			t.Fatalf("revoked store publisher accepted: %s", r)
		}
	})

	t.Run("community publisher cannot request ui.native", func(t *testing.T) {
		e := e.With(t)
		e.RequireDocker()
		dp := e.NewDerivedPlugin(admin, "e2e_native")
		ch := e.NewPlatformChannel(admin, dp)
		ch.Trust = "community"
		plats := slices.Compact(slices.Sorted(maps.Values(e.NodePlatforms(admin))))

		withNative := e.DerivedGuardPackage(dp.Key, dp.Publisher, true, func(m map[string]any) { m["version"] = "1.0.0" }).Bytes(t)
		arts1 := PlatformPackages{}
		for _, plat := range plats {
			arts1[plat] = withNative
		}
		ch.AddVersion("1.0.0", arts1)
		r := e.InstallFromChannel(admin, ch.ID, dp.Publisher, dp.Key, "1.0.0")
		if r.Status == http.StatusOK {
			t.Fatalf("community package with ui.native accepted: %s", r)
		}
		if !strings.Contains(string(r.Body), "ui.native") {
			t.Fatalf("rejection does not name ui.native: %s", r)
		}

		noNative := e.DerivedGuardPackage(dp.Key, dp.Publisher, false, func(m map[string]any) { m["version"] = "1.0.1" }).Bytes(t)
		arts2 := PlatformPackages{}
		for _, plat := range plats {
			arts2[plat] = noNative
		}
		ch.AddVersion("1.0.1", arts2)
		r = e.InstallFromChannel(admin, ch.ID, dp.Publisher, dp.Key, "1.0.1")
		if r.Status != http.StatusOK {
			t.Fatalf("community package without ui.native: %s", r)
		}
		if rv := reviewOf(e, r.Data()); rv.Get("trust").String() != "community" {
			t.Fatalf("trust: %s", rv.Raw)
		}
		admin.API(t, http.MethodPost, "/plugins/"+dp.ID+"/versions/1.0.1/reject", nil)
		Eventually(t, 10*time.Second, time.Second, "rejected plugin gone", func() bool {
			d, ok := e.Plugin(admin, dp.ID)
			return !ok || d.Get("status").String() != "awaiting_consent"
		})
	})
}

// AC 16: guard's native dashboard page and home widget are exposed to the
// console; disabling guard removes them.
func TestAC16_GuardNativeUI(t *testing.T) {
	e := Setup(t)
	admin := e.Admin()
	e.EnsurePlugin(admin, "guard", "")

	ui := admin.OK(t, http.MethodGet, "/ui/plugins", nil).Array()
	g, ok := Find(ui, "key", "guard")
	if !ok {
		t.Fatalf("guard missing from /ui/plugins: %v", ui)
	}
	if g.Get("trust").String() != "official" || g.Get("native_entry").String() == "" || g.Get("asset_base").String() == "" {
		t.Fatalf("guard ui entry: %s", g.Raw)
	}
	if !strings.Contains(g.Get("slots").Raw, "dashboard.widgets") || !strings.Contains(g.Get("pages").Raw, "native") {
		t.Fatalf("guard slots/pages: %s", g.Raw)
	}
	// The entry module is served with long-lived caching.
	entry := strings.TrimRight(g.Get("asset_base").String(), "/") + "/" + strings.TrimPrefix(g.Get("native_entry").String(), "/")
	if !strings.HasPrefix(entry, "http") {
		entry = e.BaseURL + entry
	}
	resp, err := http.Get(entry)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), "javascript") ||
		!strings.Contains(resp.Header.Get("Cache-Control"), "max-age") {
		t.Fatalf("native entry %s: %d %v", entry, resp.StatusCode, resp.Header)
	}
	menuHas := func() bool {
		for _, it := range admin.Menus(t) {
			if it.Get("plugin_key").String() == "guard" {
				return true
			}
		}
		return false
	}
	if !menuHas() {
		t.Fatal("guard menu missing")
	}

	e.Disable(admin, "guard")
	if _, ok := Find(admin.OK(t, http.MethodGet, "/ui/plugins", nil).Array(), "key", "guard"); ok {
		t.Fatal("guard still in /ui/plugins after disable")
	}
	if menuHas() {
		t.Fatal("guard menu still shown after disable")
	}
	e.Enable(admin, "guard")
}
