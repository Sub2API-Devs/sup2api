package e2e

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

// ------------------------------------------------------------------ market

// marketChannel is the store branch whose index the e2e market serves
// (deploy/docker/build-go.sh serves every channel the same index).
const marketChannel = "index-main"

// MarketSource returns the id of the default channel of the plugin store
// (main, its base pointed at the stack's market by SUB2API_MARKET_BASE_URL).
func (e *Env) MarketSource(admin *Session) int64 {
	e.T.Helper()
	srcs := admin.OK(e.T, http.MethodGet, "/market/sources", nil).Array()
	def, ok := Find(srcs, "is_default", "true")
	if !ok || def.Get("branch").String() != "main" {
		e.T.Fatalf("market sources = %s, want the default channel main", srcs)
	}
	return def.Get("id").Int()
}

// MarketIndex fetches the static index.json of the main channel served by
// Caddy.
func (e *Env) MarketIndex() gjson.Result {
	e.T.Helper()
	r := NewClient(e.BaseURL).Do(e.T, http.MethodGet, "/market/"+marketChannel+"/index.json", nil)
	if r.Status != 200 {
		e.T.Fatalf("market index: %s", r)
	}
	return r.JSON()
}

// MarketPackage downloads a first-party package listed in the static index.
func (e *Env) MarketPackage(key, version string) []byte {
	e.T.Helper()
	idx := e.MarketIndex()
	for _, p := range idx.Get("plugins").Array() {
		if p.Get("key").String() != key || p.Get("publisher").String() != "sub2api" {
			continue
		}
		for _, v := range p.Get("versions").Array() {
			if v.Get("version").String() != version {
				continue
			}
			u := v.Get("url").String()
			if !strings.Contains(u, "://") {
				u = e.BaseURL + "/market/" + marketChannel + "/" + strings.TrimPrefix(u, "./")
			}
			resp, err := http.Get(u)
			if err != nil {
				e.T.Fatalf("download %s: %v", u, err)
			}
			defer resp.Body.Close()
			data, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != 200 {
				e.T.Fatalf("download %s: HTTP %d", u, resp.StatusCode)
			}
			if int64(len(data)) != v.Get("size").Int() || sha256hex(data) != v.Get("sha256").String() {
				e.T.Fatalf("market package %s@%s does not match index size/sha256", key, version)
			}
			return data
		}
	}
	e.T.Fatalf("%s@%s not in market index", key, version)
	return nil
}

// ------------------------------------------------------------------ install

// InstallFromMarket calls POST /plugins/install-from-market and returns the review.
func (e *Env) InstallFromMarket(admin *Session, key, version string) gjson.Result {
	e.T.Helper()
	src := e.MarketSource(admin)
	d := admin.OK(e.T, http.MethodPost, "/plugins/install-from-market",
		map[string]any{"source_id": src, "publisher": "sub2api", "key": key, "version": version})
	return reviewOf(e, d)
}

// UploadPlugin uploads a package and returns the raw response. A 409
// cluster_change_busy (another cluster change, such as the previous test's
// uninstall, is being submitted) is retried for a while.
func (e *Env) UploadPlugin(admin *Session, filename string, data []byte) *Resp {
	e.T.Helper()
	var r *Resp
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Second) {
		r = admin.Upload(e.T, "/plugins/upload", "file", filename, data)
		if r.ErrCode() != "cluster_change_busy" || time.Now().After(deadline) {
			return r
		}
	}
}

func reviewOf(e *Env, d gjson.Result) gjson.Result {
	e.T.Helper()
	if d.Get("review").Exists() {
		d = d.Get("review")
	}
	for _, f := range []string{"plugin_key", "version", "trust", "signature_status", "host_permissions"} {
		if !d.Get(f).Exists() {
			e.T.Fatalf("review lacks %q: %s", f, d.Raw)
		}
	}
	return d
}

