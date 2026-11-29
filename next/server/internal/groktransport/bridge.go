// Package groktransport bridges Grok Build outbound HTTP traffic through the
// official-aligned Rust transport binary (`sub2api-grok-cli`), matching
// `xai-org/grok-build` rustls 0.23 TLS fingerprints, HTTP/2 keepalive settings,
// zstd request compression toward cli-chat-proxy.grok.com, and per-account
// connection and cookie isolation.
package groktransport

import (
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/clitransport"
)

const (
	// PluginKey is the built-in Grok Build plugin key handled by this transport.
	PluginKey = "grok_build"
	// EnvBinaryPath overrides automatic lookup of the sub2api-grok-cli binary.
	EnvBinaryPath = "SUB2API_GROK_CLI"

	binaryName     = "sub2api-grok-cli"
	cargoDir       = "grok-cli"
	bridgeTokenEnv = "SUB2API_GROK_BRIDGE_TOKEN"
	zstdMinBytes   = 64 * 1024
	zstdMaxWindow  = 2 << 20
)

// Options configures a Grok transport bridge manager.
type Options struct {
	BinaryPath           string
	AllowPrivateUpstream bool
	Logger               *slog.Logger
}

// Manager supervises `sub2api-grok-cli serve` through clitransport.Manager.
type Manager struct {
	*clitransport.Manager
}

// New constructs a lazy Grok transport manager. No child process is started
// until a grok-build HTTP call is actually made.
func New(opts Options) *Manager {
	return &Manager{
		Manager: clitransport.New(clitransport.Config{
			PluginKey:            PluginKey,
			Label:                "grok",
			BinaryName:           binaryName,
			CargoDir:             cargoDir,
			EnvBinaryPath:        EnvBinaryPath,
			ReadBinaryEnv:        func() string { return os.Getenv("SUB2API_GROK_CLI") },
			BridgeTokenEnv:       bridgeTokenEnv,
			ExtraInheritedEnv:    []string{"GROK_EXTRA_CA_BUNDLE"},
			BinaryPath:           opts.BinaryPath,
			AllowPrivateUpstream: opts.AllowPrivateUpstream,
			EnableWebSocket:      false,
			ShouldCompressZstd:   shouldCompressZstd,
			ZstdWindowSize:       zstdMaxWindow,
			Logger:               opts.Logger,
		}),
	}
}

// ResolveBinary locates the `sub2api-grok-cli` executable.
func ResolveBinary(explicit string) (string, error) {
	return clitransport.ResolveBinary("grok", binaryName, cargoDir, EnvBinaryPath, os.Getenv("SUB2API_GROK_CLI"), explicit)
}

func shouldCompressZstd(req *http.Request, body []byte) bool {
	if req == nil || req.Method != http.MethodPost || len(body) < zstdMinBytes {
		return false
	}
	if req.Header.Get("Content-Encoding") != "" {
		return false
	}
	if !strings.Contains(strings.ToLower(req.Header.Get("Content-Type")), "application/json") {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(req.URL.Hostname()))
	return host == "cli-chat-proxy.grok.com"
}
