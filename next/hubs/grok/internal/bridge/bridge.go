// Package bridge configures the shared transport bridge for sub2api-grok-cli. Nothing in grok-hub reaches xAI
// except through it.
package bridge

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/clibin"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	subhubbridge "github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
)

// customCAEnv names the extra root certificates of the official client; the helper reads it itself.
const customCAEnv = "GROK_EXTRA_CA_BUNDLE"

// compressMinBytes is where the official client starts to compress. The helper checks the size and the host again:
// only cli-chat-proxy.grok.com accepts compressed bodies.
const compressMinBytes = 64 << 10

// Compression decides which requests sub2api-grok-cli compresses. The zero value does what the official client does.
type Compression struct{ off atomic.Bool }

// Enable turns the compression on or off for the requests from now on.
func (c *Compression) Enable(on bool) { c.off.Store(!on) }

func (c *Compression) wanted(method, rawURL, contentType, contentEncoding string, body []byte) bool {
	media, _, _ := strings.Cut(contentType, ";")
	return !c.off.Load() && isSampling(rawURL) && len(body) >= compressMinBytes && contentEncoding == "" &&
		strings.EqualFold(strings.TrimSpace(method), http.MethodPost) &&
		strings.EqualFold(strings.TrimSpace(media), "application/json")
}

// isSampling reports whether rawURL is a model call. xAI's backend refuses other compressed bodies: they name no model
// in a header.
func isSampling(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	path := strings.TrimRight(u.Path, "/")
	return strings.HasSuffix(path, "/responses") || strings.HasSuffix(path, "/chat/completions")
}

// Configure fills in everything sub2api-grok-cli needs and leaves the deployment settings of cfg alone.
func Configure(cfg subhubbridge.Config, compression *Compression) subhubbridge.Config {
	id := identity.GrokIdentity
	cfg.BinarySpec = clibin.Spec()
	cfg.CLIBinEnv = id.Env("CLI_BIN")
	cfg.BridgeTokenEnv = id.BridgeTokenEnv
	cfg.ExtraInheritedEnv = append([]string{customCAEnv}, cfg.ExtraInheritedEnv...)
	cfg.SecretKeyPrefixes = id.SecretPrefixes()
	cfg.ShouldCompressZstd = compression.wanted
	return cfg
}

// Start starts sub2api-grok-cli with the deployment settings of cfg.
func Start(ctx context.Context, cfg subhubbridge.Config, compression *Compression) (*subhubbridge.Client, error) {
	return subhubbridge.Start(ctx, Configure(cfg, compression))
}
