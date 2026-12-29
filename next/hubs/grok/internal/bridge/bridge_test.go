package bridge

import (
	"slices"
	"strings"
	"testing"

	subhubbridge "github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
)

func TestConfigureKeepsTheHelperContract(t *testing.T) {
	t.Parallel()
	cfg := Configure(subhubbridge.Config{CLIBin: "/x", StateDir: "/s", ExtraInheritedEnv: []string{"EXTRA"}})
	if cfg.CLIBin != "/x" || cfg.StateDir != "/s" {
		t.Fatalf("deployment settings changed: %+v", cfg)
	}
	if cfg.BinarySpec.BinaryName != "sub2api-grok-cli" || cfg.BinarySpec.AppDirName != "grok-hub" ||
		cfg.BinarySpec.StateDirEnv != "GROK_HUB_STATE_DIR" || cfg.CLIBinEnv != "GROK_HUB_CLI_BIN" ||
		cfg.BridgeTokenEnv != "SUB2API_GROK_BRIDGE_TOKEN" {
		t.Fatalf("helper names = %+v %s %s", cfg.BinarySpec, cfg.CLIBinEnv, cfg.BridgeTokenEnv)
	}
	// The helper cannot see a custom CA bundle that is not passed on.
	if !slices.Equal(cfg.ExtraInheritedEnv, []string{"GROK_EXTRA_CA_BUNDLE", "EXTRA"}) {
		t.Fatalf("inherited environment = %v", cfg.ExtraInheritedEnv)
	}
	if !slices.Equal(cfg.SecretKeyPrefixes, []string{"gkh_adm_", "gkh_ak_", "s2h_"}) {
		t.Fatalf("masked prefixes = %v", cfg.SecretKeyPrefixes)
	}

	const url, js = "https://cli-chat-proxy.grok.com/v1/responses", "application/json"
	large, small := strings.Repeat("x", 64<<10), strings.Repeat("x", 64<<10-1)
	for _, tc := range []struct {
		method, contentType, encoding, body string
		want                                bool
	}{
		{"POST", js, "", large, true},
		{"post", "application/json; charset=utf-8", "", large, true},
		{"POST", js, "", small, false},
		{"POST", js, "gzip", large, false},
		{"POST", "multipart/form-data; boundary=x", "", large, false},
		{"GET", js, "", large, false},
	} {
		if got := cfg.ShouldCompressZstd(tc.method, url, tc.contentType, tc.encoding, []byte(tc.body)); got != tc.want {
			t.Errorf("%s %q %q %d bytes: compress = %v", tc.method, tc.contentType, tc.encoding, len(tc.body), got)
		}
	}
}
