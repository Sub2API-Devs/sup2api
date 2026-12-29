// Package bridge supervises a persistent sub2api-codex-cli (0.180.0) helper
// subprocess and implements its HTTP and WebSocket transport client protocol.
// It never reaches upstream itself: every outbound call goes through the helper.
package bridge

import (
	"log/slog"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const (
	// DefaultBinaryName is the executable base name of the bundled Rust CLI bridge.
	DefaultBinaryName = "sub2api-codex-cli"
	// BridgeTokenEnv is the environment variable read by sub2api-codex-cli serve.
	BridgeTokenEnv = "SUB2API_CODEX_BRIDGE_TOKEN"
)

// Config configures a supervised sub2api-codex-cli Client.
type Config struct {
	// CLIBin is an explicit path to sub2api-codex-cli; when empty the embedded binary is used.
	CLIBin string
	// StateDir holds the extracted embedded binary; when empty it is resolved from XDG_STATE_HOME or HOME.
	StateDir string
	// ArgsPrefix overrides the default subcommand ("serve") in unit tests.
	ArgsPrefix []string
	// ExtraInheritedEnv lists additional environment variable names to pass to sub2api-codex-cli.
	ExtraInheritedEnv []string
	// AllowPrivate permits private/loopback upstream and proxy addresses.
	AllowPrivate bool
	// AllowPrivateProxy permits private/loopback proxy addresses even when AllowPrivate is false.
	AllowPrivateProxy bool
	// MaxBodyBytes bounds inbound WebSocket message frames (defaults to at least 64 MiB).
	MaxBodyBytes int64
	// UpstreamTransport connects to an already-running bridge listener (e.g. in wire unit tests).
	UpstreamTransport *pluginv1.UpstreamTransport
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

// HealthStatus reports subprocess health.
type HealthStatus struct {
	Healthy bool   `json:"healthy"`
	Version string `json:"version,omitempty"`
	Message string `json:"message,omitempty"`
}
