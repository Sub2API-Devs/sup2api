// Package codextransport bridges Codex outbound HTTP and WebSocket traffic
// through the official-aligned Rust transport binary (`sub2api-codex-cli`),
// matching `codex-rs` TLS fingerprints (OS native-tls HTTP/1.1 by default with
// per-origin rustls HTTP/2 fallback, and pure rustls HTTP/1.1 for WebSocket),
// zstd request compression, Cloudflare cookie affinity, and WebSocket framing.
package codextransport

import (
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/clitransport"
)

const (
	// PluginKey is the built-in Codex plugin key handled by this transport.
	PluginKey = "codex"
	// EnvBinaryPath overrides automatic lookup of the sub2api-codex-cli binary.
	EnvBinaryPath = "SUB2API_CODEX_CLI"

	binaryName     = "sub2api-codex-cli"
	cargoDir       = "codex-cli"
	bridgeTokenEnv = "SUB2API_CODEX_BRIDGE_TOKEN"
)

// Options configures a Codex transport bridge manager.
type Options struct {
	// BinaryPath optionally pins the path to sub2api-codex-cli; empty uses
	// SUB2API_CODEX_CLI or standard binary discovery.
	BinaryPath string
	// AllowPrivateUpstream forwards SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM to
	// the Rust transport's SSRF check.
	AllowPrivateUpstream bool
	Logger               *slog.Logger
}

// Manager supervises `sub2api-codex-cli serve` through clitransport.Manager.
type Manager struct {
	*clitransport.Manager
}

// New constructs a lazy Codex transport manager. No child process is started
// until a Codex HTTP or WebSocket call is actually made.
func New(opts Options) *Manager {
	return &Manager{
		Manager: clitransport.New(clitransport.Config{
			PluginKey:            PluginKey,
			Label:                "codex",
			BinaryName:           binaryName,
			CargoDir:             cargoDir,
			EnvBinaryPath:        EnvBinaryPath,
			ReadBinaryEnv:        func() string { return os.Getenv("SUB2API_CODEX_CLI") },
			BridgeTokenEnv:       bridgeTokenEnv,
			ExtraInheritedEnv:    []string{"CODEX_CA_CERTIFICATE"},
			BinaryPath:           opts.BinaryPath,
			AllowPrivateUpstream: opts.AllowPrivateUpstream,
			EnableWebSocket:      true,
			ShouldCompressZstd:   shouldCompressZstd,
			Logger:               opts.Logger,
		}),
	}
}

// ResolveBinary locates the `sub2api-codex-cli` executable.
func ResolveBinary(explicit string) (string, error) {
	return clitransport.ResolveBinary("codex", binaryName, cargoDir, EnvBinaryPath, os.Getenv("SUB2API_CODEX_CLI"), explicit)
}

func shouldCompressZstd(req *http.Request, body []byte) bool {
	if req == nil || len(body) == 0 || req.Method != http.MethodPost {
		return false
	}
	if req.Header.Get("Content-Encoding") != "" {
		return false
	}
	return strings.HasSuffix(req.URL.Path, "/backend-api/codex/responses")
}