// ConsentAll approves every requested host permission and grants every
// row of each plugin permission the consent creates (review new=true) to
// roleKeys instead of its manifest defaults; none keeps the defaults.
func (e *Env) ConsentAll(admin *Session, review gjson.Result, roleKeys []string) {
	e.T.Helper()
	var overrides map[string]any
	if len(roleKeys) > 0 {
		roles := map[string]bool{}
		for _, r := range roleKeys {
			roles[r] = true
		}
		overrides = map[string]any{}
		for _, up := range review.Get("user_permissions").Array() {
			if up.Get("new").Bool() {
				overrides[up.Get("key").String()] = roles
			}
		}
	}
	e.Consent(admin, review, overrides)
}

// Consent approves every requested host permission with
// newPermissionRoles as new_permission_roles (local key -> role -> true or
// scopes; nil keeps every manifest default).
func (e *Env) Consent(admin *Session, review gjson.Result, newPermissionRoles map[string]any) {
	e.T.Helper()
	grants := []map[string]any{}
	for _, p := range review.Get("host_permissions").Array() {
		g := map[string]any{"permission": p.Get("id").String()}
		if s := p.Get("scope"); s.Exists() && s.Type != gjson.Null {
			g["scope"] = s.Value()
		}
		grants = append(grants, g)
	}
	body := map[string]any{"grants": grants, "denied": []string{}}
	if newPermissionRoles != nil {
		body["new_permission_roles"] = newPermissionRoles
	}
	admin.OK(e.T, http.MethodPost,
		fmt.Sprintf("/plugins/%s/versions/%s/consent", review.Get("plugin_key").String(), review.Get("version").String()), body)
}

// Plugin returns GET /plugins/:key, or ok=false on 404.
func (e *Env) Plugin(admin *Session, key string) (gjson.Result, bool) {
	e.T.Helper()
	r := admin.API(e.T, http.MethodGet, "/plugins/"+key, nil)
	if r.Status == 404 {
		return gjson.Result{}, false
	}
	if r.Status != 200 {
		e.T.Fatalf("plugin detail: %s", r)
	}
	return r.Data(), true
}

// PluginPermissions returns the plugin's module of GET /permissions, or
// ok=false when the catalog holds none of its permissions.
func (e *Env) PluginPermissions(admin *Session, key string) (gjson.Result, bool) {
	e.T.Helper()
	return Find(admin.OK(e.T, http.MethodGet, "/permissions", nil).Array(), "plugin_key", key)
}

// PluginNodeStates extracts node -> state from a plugin detail. It accepts
// the fields "nodes" or "node_states" with "node_id" and "state"/"status".
func PluginNodeStates(d gjson.Result) map[string]string {
	out := map[string]string{}
	nodes := d.Get("nodes")
	if !nodes.Exists() {
		nodes = d.Get("node_states")
	}
	for _, n := range nodes.Array() {
		id := n.Get("node_id").String()
		st := n.Get("state").String()
		if s := n.Get("state"); s.IsObject() {
			st = s.Get("state").String()
		}
		if st == "" {
			st = n.Get("status").String()
		}
		out[id] = st
	}
	return out
}

// Enable starts an enable rollout and waits until the plugin is enabled on
// every live node.
func (e *Env) Enable(admin *Session, key string) {
	e.T.Helper()
	admin.OK(e.T, http.MethodPost, "/plugins/"+key+"/enable", nil)
	e.WaitPlugin(admin, key, "enabled", "")
}

// Disable disables a plugin and waits for the disable rollout to finish.
func (e *Env) Disable(admin *Session, key string) {
	e.T.Helper()
	admin.OK(e.T, http.MethodPost, "/plugins/"+key+"/disable", nil)
	e.WaitPlugin(admin, key, "disabled", "")
}

// Upgrade starts an upgrade rollout to version and waits for it.
func (e *Env) Upgrade(admin *Session, key, version string) {
	e.T.Helper()
	admin.OK(e.T, http.MethodPost, "/plugins/"+key+"/upgrade", map[string]any{"version": version})
	e.WaitPlugin(admin, key, "enabled", version)
}

