package market

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// platformNodes are live nodes running the given platforms ("" for a core
// that does not report one).
type platformNodes struct {
	core.NodeRegistry
	platforms []string
}

func (p platformNodes) LiveNodes(context.Context) ([]core.NodeStatus, error) {
	out := make([]core.NodeStatus, len(p.platforms))
	for i, plat := range p.platforms {
		out[i].NodeID = "n" + string(rune('1'+i))
		out[i].OS, out[i].Arch, _ = manifest.SplitPlatform(plat)
	}
	return out, nil
}

// A version listing artifacts: the platform check runs before anything is
// downloaded, this node downloads its own platform's package, and the
// artifacts (with absolute URLs) go to the installer. A version without
// artifacts downloads its one package, the installer checks it.
func TestDownloadArtifacts(t *testing.T) {
	ctx := context.Background()
	amd, arm := []byte("amd64 package"), []byte("arm64 package")
	idx := Index{Version: indexFormat, Publishers: []IndexPublisher{
		{ID: "acme", Name: core.LocalizedText{"en": "Acme"}, Trust: pkg.TrustVerified, Status: pkg.PublisherActive},
	}, Plugins: []IndexPlugin{{Key: "tool", Publisher: "acme", Versions: []IndexVersion{
		{Version: "3.0.0", HostCompat: ">=0.1.0", Artifacts: pkg.Artifacts{
			"linux-amd64":   {URL: "pkgs/tool-3.0.0-linux-amd64.s2plugin", SHA256: pkg.SHA256Hex(amd), Size: int64(len(amd))},
			"linux-arm64":   {URL: "pkgs/tool-3.0.0-linux-arm64.s2plugin", SHA256: pkg.SHA256Hex(arm), Size: int64(len(arm))},
			"darwin-arm64":  {URL: "pkgs/x.s2plugin", SHA256: pkg.SHA256Hex(arm), Size: 1}, // not a store platform: ignored
			"linux-riscv64": {URL: "pkgs/y.s2plugin", SHA256: "short", Size: 1},
		}},
		{Version: "2.0.0", HostCompat: ">=0.1.0", URL: "pkgs/tool-2.0.0.s2plugin", SHA256: pkg.SHA256Hex(amd), Size: int64(len(amd))},
	}}}}
	raw, _ := json.Marshal(idx)
	var downloads atomic.Int32
	files := map[string][]byte{"/m/index-main/pkgs/tool-3.0.0-linux-amd64.s2plugin": amd, "/m/index-main/pkgs/tool-3.0.0-linux-arm64.s2plugin": arm,
		"/m/index-main/pkgs/tool-2.0.0.s2plugin": amd}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/m/index-main/index.json" {
			_, _ = w.Write(raw)
		} else if body, ok := files[r.URL.Path]; ok {
			downloads.Add(1)
			_, _ = w.Write(body)
		} else {
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	db := testutil.DB(t)
	market := func(platform string, nodes ...string) (*Service, int64) {
		s := New(db, fakeInstaller{}, srv.Client(), Options{MaxPackageBytes: 1 << 20, BaseURL: srv.URL + "/m/",
			Nodes: platformNodes{platforms: nodes}, Platform: platform})
		return s, seedChannels(t, s)
	}

	s, src := market("linux-arm64", "linux-amd64", "linux-arm64")
	data, opt, err := s.Download(ctx, src, "acme", "tool", "3.0.0")
	if err != nil || !bytes.Equal(data, arm) {
		t.Fatalf("arm64 node: %q %v", data, err)
	}
	base := srv.URL + "/m/index-main/pkgs/"
	if len(opt.Artifacts) != 2 || opt.Artifacts["linux-amd64"].URL != base+"tool-3.0.0-linux-amd64.s2plugin" ||
		opt.PackageURL != base+"tool-3.0.0-linux-arm64.s2plugin" || opt.Artifacts["linux-arm64"].SHA256 != pkg.SHA256Hex(arm) {
		t.Fatalf("options = %+v", opt)
	}

	// A live node whose platform has no package, or does not report one:
	// refused before any download.
	before := downloads.Load()
	for _, nodes := range [][]string{{"linux-amd64", "linux-riscv64"}, {"linux-amd64", ""}} {
		s, src := market("linux-amd64", nodes...)
		_, _, err := s.Download(ctx, src, "acme", "tool", "3.0.0")
		if ce := core.AsError(err); ce == nil || ce.Code != "platform_unavailable" {
			t.Fatalf("nodes %v: %v", nodes, err)
		}
	}
	if downloads.Load() != before {
		t.Fatal("downloaded before the platform check")
	}
	if _, _, err := func() ([]byte, any, error) {
		s, src := market("linux-riscv64")
		s.opt.Nodes = nil // this node alone
		d, o, err := s.Download(ctx, src, "acme", "tool", "3.0.0")
		return d, o, err
	}(); !strings.Contains(core.AsError(err).Message, "linux-riscv64 is not supported") {
		t.Fatalf("this node's platform missing: %v", err)
	}

	// Without artifacts: the one package, no artifacts for the installer.
	s, src = market("linux-arm64", "linux-arm64")
	if data, opt, err = s.Download(ctx, src, "acme", "tool", "2.0.0"); err != nil || !bytes.Equal(data, amd) || opt.Artifacts != nil {
		t.Fatalf("without artifacts: %v %+v", err, opt)
	}
}
