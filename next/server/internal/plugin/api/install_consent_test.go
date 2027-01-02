package api

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/perm"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/install"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/market"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg/pkgtest"
)

// consentFileBody is fileBody with the multipart field consent.
func consentFileBody(t *testing.T, data []byte, consent string) multipartBody {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "guard.s2plugin")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(data)
	_ = mw.WriteField("consent", consent)
	_ = mw.Close()
	return multipartBody{buf: &buf, ct: mw.FormDataContentType()}
}

// guardConsent is the consent of the guard package with sha.
func guardConsent(sha string) install.InstallConsent {
	return install.InstallConsent{PackageSHA256: sha, ConsentRequest: install.ConsentRequest{Grants: []install.GrantInput{
		{Permission: "db.schema"}, {Permission: "gateway.hook"}, {Permission: "events"}, {Permission: "jobs"},
		{Permission: "routes.admin"}, {Permission: "ui.menu"}, {Permission: "ui.native"}}}}
}

// pluginRows counts the plugins and plugin_versions rows.
func (h *harness) pluginRows() (plugins, versions int) {
	h.t.Helper()
	if err := h.db.SQL.QueryRowContext(context.Background(), `SELECT (SELECT count(*) FROM plugins), (SELECT count(*) FROM plugin_versions)`).
		Scan(&plugins, &versions); err != nil {
		h.t.Fatal(err)
	}
	return plugins, versions
}

// serveMarket gives h a store whose default channel (id returned) offers
// key 0.1.0 as data, by publisher pub with trust.
func (h *harness) serveMarket(data []byte, key, pub, trust string) int64 {
	return h.serveMarketPackages(pub, trust, map[string]map[string][]byte{key: {"0.1.0": data}})
}

// serveMarketPackages serves key -> version -> package bytes under publisher pub.
func (h *harness) serveMarketPackages(pub, trust string, pkgs map[string]map[string][]byte) int64 {
	h.t.Helper()
	files := map[string][]byte{}
	idx := market.Index{Version: 2, Publishers: []market.IndexPublisher{{ID: pub, Trust: trust, Status: pkg.PublisherActive}}}
	for key, versions := range pkgs {
		pl := market.IndexPlugin{Key: key, Name: core.LocalizedText{"en": key}, Publisher: pub}
		for ver, data := range versions {
			name := key + "-" + ver + ".s2plugin"
			files["/m/index-main/"+name] = data
			pl.Versions = append(pl.Versions, market.IndexVersion{
				Version: ver, URL: name, SHA256: pkg.SHA256Hex(data), Size: int64(len(data)), HostCompat: ">=0.1.0",
			})
		}
		idx.Plugins = append(idx.Plugins, pl)
	}
	files["/m/index-main/index.json"], _ = json.Marshal(idx)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(files[r.URL.Path])
	}))
	h.t.Cleanup(srv.Close)
	m := market.New(h.db, h.api.d.Install, srv.Client(), market.Options{MaxPackageBytes: 10 << 20, AllowHTTP: true, BaseURL: srv.URL + "/m/"})
	ctx := context.Background()
	if err := m.EnsureStores(ctx); err != nil {
		h.t.Fatal(err)
	}
	srcs, err := m.ListSources(ctx, 0)
	if err != nil || len(srcs) != 2 || !srcs[0].IsDefault {
		h.t.Fatalf("sources: %v %v", srcs, err)
	}
	h.api.d.Market = m
	return srcs[0].ID
}