// Uninstall removes a plugin (DELETE /plugins/:key?purge=).
func (e *Env) Uninstall(admin *Session, key string, purge bool) {
	e.T.Helper()
	// A rollout still running (the disable that revoking its publisher
	// starts) answers 409 until it finishes.
	var r *Resp
	Eventually(e.T, 30*time.Second, time.Second, "uninstall "+key, func() bool {
		r = admin.API(e.T, http.MethodDelete, "/plugins/"+key, nil, Query("purge", fmt.Sprint(purge)))
		return r.Status != 409
	})
	if r.Status != 200 && r.Status != 204 {
		e.T.Fatalf("uninstall: %s", r)
	}
	Eventually(e.T, 30*time.Second, time.Second, "plugin "+key+" removed", func() bool {
		_, ok := e.Plugin(admin, key)
		return !ok
	})
}

// UninstallPurgeAccounts uninstalls a (disabled) plugin and soft-deletes the
// accounts of its account types (CONTRACTS §14.3 purge_accounts).
func (e *Env) UninstallPurgeAccounts(admin *Session, key string) {
	e.T.Helper()
	// status=disabled is reported before the disable rollout is fully
	// closed; uninstall answers 409 until then.
	var r *Resp
	Eventually(e.T, 30*time.Second, time.Second, "uninstall "+key+" with purge_accounts", func() bool {
		r = admin.API(e.T, http.MethodDelete, "/plugins/"+key, nil, Query("purge", "false", "purge_accounts", "true"))
		return r.Status != 409
	})
	if r.Status != 200 && r.Status != 204 {
		e.T.Fatalf("uninstall with purge_accounts: %s", r)
	}
	Eventually(e.T, 30*time.Second, time.Second, "plugin "+key+" removed", func() bool {
		_, ok := e.Plugin(admin, key)
		return !ok
	})
}

// WaitPlugin waits until the plugin has status (and active_version, if set)
// and its rollout has finished; for "enabled", every node must also report
// "active". The current-rollout API returns 200 with data:null when none is
// open; transport/server errors do not prove completion.
func (e *Env) WaitPlugin(admin *Session, key, status, version string) gjson.Result {
	e.T.Helper()
	var last gjson.Result
	var lastRollout string
	msg := func() string {
		return fmt.Sprintf("plugin %s status=%s version=%s (last detail: %s; rollout: %s)", key, status, version, last.Raw, lastRollout)
	}
	Eventually(e.T, 90*time.Second, time.Second, msg, func() bool {
		r := admin.API(e.T, http.MethodGet, "/plugins/"+key+"/rollouts/current", nil)
		lastRollout = r.String()
		if r.Status >= 500 {
			return false
		}
		if r.Status != http.StatusOK {
			e.T.Fatalf("cannot determine rollout completion for %s: %s", key, r)
		}
		if !r.Data().Exists() || (r.Data().Type != gjson.Null && !r.Data().IsObject()) {
			e.T.Fatalf("invalid current rollout response for %s: %s", key, r)
		}
		switch ph := r.Data().Get("phase").String(); ph {
		case "preparing", "activating":
			// Disable publishes status=disabled before nodes acknowledge it.
			// Returning now makes the next enable/uninstall race that rollout.
			return false
		case "failed", "cancelled", "rolled_back":
			e.T.Fatalf("rollout of %s ended in %s: %s", key, ph, r.Data().Raw)
		}
		d, ok := e.Plugin(admin, key)
		if !ok {
			return false
		}
		last = d
		if d.Get("status").String() != status {
			return false
		}
		if version != "" && d.Get("active_version").String() != version {
			return false
		}
		if status == "enabled" {
			states := PluginNodeStates(d)
			if len(states) < len(e.NodeURLs) {
				return false
			}
			for _, st := range states {
				if st != "active" {
					return false
				}
			}
		}
		return true
	})
	return last
}

