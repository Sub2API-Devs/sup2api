// Package bridgetest is a Go stand-in for `sub2api-grok-cli serve`, used only by tests. grok-cli adds nothing to the
// bridge protocol of subhub/bridge/bridgetest. Differences from the Rust bridge: no TLS fingerprints, no fixed header
// order, no SSRF policy and no request compression.
package bridgetest

import (
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	subhubtest "github.com/Sub2API-Devs/sup2api/next/subhub/bridge/bridgetest"
)

// Options returns the behavior of sub2api-grok-cli on top of the shared protocol.
func Options() subhubtest.Options { return subhubtest.Options{} }

// NewClient returns a client of a new in-process bridge. Both stop with the test.
func NewClient(t subhubtest.TB) *bridge.Client {
	t.Helper()
	return subhubtest.NewClient(t, Options())
}
