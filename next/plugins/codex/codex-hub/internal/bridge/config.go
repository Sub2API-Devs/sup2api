// Package bridge supervises a persistent sub2api-codex-cli (0.180.0) helper
// subprocess (or clean DirectHTTPClient fallback in unit/integration tests)
// and implements the HTTP and WebSocket transport client protocol.
package bridge

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// Mode identifies the active outbound transport implementation.
type Mode string

const (
	// ModeCLI routes outbound HTTP/WS traffic through supervised sub2api-codex-cli.
	ModeCLI Mode = "cli"
	// ModeDirect routes outbound HTTP/WS traffic through in-process Go net/http (fallback/test mode).
	ModeDirect Mode = "direct"

	// DefaultBinaryName is the executable base name of the bundled Rust CLI bridge.
	DefaultBinaryName = "sub2api-codex-cli"
	// BridgeTokenEnv is the environment variable read by sub2api-codex-cli serve.
	BridgeTokenEnv = "SUB2API_CODEX_BRIDGE_TOKEN"
	// CLIBinEnv is an optional environment override for the sub2api-codex-cli path.
	CLIBinEnv = "SUB2API_CODEX_CLI"
)

// ErrBinaryNotFound indicates sub2api-codex-cli could not be resolved and fallback is disabled.
var ErrBinaryNotFound = errors.New("bridge: sub2api-codex-cli binary not found")

// Config configures a supervised sub2api-codex-cli Client or DirectHTTPClient fallback.
type Config struct {
	// CLIBin is an explicit path to sub2api-codex-cli.
	CLIBin string
	// SearchRoot overrides the base directory for relative binary discovery in tests.
	SearchRoot string
	// ArgsPrefix overrides the default subcommand ("serve") in unit tests.
	ArgsPrefix []string
	// ExtraInheritedEnv lists additional environment variable names to pass to sub2api-codex-cli.
	ExtraInheritedEnv []string
	// AllowDirectFallback enables DirectHTTPClient when sub2api-codex-cli is absent.
	AllowDirectFallback bool
	// ForceDirect skips spawning sub2api-codex-cli and uses DirectHTTPClient directly.
	ForceDirect bool
	// AllowPrivate permits private/loopback upstream and proxy addresses.
	AllowPrivate bool
	// AllowPrivateProxy permits private/loopback proxy addresses even when AllowPrivate is false.
	AllowPrivateProxy bool
	// MaxBodyBytes bounds inbound WebSocket message frames (defaults to at least 64 MiB).
	MaxBodyBytes int64
	// UpstreamTransport connects to an already-running bridge listener (e.g. in wire unit tests).
	UpstreamTransport *pluginv1.UpstreamTransport
	// DirectTransport overrides the base RoundTripper in DirectHTTPClient mode (optional).
	DirectTransport http.RoundTripper
	// OnStdoutLine receives NDJSON wire_tap stdout lines from sub2api-codex-cli.
	OnStdoutLine func([]byte)
	// Logger receives helper lifecycle and stderr logs.
	Logger *slog.Logger
}

// CallSpec describes one outbound HTTP request dispatched via Client.DoHTTP.
type CallSpec struct {
	AccountID       int64
	ProxyURL        string
	CookieScope     string
	Ephemeral       bool
	FollowRedirects bool
	Method          string
	URL             string
	Headers         map[string]string
	HeaderPairs     [][2]string
	Body            []byte
	DecodeBody      *bool
}

// WSSpec describes one outbound WebSocket handshake dispatched via Client.DialWSConn.
type WSSpec struct {
	AccountID   int64
	ProxyURL    string
	CookieScope string
	Ephemeral   bool
	URL         string
	Headers     map[string]string
	HeaderPairs [][2]string
}

// HealthStatus reports current transport mode and subprocess health.
type HealthStatus struct {
	Healthy bool   `json:"healthy"`
	Mode    Mode   `json:"mode"`
	Version string `json:"version,omitempty"`
	Message string `json:"message,omitempty"`
}

// ResolveBinary discovers sub2api-codex-cli in priority order:
//  1. Explicit cliBin (or SUB2API_CODEX_CLI env when cliBin is empty) — fails fast if missing
//  2. ./bin/sub2api-codex-cli[.exe]
//  3. ../runtimes/{GOOS}-{GOARCH}/sub2api-codex-cli[.exe]
//  4. System PATH
func ResolveBinary(cliBin, searchRoot string) (string, error) {
	binName := platformBinaryName(DefaultBinaryName)
	explicit := strings.TrimSpace(cliBin)
	if explicit == "" {
		explicit = strings.TrimSpace(os.Getenv(CLIBinEnv))
	}
	if explicit != "" {
		if !isRegularFile(explicit) {
			return "", fmt.Errorf("%w: explicit path %q does not exist", ErrBinaryNotFound, explicit)
		}
		return explicit, nil
	}

	roots := candidateRoots(searchRoot)
	platDir := runtime.GOOS + "-" + runtime.GOARCH
	for _, root := range roots {
		cand := filepath.Join(root, "bin", binName)
		if isRegularFile(cand) {
			return cand, nil
		}
	}
	for _, root := range roots {
		if cand := findInRuntimes(root, platDir, binName); cand != "" {
			return cand, nil
		}
	}
	if found, err := exec.LookPath(binName); err == nil && found != "" {
		return found, nil
	}
	return "", fmt.Errorf("%w: %q not found in ./bin, ../runtimes/%s, or PATH", ErrBinaryNotFound, binName, platDir)
}

func platformBinaryName(base string) string {
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(base), ".exe") {
		return base + ".exe"
	}
	return base
}

func candidateRoots(searchRoot string) []string {
	var roots []string
	addRoot := func(dir string) {
		clean := strings.TrimSpace(dir)
		if clean == "" {
			return
		}
		for _, existing := range roots {
			if existing == clean {
				return
			}
		}
		roots = append(roots, clean)
	}
	addRoot(searchRoot)
	if wd, err := os.Getwd(); err == nil {
		addRoot(wd)
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		addRoot(filepath.Dir(exe))
	}
	return roots
}

func findInRuntimes(root, platDir, binName string) string {
	parentCand := filepath.Join(root, "..", "runtimes", platDir, binName)
	if isRegularFile(parentCand) {
		return parentCand
	}
	localCand := filepath.Join(root, "runtimes", platDir, binName)
	if isRegularFile(localCand) {
		return localCand
	}
	return ""
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