// EnsurePlugin makes key@version (version "" = whatever the market's newest
// base version is, or the currently active one) installed and enabled.
// Different installed versions are replaced: newer via upgrade, older by
// uninstall(purge)+install.
func (e *Env) EnsurePlugin(admin *Session, key, version string) {
	e.T.Helper()
	d, ok := e.Plugin(admin, key)
	if ok && (version == "" || d.Get("active_version").String() == version) {
		switch d.Get("status").String() {
		case "enabled":
			e.WaitPlugin(admin, key, "enabled", version)
			return
		case "disabled", "installed":
			e.Enable(admin, key)
			return
		}
	}
	if ok && d.Get("builtin").Bool() {
		// Built-in plugins cannot be uninstalled: only forward upgrades work.
		if d.Get("status").String() != "enabled" {
			e.Enable(admin, key)
			d, _ = e.Plugin(admin, key)
		}
		if active := d.Get("active_version").String(); version != "" && active != version {
			if semverLess(version, active) {
				e.T.Skipf("built-in %s is at %s and cannot go back to %s; run on a fresh deployment", key, active, version)
			}
			rev := e.InstallFromMarket(admin, key, version)
			if rev.Get("consent_status").String() == "awaiting_consent" {
				e.ConsentAll(admin, rev, []string{"admin"})
			}
			e.Upgrade(admin, key, version)
		}
		return
	}
	if ok {
		// Replace whatever is installed: simplest and independent of semver order.
		e.Uninstall(admin, key, true)
	}
	if version == "" {
		version = e.defaultVersion(key)
	}
	rev := e.InstallFromMarket(admin, key, version)
	e.ConsentAll(admin, rev, []string{"admin"})
	e.Enable(admin, key)
}

// defaultVersion is the lowest non-prerelease version listed for key.
func (e *Env) defaultVersion(key string) string {
	e.T.Helper()
	for _, p := range e.MarketIndex().Get("plugins").Array() {
		if p.Get("key").String() != key {
			continue
		}
		best := ""
		for _, v := range p.Get("versions.#.version").Array() {
			s := v.String()
			if strings.Contains(s, "-") {
				continue
			}
			if best == "" || s < best {
				best = s
			}
		}
		if best != "" {
			return best
		}
	}
	e.T.Fatalf("plugin %s not in market", key)
	return ""
}

// PluginRoute calls /api/v1/p/:key/<path> on base (LB or a single node URL).
func (e *Env) PluginRoute(s *Session, base, method, key, path string, body any) *Resp {
	e.T.Helper()
	c := &Client{Base: base, HTTP: s.HTTP, Token: s.Token}
	return c.API(e.T, method, "/p/"+key+path, body)
}

// semverLess compares release versions "x.y.z" numerically (pre-release
// suffixes are ignored).
func semverLess(a, b string) bool {
	pa, pb := strings.Split(strings.SplitN(a, "-", 2)[0], "."), strings.Split(strings.SplitN(b, "-", 2)[0], ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x < y
		}
	}
	return false
}

// ------------------------------------------------------------------ platforms (CONTRACTS §146)

// NodePlatforms maps each live node id to the platform it reports (GET
// /nodes platform; node-2 runs with SUB2API_TEST_NODE_PLATFORM, compose
// E2E_NODE2_PLATFORM).
func (e *Env) NodePlatforms(admin *Session) map[string]string {
	e.T.Helper()
	out := map[string]string{}
	for _, n := range e.ClusterNodes(admin) {
		out[n.Get("node_id").String()] = n.Get("platform").String()
	}
	return out
}

// MixedPlatforms returns the platform node-1 runs on (its real one) and the
// one node-2 reports, and skips the test unless the two differ: a cluster
// of mixed platforms, whose node-2 runs the binaries of node-1's platform.
func (e *Env) MixedPlatforms(admin *Session) (own, other string) {
	e.T.Helper()
	var p map[string]string
	Eventually(e.T, 30*time.Second, time.Second, "both nodes report a platform", func() bool {
		p = e.NodePlatforms(admin)
		return p["node-1"] != "" && p["node-2"] != ""
	})
	own, other = p["node-1"], p["node-2"]
	if own == other {
		e.T.Skipf("node-1 and node-2 both report %s: set E2E_NODE2_PLATFORM to the other platform", own)
	}
	return own, other
}

// PlatformPackages are a version's packages by platform key.
type PlatformPackages map[string][]byte

