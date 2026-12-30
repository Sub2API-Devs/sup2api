package bridge

import (
	"os"

	"github.com/Sub2API-Devs/sup2api/next/subhub/clibin"
)

// codexConfig fills in what the deployed Codex Hub passes, so these tests cover its exact names.
func codexConfig(cfg Config) Config {
	cfg.BinarySpec = clibin.Spec{BinaryName: "sub2api-codex-cli", AppDirName: "codex-hub", StateDirEnv: "CODEX_HUB_STATE_DIR"}
	cfg.CLIBinEnv = "CODEX_HUB_CLI_BIN"
	cfg.BridgeTokenEnv = codexTokenEnv
	cfg.SecretKeyPrefixes = []string{"cxh_adm_", "cxh_ak_", "s2h_"}
	cfg.ShouldCompressZstd = CompressJSONPosts("/backend-api/codex/responses")
	return cfg
}

const codexTokenEnv = "SUB2API_CODEX_BRIDGE_TOKEN"

// helperMode reports whether the test binary was started as the fake helper of TestHelperFakeCLIServe.
func helperMode() bool { return os.Getenv("GO_WANT_FAKE_CODEX_CLI") == "1" }
