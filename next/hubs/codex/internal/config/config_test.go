package config_test

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/config"
)

func TestFromLookupDefaultsAndOverrides(t *testing.T) {
	t.Parallel()

	base := map[string]string{
		"DATABASE_URL":         "postgres://localhost:5432/testdb?sslmode=disable",
		"REDIS_URL":            "rediss://localhost:6379/0",
		"CODEX_HUB_MASTER_KEY": "test-master-secret-at-least-16-chars",
	}
	cfg, err := config.FromLookup(func(k string) string { return base[k] })
	if err != nil {
		t.Fatalf("FromLookup defaults failed: %v", err)
	}
	if cfg.ListenAddr != ":18900" {
		t.Fatalf("ListenAddr = %q, want :18900", cfg.ListenAddr)
	}
	if cfg.DBSchema != "codex_hub" {
		t.Fatalf("DBSchema = %q, want codex_hub", cfg.DBSchema)
	}
	if cfg.PGMaxConns != 15 {
		t.Fatalf("PGMaxConns = %d, want 15", cfg.PGMaxConns)
	}
	if cfg.RedisDB != 1 {
		t.Fatalf("RedisDB = %d, want 1", cfg.RedisDB)
	}
	if cfg.RedisPrefix != "cxhub:" {
		t.Fatalf("RedisPrefix = %q, want cxhub:", cfg.RedisPrefix)
	}
	if cfg.AdminUsername != "admin" {
		t.Fatalf("AdminUsername = %q, want admin", cfg.AdminUsername)
	}
	if cfg.AllowPrivateUpstream {
		t.Fatal("AllowPrivateUpstream = true, want false")
	}
	if cfg.MaxBodyMB != 256 {
		t.Fatalf("MaxBodyMB = %d, want 256", cfg.MaxBodyMB)
	}
	if cfg.IgnoreSingletonLease {
		t.Fatal("IgnoreSingletonLease = true, want false")
	}
	if cfg.AllowPrivateProxy {
		t.Fatal("AllowPrivateProxy = true, want false")
	}
	if len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[0] != "127.0.0.1" || cfg.TrustedProxies[1] != "::1" {
		t.Fatalf("default TrustedProxies = %v, want [127.0.0.1 ::1]", cfg.TrustedProxies)
	}

	custom := map[string]string{
		"CODEX_HUB_LISTEN":                  "127.0.0.1:19900",
		"DATABASE_URL":                      "postgres://localhost:5432/testdb",
		"CODEX_HUB_SCHEMA":                  "_hub_v2",
		"CODEX_HUB_PG_MAX_CONNS":            "32",
		"REDIS_URL":                         "redis://localhost:6379",
		"CODEX_HUB_REDIS_DB":                "3",
		"CODEX_HUB_REDIS_PREFIX":            "custom:",
		"CODEX_HUB_MASTER_KEY":              "another-test-master-secret-1234",
		"CODEX_HUB_ADMIN_USERNAME":          "root",
		"CODEX_HUB_ADMIN_PASSWORD":          "synthetic-test-pass",
		"CODEX_HUB_BOOTSTRAP_ADMIN_API_KEY": "cxh_adm_00112233445566778899aabbccddeeff0011223344556677",
		"CODEX_HUB_CLI_BIN":                 "/usr/local/bin/sub2api-codex-cli",
		"CODEX_HUB_ALLOW_PRIVATE":           "true",
		"CODEX_HUB_STATE_DIR":               " /var/lib/codex-hub ",
		"CODEX_HUB_LOG_LEVEL":               "DEBUG",
		"CODEX_HUB_AUTH_BASE_URL":           "https://auth-override.example.com",
		"CODEX_HUB_CHATGPT_BASE_URL":        "https://chatgpt-override.example.com",
		"CODEX_HUB_MAX_BODY_MB":             "512",
		"CODEX_HUB_IGNORE_SINGLETON_LEASE":  "true",
		"CODEX_HUB_ALLOW_PRIVATE_PROXY":     "true",
		"CODEX_HUB_TRUSTED_PROXIES":         "10.0.0.0/8, 172.16.0.1",
	}
	cfg2, err := config.FromLookup(func(k string) string { return custom[k] })
	if err != nil {
		t.Fatalf("FromLookup custom failed: %v", err)
	}
	if cfg2.ListenAddr != "127.0.0.1:19900" || cfg2.DBSchema != "_hub_v2" || cfg2.PGMaxConns != 32 ||
		cfg2.RedisDB != 3 || cfg2.RedisPrefix != "custom:" || cfg2.AdminUsername != "root" ||
		cfg2.AdminPassword != "synthetic-test-pass" || !cfg2.AllowPrivateUpstream ||
		!cfg2.AllowPrivateProxy || len(cfg2.TrustedProxies) != 2 || cfg2.TrustedProxies[0] != "10.0.0.0/8" ||
		cfg2.StateDir != "/var/lib/codex-hub" || cfg2.LogLevel != "debug" ||
		cfg2.AuthBaseURL != "https://auth-override.example.com" ||
		cfg2.ChatGPTBaseURL != "https://chatgpt-override.example.com" ||
		cfg2.CLIBin != "/usr/local/bin/sub2api-codex-cli" ||
		cfg2.MaxBodyMB != 512 || !cfg2.IgnoreSingletonLease {
		t.Fatalf("unexpected custom config: %+v", cfg2)
	}
}

func TestFromLookupRejectsAnIncompleteEnvironment(t *testing.T) {
	t.Parallel()
	if _, err := config.FromLookup(func(string) string { return "" }); err == nil {
		t.Fatal("an empty environment was accepted")
	}
}