// PlatformBuilds builds version of plugin dp for a mixed cluster
// (MixedPlatforms): the package of own carries own's binary only, as a
// store package does; the package of other carries both platforms, since
// node-2 only reports other and runs own's binary. Platforms not in want
// are left out (a version not released for them).
func (e *Env) PlatformBuilds(dp DerivedPlugin, version, own, other string, want ...string) PlatformPackages {
	e.T.Helper()
	setVersion := func(m map[string]any) { m["version"] = version }
	out := PlatformPackages{}
	for _, plat := range want {
		pkg := dp.Package(e, setVersion)
		if plat == own {
			for p := range pkg {
				if strings.HasPrefix(p, "runtimes/") && !strings.HasPrefix(p, "runtimes/"+own+"/") {
					delete(pkg, p)
				}
			}
		} else if plat != other {
			e.T.Fatalf("platform %s is neither %s nor %s", plat, own, other)
		}
		out[plat] = pkg.Bytes(e.T)
	}
	return out
}

// PlatformChannel is a channel of the official store whose index the test
// writes into the stack's market (index-<Branch>/), listing plugins of
// derived publishers with packages by platform (artifacts).
type PlatformChannel struct {
	ID     int64
	Branch string
	Trust  string
	Status string
	e      *Env
	admin  *Session
	plugin DerivedPlugin
	vers   []map[string]any
	files  map[string][]byte
}

// NewPlatformChannel adds a channel to the official store for plugin dp,
// removed (with its index directory in the market volume) when the test
// ends. Publish writes its index.
func (e *Env) NewPlatformChannel(admin *Session, dp DerivedPlugin) *PlatformChannel {
	e.T.Helper()
	def := e.MarketSource(admin)
	var store int64
	for _, s := range admin.OK(e.T, http.MethodGet, "/market/sources", nil).Array() {
		if s.Get("id").Int() == def {
			store = s.Get("store_id").Int()
		}
	}
	branch := fmt.Sprintf("e2e-plat-%s-%d", e.RunID, nextSeq())
	c := &PlatformChannel{Branch: branch, e: e, admin: admin, plugin: dp, files: map[string][]byte{}}
	// The index exists before the channel: a channel's index is read when
	// it is listed.
	c.Publish()
	e.T.Cleanup(func() { e.RemoveMarket("index-" + branch) })
	d := admin.OK(e.T, http.MethodPost, fmt.Sprintf("/market/stores/%d/sources", store), map[string]any{"name": branch, "branch": branch})
	c.ID = d.Get("id").Int()
	e.T.Cleanup(func() { admin.API(e.T, http.MethodDelete, fmt.Sprintf("/market/sources/%d", c.ID), nil) })
	return c
}

// AddVersion lists version (its host_compat that of pkgs' manifest) with
// an artifact per package and publishes the index again.
func (c *PlatformChannel) AddVersion(version string, pkgs PlatformPackages) {
	c.e.T.Helper()
	arts := map[string]any{}
	hostCompat := ""
	for plat, data := range pkgs {
		name := fmt.Sprintf("pkgs/%s-%s-%s.s2plugin", c.plugin.Key, version, plat)
		c.files[name] = data
		arts[plat] = map[string]any{"url": name, "sha256": sha256hex(data), "size": len(data)}
		hostCompat = fmt.Sprint(ReadPackage(c.e.T, data).Manifest(c.e.T)["hostCompat"])
	}
	c.vers = append([]map[string]any{{"version": version, "host_compat": hostCompat, "artifacts": arts}}, c.vers...)
	c.Publish()
}

// Publish writes the channel's index.json and packages into the market
// volume (a one-off container of the node image, as root: the volume is
// read-only to Caddy).
func (c *PlatformChannel) Publish() {
	e := c.e
	e.T.Helper()
	pub := c.plugin.Publisher
	trust := c.Trust
	if trust == "" {
		trust = "verified"
	}
	status := c.Status
	if status == "" {
		status = "active"
	}
	idx := map[string]any{
		"version": 2, "generated_at": time.Now().UTC().Format(time.RFC3339),
		"publishers": []any{map[string]any{"id": pub, "name": map[string]any{"en": pub}, "trust": trust, "status": status}},
		"plugins": []any{map[string]any{"key": c.plugin.Key, "publisher": pub, "name": map[string]any{"en": "E2E " + c.plugin.Key},
			"description": map[string]any{"en": "packages by platform"}, "repo": "e2e/" + c.plugin.Key, "versions": c.vers}},
	}
	raw, err := json.Marshal(idx)
	if err != nil {
		e.T.Fatal(err)
	}
	files := map[string][]byte{"index.json": raw}
	maps.Copy(files, c.files)
	e.WriteMarket("index-"+c.Branch, files)
}

