// Package bridge configures the shared transport bridge for sub2api-grok-cli. Nothing in grok-hub reaches xAI
// except through it.
package bridge

import (
	"context"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/clibin"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	subhubbridge "github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
)

// customCAEnv names the extra root certificates of the official client; the helper reads it itself.
const customCAEnv = "GROK_EXTRA_CA_BUNDLE"

// compressMinBytes is where the official client starts to compress. The helper checks the size and the host again:
// only cli-chat-proxy.grok.com accepts compressed bodies.
const compressMinBytes = 64 << 10

func compressLargeJSONPosts(method, _, contentType, contentEncoding string, body []byte) bool {
	media, _, _ := strings.Cut(contentType, ";")
	return len(body) >= compressMinBytes && contentEncoding == "" &&
		strings.EqualFold(strings.TrimSpace(method), http.MethodPost) &&
		strings.EqualFold(strings.TrimSpace(media), "application/json")
}

// Configure fills in everything sub2api-grok-cli needs and leaves the deployment settings of cfg alone.
func Configure(cfg subhubbridge.Config) subhubbridge.Config {
	id := identity.GrokIdentity
	cfg.BinarySpec = clibin.Spec()
	cfg.CLIBinEnv = id.Env("CLI_BIN")
	cfg.BridgeTokenEnv = id.BridgeTokenEnv
	cfg.ExtraInheritedEnv = append([]string{customCAEnv}, cfg.ExtraInheritedEnv...)
	cfg.SecretKeyPrefixes = id.SecretPrefixes()
	cfg.ShouldCompressZstd = compressLargeJSONPosts
	return cfg
}

// Start starts sub2api-grok-cli with the deployment settings of cfg.
func Start(ctx context.Context, cfg subhubbridge.Config) (*subhubbridge.Client, error) {
	return subhubbridge.Start(ctx, Configure(cfg))
}
