// Package config adds the settings only grok-hub has to the ones every Hub shares.
package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/apikey"
	subhubconfig "github.com/Sub2API-Devs/sup2api/next/subhub/config"
)

// Config is the runtime configuration of grok-hub.
type Config struct {
	*subhubconfig.Config
	// Endpoints are the official ones unless GROK_HUB_AUTH_BASE_URL, GROK_HUB_ACCOUNTS_BASE_URL or
	// GROK_HUB_CLI_BASE_URL name others.
	Endpoints grok.Endpoints
}

// FromEnv loads and validates Config from process environment variables.
func FromEnv() (*Config, error) { return FromLookup(os.Getenv) }

// FromLookup loads and validates Config using the provided variable reader.
func FromLookup(getenv func(string) string) (*Config, error) {
	base, err := subhubconfig.FromLookup(identity.GrokIdentity, getenv)
	if err != nil {
		return nil, err
	}
	ep := grok.OfficialEndpoints()
	ep.AllowPrivate = base.AllowPrivateUpstream
	for suffix, dst := range map[string]*string{
		"AUTH_BASE_URL": &ep.Auth, "ACCOUNTS_BASE_URL": &ep.Accounts, "CLI_BASE_URL": &ep.CLIBase,
	} {
		raw := base.ExtraEnv(suffix)
		if raw == "" {
			continue
		}
		normalized, err := apikey.NormalizeBaseURL(raw)
		if err != nil {
			return nil, fmt.Errorf("config: %s %w", identity.GrokIdentity.Env(suffix), err)
		}
		*dst = strings.TrimRight(normalized, "/")
	}
	return &Config{Config: base, Endpoints: ep}, nil
}