// WriteMarket writes files (path -> content) under dir of the stack's
// market volume.
func (e *Env) WriteMarket(dir string, files map[string][]byte) {
	e.T.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	dirs := map[string]bool{}
	names := slices.Sorted(maps.Keys(files))
	for _, n := range names {
		full := path.Join(dir, n)
		for d := path.Dir(full); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	for _, d := range slices.Sorted(maps.Keys(dirs)) {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o755}); err != nil {
			e.T.Fatal(err)
		}
	}
	for _, n := range names {
		b := files[n]
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: path.Join(dir, n), Mode: 0o644, Size: int64(len(b))}); err != nil {
			e.T.Fatal(err)
		}
		if _, err := tw.Write(b); err != nil {
			e.T.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		e.T.Fatal(err)
	}
	e.DockerInput(buf.Bytes(), e.marketRun("tar", "-x", "-C", "/market")...)
}

// RemoveMarket removes dir of the stack's market volume (the way
// WriteMarket writes it).
func (e *Env) RemoveMarket(dir string) {
	e.T.Helper()
	e.Docker(e.marketRun("rm", "-rf", path.Join("/market", dir))...)
}

// marketRun is the docker arguments running cmd (with args) in a one-off
// container of the node image, as root, with the market volume at /market
// (read-only to Caddy), reading stdin.
func (e *Env) marketRun(cmd string, args ...string) []string {
	image := strings.TrimSpace(e.Docker("inspect", "--format", "{{.Config.Image}}", e.Container("node-1")))
	return append([]string{"run", "--rm", "-i", "--user", "0:0", "--network", "none",
		"-v", e.Project + "_market:/market", "--entrypoint", cmd, image}, args...)
}

// InstallFromChannel calls POST /plugins/install-from-market for
// publisher's key@version from channel src and returns the response (a 409
// platform_unavailable when a live node's platform has no package).
func (e *Env) InstallFromChannel(admin *Session, src int64, publisher, key, version string) *Resp {
	e.T.Helper()
	return admin.API(e.T, http.MethodPost, "/plugins/install-from-market",
		map[string]any{"source_id": src, "publisher": publisher, "key": key, "version": version})
}

// ChannelPlugin is plugin key of the listing of channel src, read afresh
// (refresh=true).
func (e *Env) ChannelPlugin(admin *Session, src int64, key string) gjson.Result {
	e.T.Helper()
	list := admin.OK(e.T, http.MethodGet, "/market/plugins", nil, Query("source_id", itoa(src)), Query("refresh", "true")).Array()
	p, ok := Find(list, "key", key)
	if !ok {
		e.T.Fatalf("%s not listed by channel %d: %v", key, src, list)
	}
	return p
}

// AssertPlatformRefused checks that r is the 409 platform_unavailable of a
// version without a package for node-2's platform other.
func AssertPlatformRefused(t testing.TB, r *Resp, other string) {
	t.Helper()
	if r.Status != http.StatusConflict || r.ErrCode() != "platform_unavailable" {
		t.Fatalf("want 409 platform_unavailable, got %s", r)
	}
	var missing bool
	for _, is := range r.JSON().Get("error.details.issues").Array() {
		missing = missing || is.Get("code").String() == "node_platform_missing" && is.Get("node_id").String() == "node-2" && is.Get("platform").String() == other
	}
	if !missing {
		t.Fatalf("issues lack node-2 (%s) node_platform_missing: %s", other, r)
	}
}

// NodePackages lists the sha256 of the packages node n holds for plugin
// key (each version directory's package.s2plugin: the package of the
// node's platform it downloaded and loaded).
func (e *Env) NodePackages(n int, key string) []string {
	e.T.Helper()
	out := e.NodeExec(n, fmt.Sprintf(`sha256sum /var/lib/sub2api/plugins/%s/*/package.s2plugin 2>/dev/null || true`, key))
	var sums []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			sums = append(sums, f[0])
		}
	}
	slices.Sort(sums)
	return slices.Compact(sums)
}
