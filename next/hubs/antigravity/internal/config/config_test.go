package config_test

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/config"
)

func TestFromLookupPrimaryAndLegacyFallback(t *testing.T) {
	env := map[string]string{
		"DATABASE_URL":              "postgres://u:p@127.0.0.1:5432/db",
		"REDIS_URL":                 "redis://127.0.0.1:6379",
		"AGY_HUB_MASTER_KEY":        "legacy-master-secret-key-1234",
		"AGY_HUB_LISTEN":            ":19920",
		"AGY_HUB_CLI_BIN":           "/opt/bin/agy-legacy",
		"ANTIGRAVITY_HUB_CLI_BIN":   "/usr/local/bin/agy-primary",
		"AGY_HUB_OAUTH_TOKEN_URL":   "http://127.0.0.1:9000/token",
		"AGY_HUB_UPSTREAM_BASE_URL": "http://127.0.0.1:9001",
	}
	cfg, err := config.FromLookup(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("FromLookup failed: %v", err)
	}
	if cfg.MasterKey != "legacy-master-secret-key-1234" {
		t.Fatalf("MasterKey = %q, want legacy fallback", cfg.MasterKey)
	}
	if cfg.ListenAddr != ":19920" {
		t.Fatalf("ListenAddr = %q, want :19920", cfg.ListenAddr)
	}
	if cfg.CLIBin != "/usr/local/bin/agy-primary" {
		t.Fatalf("CLIBin = %q, want ANTIGRAVITY_HUB_* primary precedence", cfg.CLIBin)
	}
	if cfg.OAuthTokenURL != "http://127.0.0.1:9000/token" {
		t.Fatalf("OAuthTokenURL = %q", cfg.OAuthTokenURL)
	}
	if cfg.UpstreamBaseURL != "http://127.0.0.1:9001" {
		t.Fatalf("UpstreamBaseURL = %q", cfg.UpstreamBaseURL)
	}
	if cfg.DBSchema != "antigravity_hub" {
		t.Fatalf("DBSchema = %q, want antigravity_hub", cfg.DBSchema)
	}
}
