// Package hubcore holds the platform-neutral contracts of a standalone Hub service: its identity, the standard
// HTTP error contract, the Provider interfaces a platform implements, and the token refresh coordinator.
package hubcore

import (
	"fmt"
	"strings"
)

const (
	// DefaultSessionPrefix is the console session token prefix shared by every Hub.
	DefaultSessionPrefix = "s2h_"
	// DefaultRedisDB is the Valkey database used when HubIdentity.DefaultRedisDB is zero.
	DefaultRedisDB = 1
)

// HubIdentity names everything that differs between two Hub services: environment variables, storage namespaces,
// token prefixes and protocol headers. Values are persisted (ciphertext AAD, Valkey keys, issued keys) or spoken
// on the wire, so they must never change for a deployed Hub.
type HubIdentity struct {
	Key              string // platform key, e.g. "acme"
	ServiceName      string // process and state directory name, e.g. "acme-hub"
	DisplayName      string // e.g. "Acme Hub"
	EnvPrefix        string // e.g. "ACME_HUB_"
	DefaultAddr      string // e.g. ":18900"
	DefaultSchema    string // PostgreSQL schema, e.g. "acme_hub"
	MigrateLock      string // advisory lock name, hashed with hashtext()
	AADNamespace     string // first segment of every ciphertext AAD
	AccountTable     string // accounts table name, also part of the AAD
	DefaultRedisDB   int    // zero means DefaultRedisDB
	RedisPrefix      string // e.g. "achub:"
	LeaseKey         string // Valkey key of the single-instance lease
	AdminKeyPrefix   string // e.g. "ach_adm_"
	AccountKeyPrefix string // e.g. "ach_ak_"
	SessionPrefix    string // empty means DefaultSessionPrefix
	HeaderPrefix     string // e.g. "X-Acme-Hub-"
	GatewaySigV1Tag  string // legacy signature tag; empty for a Hub that never accepted v1
	GatewaySigV2Tag  string // e.g. "acme-hub-gw-v2"
	CLIBinaryName    string // supervised helper binary; empty when the Hub has none
	BridgeTokenEnv   string // environment variable carrying the helper's token
}

// Validate reports the first required field that is missing.
func (id HubIdentity) Validate() error {
	for _, f := range []struct{ name, value string }{
		{"Key", id.Key},
		{"ServiceName", id.ServiceName},
		{"EnvPrefix", id.EnvPrefix},
		{"DefaultAddr", id.DefaultAddr},
		{"DefaultSchema", id.DefaultSchema},
		{"MigrateLock", id.MigrateLock},
		{"AADNamespace", id.AADNamespace},
		{"AccountTable", id.AccountTable},
		{"RedisPrefix", id.RedisPrefix},
		{"LeaseKey", id.LeaseKey},
		{"AdminKeyPrefix", id.AdminKeyPrefix},
		{"AccountKeyPrefix", id.AccountKeyPrefix},
		{"HeaderPrefix", id.HeaderPrefix},
		{"GatewaySigV2Tag", id.GatewaySigV2Tag},
	} {
		if strings.TrimSpace(f.value) == "" {
			return fmt.Errorf("hubcore: HubIdentity.%s is required", f.name)
		}
	}
	return nil
}

// Env returns the full environment variable name for suffix, e.g. Env("LISTEN") = "ACME_HUB_LISTEN".
func (id HubIdentity) Env(suffix string) string { return id.EnvPrefix + suffix }

// RedisDB returns the default Valkey database.
func (id HubIdentity) RedisDB() int {
	if id.DefaultRedisDB == 0 {
		return DefaultRedisDB
	}
	return id.DefaultRedisDB
}

// SessionTokenPrefix returns the console session token prefix.
func (id HubIdentity) SessionTokenPrefix() string {
	if id.SessionPrefix == "" {
		return DefaultSessionPrefix
	}
	return id.SessionPrefix
}

// SecretPrefixes lists the prefixes of every token this Hub issues, for log redaction.
func (id HubIdentity) SecretPrefixes() []string {
	return []string{id.AdminKeyPrefix, id.AccountKeyPrefix, id.SessionTokenPrefix()}
}

// Header returns the full protocol header name for suffix.
func (id HubIdentity) Header(suffix string) string { return id.HeaderPrefix + suffix }

// HeaderGatewaySig names the gateway signature header (v2 first, then v1 when the Hub still accepts it).
func (id HubIdentity) HeaderGatewaySig() string { return id.Header("Gateway-Sig") }

// HeaderGatewaySigV2 names the header whose presence forces v2 verification.
func (id HubIdentity) HeaderGatewaySigV2() string { return id.Header("Gateway-Sig-V2") }

// HeaderVerifyKeyHash names the header proving which account key a management call is about.
func (id HubIdentity) HeaderVerifyKeyHash() string { return id.Header("Verify-Key-Hash") }

// HeaderRequestID names the caller's request ID header.
func (id HubIdentity) HeaderRequestID() string { return id.Header("Request-Id") }

// HeaderClientProtocol names the header carrying the protocol the downstream client spoke.
func (id HubIdentity) HeaderClientProtocol() string { return id.Header("Client-Protocol") }

// HeaderSessionFingerprint names the short form of the session fingerprint header. The Hub reads it first; the plugins
// do not send it.
func (id HubIdentity) HeaderSessionFingerprint() string { return id.Header("Session-FP") }

// HeaderSessionFingerprintLong names the session fingerprint header the plugins send (subhub-client), read when the
// short one is absent or empty.
func (id HubIdentity) HeaderSessionFingerprintLong() string { return id.Header("Session-Fingerprint") }

// HeaderUpstreamModel names the header carrying the model sent upstream.
func (id HubIdentity) HeaderUpstreamModel() string { return id.Header("Upstream-Model") }

// HeaderEndpoint names the header carrying the downstream endpoint.
func (id HubIdentity) HeaderEndpoint() string { return id.Header("Endpoint") }

// HeaderAPIKeyID names the header carrying the caller's API key ID.
func (id HubIdentity) HeaderAPIKeyID() string { return id.Header("Api-Key-Id") }

// HeaderUserID names the header carrying the caller's user ID.
func (id HubIdentity) HeaderUserID() string { return id.Header("User-Id") }

// HeaderIsProbe names the header marking a liveness probe.
func (id HubIdentity) HeaderIsProbe() string { return id.Header("Is-Probe") }

// HeaderAccountID names the header carrying the target account ID.
func (id HubIdentity) HeaderAccountID() string { return id.Header("Account-Id") }
