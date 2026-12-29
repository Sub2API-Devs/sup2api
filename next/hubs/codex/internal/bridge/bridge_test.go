package bridge

import (
	"slices"
	"testing"

	subhubbridge "github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
)

func TestConfigureKeepsTheHelperContract(t *testing.T) {
	t.Parallel()
	cfg := Configure(subhubbridge.Config{CLIBin: "/x", StateDir: "/s", ExtraInheritedEnv: []string{"EXTRA"}})
	if cfg.CLIBin != "/x" || cfg.StateDir != "/s" {
		t.Fatalf("deployment settings changed: %+v", cfg)
	}
	if cfg.BinarySpec.BinaryName != "sub2api-codex-cli" || cfg.BinarySpec.AppDirName != "codex-hub" ||
		cfg.BinarySpec.StateDirEnv != "CODEX_HUB_STATE_DIR" || cfg.CLIBinEnv != "CODEX_HUB_CLI_BIN" ||
		cfg.BridgeTokenEnv != "SUB2API_CODEX_BRIDGE_TOKEN" {
		t.Fatalf("helper names = %+v %s %s", cfg.BinarySpec, cfg.CLIBinEnv, cfg.BridgeTokenEnv)
	}
	// The helper cannot see a custom CA bundle that is not passed on.
	if !slices.Equal(cfg.ExtraInheritedEnv, []string{"CODEX_CA_CERTIFICATE", "EXTRA"}) {
		t.Fatalf("inherited environment = %v", cfg.ExtraInheritedEnv)
	}
	if !slices.Equal(cfg.SecretKeyPrefixes, []string{"cxh_adm_", "cxh_ak_", "s2h_"}) {
		t.Fatalf("masked prefixes = %v", cfg.SecretKeyPrefixes)
	}

	const base, js = "https://chatgpt.com/backend-api", "application/json"
	for _, tc := range []struct {
		method, url, contentType, encoding, body string
		want                                     bool
	}{
		{"POST", base + "/codex/responses", js, "", "{}", true},
		{"post", base + "/codex/responses/?a=1", "application/json; charset=utf-8", "", "{}", true},
		{"POST", base + "/codex/responses", js, "", "", false},
		{"POST", base + "/codex/responses", js, "gzip", "{}", false},
		{"POST", base + "/codex/responses", "text/plain", "", "{}", false},
		{"GET", base + "/codex/responses", js, "", "{}", false},
		{"POST", base + "/codex/images/generations", js, "", "{}", false},
		{"POST", base + "/wham/usage", js, "", "{}", false},
		{"POST", "https://auth.openai.com/oauth/token", js, "", "{}", false},
	} {
		if got := cfg.ShouldCompressZstd(tc.method, tc.url, tc.contentType, tc.encoding, []byte(tc.body)); got != tc.want {
			t.Errorf("compress %+v = %v", tc, got)
		}
	}
}