// POST /plugins/review-upload returns the review and writes nothing; upload
// with consent returns {review, consent}; a consent for another package is
// 409 package_changed, an unreadable one 400.
func TestAPIUploadWithConsent(t *testing.T) {
	h, root := newHarness(t)
	pkgBytes := pkgtest.Build(pkgtest.Guard("guard", "0.1.0", "sub2api"), root)
	sha := pkg.SHA256Hex(pkgBytes)
	if code, _ := h.do("POST", "/plugins/review-upload", "viewer", fileBody(t, pkgBytes)); code != http.StatusForbidden {
		t.Fatalf("viewer review = %d", code)
	}
	code, out := h.do("POST", "/plugins/review-upload", "admin", fileBody(t, pkgBytes))
	if r := data(out); code != 200 || r["package_sha256"] != sha || r["consent_status"] != "" || r["uploaded_at"] != nil {
		t.Fatalf("review = %d %v", code, out)
	}
	if p, v := h.pluginRows(); p != 0 || v != 0 {
		t.Fatalf("review wrote %d plugins, %d versions", p, v)
	}
	if code, out = h.do("POST", "/plugins/upload", "admin", consentFileBody(t, pkgBytes, "{")); code != 400 {
		t.Fatalf("bad consent = %d %v", code, out)
	}
	other, _ := json.Marshal(guardConsent(pkg.SHA256Hex([]byte("other"))))
	if code, out = h.do("POST", "/plugins/upload", "admin", consentFileBody(t, pkgBytes, string(other))); code != 409 || out["error"].(map[string]any)["code"] != "package_changed" {
		t.Fatalf("changed package = %d %v", code, out)
	}
	consent, _ := json.Marshal(guardConsent(sha))
	code, out = h.do("POST", "/plugins/upload", "admin", consentFileBody(t, pkgBytes, string(consent)))
	review, _ := data(out)["review"].(map[string]any)
	res, _ := data(out)["consent"].(map[string]any)
	if code != 200 || review["consent_status"] != install.ConsentApproved || res["status"] != install.StatusInstalled {
		t.Fatalf("upload with consent = %d %v", code, out)
	}
}

// The market preview and install with consent download the version and
// check it against the index, as the install without consent does. Both
// manual upload preview (SigUnsigned) and market preview (SigIndexed) work
// without package signatures (CONTRACTS §136).
func TestAPIMarketWithConsent(t *testing.T) {
	h, _ := newHarness(t)
	pkgBytes := pkgtest.Zip(pkgtest.Files(pkgtest.Guard("guard", "0.1.0", "sub2api")))
	src := h.serveMarket(pkgBytes, "guard", "sub2api", pkg.TrustOfficial)
	if code, out := h.do("POST", "/plugins/review-upload", "admin", fileBody(t, pkgBytes)); code != 200 ||
		data(out)["trust"] != pkg.TrustOfficial || data(out)["signature_status"] != pkg.SigUnsigned {
		t.Fatalf("unsigned upload review = %d %v", code, out)
	}
	body := map[string]any{"source_id": src, "publisher": "sub2api", "key": "guard", "version": "0.1.0"}
	code, out := h.do("POST", "/plugins/review-from-market", "admin", body)
	if r := data(out); code != 200 || r["package_sha256"] != pkg.SHA256Hex(pkgBytes) || r["consent_status"] != "" ||
		r["trust"] != pkg.TrustOfficial || r["signature_status"] != pkg.SigIndexed {
		t.Fatalf("market review = %d %v", code, out)
	}
	if p, v := h.pluginRows(); p != 0 || v != 0 {
		t.Fatalf("review wrote %d plugins, %d versions", p, v)
	}
	body["consent"] = guardConsent(pkg.SHA256Hex(pkgBytes))
	code, out = h.do("POST", "/plugins/install-from-market", "admin", body)
	review, _ := data(out)["review"].(map[string]any)
	if code != 200 || review["consent_status"] != install.ConsentApproved {
		t.Fatalf("market install with consent = %d %v", code, out)
	}
}

// A market version runs with the trust level its index gave: the summary
// and the review show it, while the publisher registered by the install
// stays community (CONTRACTS §136.2).
func TestAPIMarketVersionTrust(t *testing.T) {
	h, _ := newHarness(t)
	pkgBytes := pkgtest.Zip(pkgtest.Files(pkgtest.Guard("acme_guard", "0.1.0", "acme")))
	h.serveMarket(pkgBytes, "acme_guard", "acme", pkg.TrustVerified)
	body := map[string]any{"publisher": "acme", "key": "acme_guard", "version": "0.1.0", "consent": guardConsent(pkg.SHA256Hex(pkgBytes))}
	if code, out := h.do("POST", "/plugins/install-from-market", "admin", body); code != 200 {
		t.Fatalf("market install = %d %v", code, out)
	}
	const id = "_acme__acme_guard"
	if code, out := h.do("GET", "/plugins/"+id, "admin", nil); code != 200 || data(out)["trust"] != pkg.TrustVerified ||
		data(out)["publisher"] != "acme" || data(out)["display_id"] != "acme/acme_guard" {
		t.Fatalf("summary = %d %v", code, out)
	}
	code, out := h.do("GET", "/plugins/"+id+"/versions/0.1.0/review", "admin", nil)
	if code != 200 || data(out)["trust"] != pkg.TrustVerified || data(out)["plugin_key"] != id || data(out)["display_id"] != "acme/acme_guard" {
		t.Fatalf("review = %d %v", code, out)
	}
	var trust string
	if err := h.db.SQL.QueryRow(`SELECT trust_level FROM publishers WHERE name = 'acme'`).Scan(&trust); err != nil || trust != pkg.TrustCommunity {
		t.Fatalf("publisher trust_level = %q %v", trust, err)
	}
}

