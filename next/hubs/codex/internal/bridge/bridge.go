// Package bridge configures the shared transport bridge for sub2api-codex-cli. Nothing in codex-hub reaches OpenAI
// except through it.
package bridge

import (
	"context"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/clibin"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/identity"
	subhubbridge "github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
)

// customCAEnv names the extra root certificates of the official client; the helper reads it itself.
const customCAEnv = "CODEX_CA_CERTIFICATE"

// Configure fills in everything sub2api-codex-cli needs and leaves the deployment settings of cfg alone.
func Configure(cfg subhubbridge.Config) subhubbridge.Config {
	id := identity.CodexIdentity
	cfg.BinarySpec = clibin.Spec()
	cfg.CLIBinEnv = id.Env("CLI_BIN")
	cfg.BridgeTokenEnv = id.BridgeTokenEnv
	cfg.ExtraInheritedEnv = append([]string{customCAEnv}, cfg.ExtraInheritedEnv...)
	cfg.SecretKeyPrefixes = id.SecretPrefixes()
	// Like the official client: images, wham and OAuth calls are never compressed.
	cfg.ShouldCompressZstd = subhubbridge.CompressJSONPosts("/backend-api/codex/responses")
	return cfg
}

// Start starts sub2api-codex-cli with the deployment settings of cfg.
func Start(ctx context.Context, cfg subhubbridge.Config) (*subhubbridge.Client, error) {
	return subhubbridge.Start(ctx, Configure(cfg))
}
