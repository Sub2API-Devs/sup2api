// Command fakecli is a drop-in for `sub2api-grok-cli serve` built on bridgetest. End-to-end tests without a Rust
// toolchain pass it to grok-hub through GROK_HUB_CLI_BIN to exercise the real process supervision.
package main

import (
	"fmt"
	"os"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/bridge/bridgetest"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	subhubtest "github.com/Sub2API-Devs/sup2api/next/subhub/bridge/bridgetest"
)

const version = "1.0.45-fakecli"

func main() {
	fake := subhubtest.FakeCLI{TokenEnv: identity.GrokIdentity.BridgeTokenEnv, Version: version, Options: bridgetest.Options()}
	if err := fake.Run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "fakecli:", err)
		os.Exit(1)
	}
}
