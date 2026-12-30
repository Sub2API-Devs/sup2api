// Command fakecli is a drop-in for `sub2api-codex-cli serve` built on bridgetest. End-to-end tests without a Rust
// toolchain pass it to codex-hub through CODEX_HUB_CLI_BIN to exercise the real process supervision.
package main

import (
	"fmt"
	"os"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/bridge/bridgetest"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/identity"
	subhubtest "github.com/Sub2API-Devs/sup2api/next/subhub/bridge/bridgetest"
)

const version = "0.180.0-fakecli"

func main() {
	fake := subhubtest.FakeCLI{TokenEnv: identity.CodexIdentity.BridgeTokenEnv, Version: version, Options: bridgetest.Options()}
	if err := fake.Run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "fakecli:", err)
		os.Exit(1)
	}
}