// POST /plugins/review-upload and /plugins/upload both declare
// plugin:grant:critical on their route specs and reject non-superadmin callers
// (holding plugin:install + step-up proof, without plugin:grant:critical) at
// the install service layer with 403 manual_upload_superadmin before writing
// any row, while market review/install remains available to them.
func TestAPIManualUploadRequiresGrantCriticalAndRouteSpecsMatch(t *testing.T) {
	h, _ := newHarness(t)
	if _, err := h.db.SQL.ExecContext(context.Background(),
		`INSERT INTO users (email, password_hash) VALUES ('nobody@x', 'x'), ('manager@x', 'x'), ('runner@x', 'x'), ('installer@x', 'x')`); err != nil {
		t.Fatal(err)
	}
	r := httpapi.NewRouter(gin.New(), tokens{}, authz{})
	New(Deps{}).RegisterRoutes(r)
	for _, id := range []string{"POST /plugins/upload", "POST /plugins/review-upload"} {
		i := slices.IndexFunc(r.Routes(), func(s httpapi.RouteSpec) bool { return s.ID() == id })
		require.GreaterOrEqual(t, i, 0, id)
		spec := r.Routes()[i]
		assert.Equal(t, []perm.Key{PermInstall}, spec.Keys, id)
		assert.Contains(t, spec.Extra, perm.PluginGrantCritical, id)
	}

	pkgBytes := pkgtest.Zip(pkgtest.Files(pkgtest.Minimal("demo_min", "0.1.0", "sub2api")))
	consentJSON, _ := json.Marshal(install.InstallConsent{
		ConsentRequest: install.ConsentRequest{Grants: []install.GrantInput{{Permission: "kv"}}},
		PackageSHA256:  pkg.SHA256Hex(pkgBytes),
	})
	for _, call := range []struct {
		path string
		body multipartBody
	}{
		{"/plugins/review-upload", fileBody(t, pkgBytes)},
		{"/plugins/upload", fileBody(t, pkgBytes)},
		{"/plugins/upload", consentFileBody(t, pkgBytes, string(consentJSON))},
	} {
		code, out := h.do("POST", call.path, "installer", call.body)
		e, _ := out["error"].(map[string]any)
		details, _ := e["details"].(map[string]any)
		if code != http.StatusForbidden || e["code"] != "permission_denied" ||
			details["permission"] != install.PermGrantCritical || details["reason"] != "manual_upload_superadmin" {
			t.Fatalf("POST %s by installer = %d %v", call.path, code, out)
		}
	}
	if p, v := h.pluginRows(); p != 0 || v != 0 {
		t.Fatalf("refused HTTP uploads wrote %d plugins, %d versions", p, v)
	}

	// Market review and install by the same non-superadmin installer still succeed.
	src := h.serveMarket(pkgBytes, "demo_min", "sub2api", pkg.TrustOfficial)
	mktBody := map[string]any{"source_id": src, "publisher": "sub2api", "key": "demo_min", "version": "0.1.0"}
	if code, out := h.do("POST", "/plugins/review-from-market", "installer", mktBody); code != 200 {
		t.Fatalf("review-from-market by installer = %d %v", code, out)
	}
	if code, out := h.do("POST", "/plugins/install-from-market", "installer", mktBody); code != 200 {
		t.Fatalf("install-from-market by installer = %d %v", code, out)
	}
}
