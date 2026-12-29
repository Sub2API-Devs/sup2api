// Package config adds the settings only codex-hub has to the ones every Hub shares.
package config

import (
	"os"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/identity"
	subhubconfig "github.com/Sub2API-Devs/sup2api/next/subhub/config"
)

// Config is the runtime configuration of codex-hub.
type Config struct {
	*subhubconfig.Config
	AuthBaseURL    string // CODEX_HUB_AUTH_BASE_URL; empty means the official OpenAI authorization server
	ChatGPTBaseURL string // CODEX_HUB_CHATGPT_BASE_URL; empty means the official ChatGPT backend
}

// FromEnv loads and validates Config from process environment variables.
func FromEnv() (*Config, error) { return FromLookup(os.Getenv) }

// FromLookup loads and validates Config using the provided variable reader.
func FromLookup(getenv func(string) string) (*Config, error) {
	base, err := subhubconfig.FromLookup(identity.CodexIdentity, getenv)
	if err != nil {
		return nil, err
	}
	return &Config{
		Config:         base,
		AuthBaseURL:    base.ExtraEnv("AUTH_BASE_URL"),
		ChatGPTBaseURL: base.ExtraEnv("CHATGPT_BASE_URL"),
	}, nil
}
