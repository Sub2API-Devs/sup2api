// Package bridge supervises a persistent transport helper subprocess and implements the client side of its HTTP
// and WebSocket protocol. It never reaches upstream itself: every outbound call goes through the helper.
package bridge

import (
	"log/slog"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/subhub/clibin"
)

// CompressPolicy decides whether the helper compresses a request body with zstd.
type CompressPolicy func(method, rawURL, contentType, contentEncoding string, body []byte) bool

// Config configures a supervised helper Client.
type Config struct {
	// BinarySpec names the helper and carries the embedded one.
	BinarySpec clibin.Spec
	// CLIBinEnv is the environment variable CLIBin came from, for messages.
	CLIBinEnv string
	// BridgeTokenEnv is the environment variable the helper reads its bridge token from.
	BridgeTokenEnv string
	// CLIBin is an explicit path to the helper; when empty the embedded binary is used.
	CLIBin string
	// StateDir holds the extracted embedded binary; when empty it is resolved from XDG_STATE_HOME or HOME.
	StateDir string
	// ArgsPrefix overrides the default subcommand ("serve") in unit tests.
	ArgsPrefix []string
	// ExtraInheritedEnv lists further environment variables the helper inherits. Platform specific ones, such as a
	// custom CA variable, must be listed here: only a fixed set of general variables is passed on by default.
	ExtraInheritedEnv []string
	// SecretKeyPrefixes are the token prefixes of the Hub, masked in the helper's stderr.
	SecretKeyPrefixes []string
	// AllowPrivate permits private/loopback upstream and proxy addresses.
	AllowPrivate bool
	// AllowPrivateProxy permits private/loopback proxy addresses even when AllowPrivate is false.
	AllowPrivateProxy bool
	// MaxBodyBytes bounds inbound WebSocket message frames (defaults to at least 64 MiB).
	MaxBodyBytes int64
	// ShouldCompressZstd selects the requests the helper compresses; nil compresses none. See CompressJSONPosts.
	ShouldCompressZstd CompressPolicy
	// UpstreamTransport connects to an already-running bridge listener (e.g. in wire unit tests).
	UpstreamTransport *pluginv1.UpstreamTransport
	// OnStdoutLine receives the NDJSON lines the helper prints after its ready banner.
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
