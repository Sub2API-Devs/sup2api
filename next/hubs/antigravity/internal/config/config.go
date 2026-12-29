// Package config loads antigravity-hub configuration from ANTIGRAVITY_HUB_* with automatic fallback to the deprecated AGY_HUB_*.
package config

import (
	"os"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	subhubconfig "github.com/Sub2API-Devs/sup2api/next/subhub/config"
)

// Deprecated compatibility alias; scheduled for removal in 0.4.0 of antigravity-hub.
const legacyEnvPrefix = "AGY_HUB_"

// Config holds the runtime configuration of antigravity-hub.
type Config struct {
	*subhubconfig.Config
	OAuthAuthorizeURL string // ANTIGRAVITY_HUB_OAUTH_AUTHORIZE_URL; empty uses Google OAuth v2 auth endpoint
	OAuthTokenURL     string // ANTIGRAVITY_HUB_OAUTH_TOKEN_URL; empty uses Google OAuth token endpoint
	OAuthUserInfoURL  string // ANTIGRAVITY_HUB_OAUTH_USERINFO_URL; empty uses Google userinfo endpoint
	UpstreamBaseURL   string // ANTIGRAVITY_HUB_UPSTREAM_BASE_URL; only the default of the setting upstream_base_url
}

// FromEnv loads and validates Config from process environment variables.
func FromEnv() (*Config, error) { return FromLookup(os.Getenv) }

// FromLookup loads and validates Config using getenv, falling back from ANTIGRAVITY_HUB_<X> to AGY_HUB_<X>.
func FromLookup(getenv func(string) string) (*Config, error) {
	wrapped := wrapFallbackLookup(getenv)
	base, err := subhubconfig.FromLookup(identity.Identity, wrapped)
	if err != nil {
		return nil, err
	}
	return &Config{
		Config:            base,
		OAuthAuthorizeURL: base.ExtraEnv("OAUTH_AUTHORIZE_URL"),
		OAuthTokenURL:     base.ExtraEnv("OAUTH_TOKEN_URL"),
		OAuthUserInfoURL:  base.ExtraEnv("OAUTH_USERINFO_URL"),
		UpstreamBaseURL:   base.ExtraEnv("UPSTREAM_BASE_URL"),
	}, nil
}

func wrapFallbackLookup(getenv func(string) string) func(string) string {
	if getenv == nil {
		return nil
	}
	return func(key string) string {
		val := getenv(key)
		if strings.TrimSpace(val) != "" {
			return val
		}
		if suffix, ok := strings.CutPrefix(key, identity.Identity.EnvPrefix); ok {
			return getenv(legacyEnvPrefix + suffix)
		}
		return val
	}
}
