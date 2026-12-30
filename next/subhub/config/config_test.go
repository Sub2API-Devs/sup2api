package config_test

import (
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
)

func TestFromLookupDefaultsAndOverrides(t *testing.T) {
	t.Parallel()

	base := map[string]string{
		"DATABASE_URL":         "postgres://localhost:5432/testdb?sslmode=disable",
		"REDIS_URL":            "rediss://localhost:6379/0",
		"CODEX_HUB_MASTER_KEY": "test-master-secret-at-least-16-chars",
	}
	cfg, err := config.FromLookup(codexIdentity(), func(k string) string { return base[k] })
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
	if cfg.MaxBodyMB != 320 || cfg.MaxInflightBodyMB != 0 {
		t.Fatalf("MaxBodyMB = %d, MaxInflightBodyMB = %d, want 320 and 0", cfg.MaxBodyMB, cfg.MaxInflightBodyMB)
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
		"CODEX_HUB_MAX_INFLIGHT_BODY_MB":    "2048",
		"CODEX_HUB_IGNORE_SINGLETON_LEASE":  "true",
		"CODEX_HUB_ALLOW_PRIVATE_PROXY":     "true",
		"CODEX_HUB_TRUSTED_PROXIES":         "10.0.0.0/8, 172.16.0.1",
	}
	cfg2, err := config.FromLookup(codexIdentity(), func(k string) string { return custom[k] })
	if err != nil {
		t.Fatalf("FromLookup custom failed: %v", err)
	}
	if cfg2.ListenAddr != "127.0.0.1:19900" || cfg2.DBSchema != "_hub_v2" || cfg2.PGMaxConns != 32 ||
		cfg2.RedisDB != 3 || cfg2.RedisPrefix != "custom:" || cfg2.AdminUsername != "root" ||
		cfg2.AdminPassword != "synthetic-test-pass" || !cfg2.AllowPrivateUpstream ||
		!cfg2.AllowPrivateProxy || len(cfg2.TrustedProxies) != 2 || cfg2.TrustedProxies[0] != "10.0.0.0/8" ||
		cfg2.StateDir != "/var/lib/codex-hub" || cfg2.LogLevel != "debug" ||
		cfg2.ExtraEnv("AUTH_BASE_URL") != "https://auth-override.example.com" ||
		cfg2.ExtraEnv("CHATGPT_BASE_URL") != "https://chatgpt-override.example.com" ||
		cfg2.CLIBin != "/usr/local/bin/sub2api-codex-cli" ||
		cfg2.MaxBodyMB != 512 || cfg2.MaxInflightBodyMB != 2048 || !cfg2.IgnoreSingletonLease {
		t.Fatalf("unexpected custom config: %+v", cfg2)
	}
	if lvl := config.ParseLogLevel(cfg2.LogLevel); lvl.String() != "DEBUG" {
		t.Fatalf("ParseLogLevel(%q) = %v, want DEBUG", cfg2.LogLevel, lvl)
	}
}

func TestFromLookupValidationErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{
			name: "missing database url",
			env:  map[string]string{"REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "DATABASE_URL",
		},
		{
			name: "invalid schema uppercase",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "CODEX_HUB_SCHEMA": "BadSchema", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "invalid database schema",
		},
		{
			name: "invalid schema sql injection",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "CODEX_HUB_SCHEMA": "codex_hub; DROP SCHEMA public", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "invalid database schema",
		},
		{
			name: "forbidden public schema",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "CODEX_HUB_SCHEMA": "public", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "forbidden database schema",
		},
		{
			name: "forbidden pg_catalog schema",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "CODEX_HUB_SCHEMA": "pg_catalog", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "forbidden database schema",
		},
		{
			name: "forbidden information_schema",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "CODEX_HUB_SCHEMA": "information_schema", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "forbidden database schema",
		},
		{
			name: "forbidden pg_toast prefix schema",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "CODEX_HUB_SCHEMA": "pg_toast_temp_1", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "forbidden database schema",
		},
		{
			name: "missing redis url",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "REDIS_URL is required",
		},
		{
			name: "bad redis scheme",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "REDIS_URL": "http://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "REDIS_URL scheme",
		},
		{
			name: "missing master key",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "REDIS_URL": "redis://localhost:6379"},
			want: "CODEX_HUB_MASTER_KEY",
		},
		{
			name: "bad max conns",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "CODEX_HUB_PG_MAX_CONNS": "0", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "CODEX_HUB_PG_MAX_CONNS",
		},
		{
			name: "bad log level",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "CODEX_HUB_LOG_LEVEL": "trace", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "CODEX_HUB_LOG_LEVEL",
		},
		{
			name: "bad max body mb",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "CODEX_HUB_MAX_BODY_MB": "0", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "CODEX_HUB_MAX_BODY_MB",
		},
		{
			name: "bad max inflight body mb",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "CODEX_HUB_MAX_INFLIGHT_BODY_MB": "-1", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "CODEX_HUB_MAX_INFLIGHT_BODY_MB",
		},
		{
			name: "max body mb over the limit",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16", "CODEX_HUB_MAX_BODY_MB": "65537"},
			want: "CODEX_HUB_MAX_BODY_MB must be at most 65536",
		},
		{
			name: "max inflight body mb over the limit",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16", "CODEX_HUB_MAX_INFLIGHT_BODY_MB": "65537"},
			want: "CODEX_HUB_MAX_INFLIGHT_BODY_MB must be at most 65536",
		},
		{
			name: "bad ignore singleton lease bool",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "CODEX_HUB_IGNORE_SINGLETON_LEASE": "notbool", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "CODEX_HUB_IGNORE_SINGLETON_LEASE",
		},
		{
			name: "bad trusted proxy cidr",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "CODEX_HUB_TRUSTED_PROXIES": "not-an-ip", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "CODEX_HUB_TRUSTED_PROXIES",
		},
		{
			name: "bad allow private proxy bool",
			env:  map[string]string{"DATABASE_URL": "postgres://localhost/db", "CODEX_HUB_ALLOW_PRIVATE_PROXY": "maybe", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16"},
			want: "CODEX_HUB_ALLOW_PRIVATE_PROXY",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := config.FromLookup(codexIdentity(), func(k string) string { return tc.env[k] })
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestFromLookupAcceptsTheLargestBodyLimits(t *testing.T) {
	t.Parallel()

	env := map[string]string{"DATABASE_URL": "postgres://localhost/db", "REDIS_URL": "redis://localhost:6379", "CODEX_HUB_MASTER_KEY": "secret-at-least-16",
		"CODEX_HUB_MAX_BODY_MB": "65536", "CODEX_HUB_MAX_INFLIGHT_BODY_MB": "65536"}
	cfg, err := config.FromLookup(codexIdentity(), func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxBodyMB != config.MaxBodyLimitMB || cfg.MaxInflightBodyMB != config.MaxBodyLimitMB {
		t.Fatalf("MaxBodyMB = %d, MaxInflightBodyMB = %d", cfg.MaxBodyMB, cfg.MaxInflightBodyMB)
	}
}

func TestFromLookupTakesNamesAndDefaultsFromTheIdentity(t *testing.T) {
	t.Parallel()

	id := codexIdentity()
	id.ServiceName, id.EnvPrefix, id.DefaultAddr, id.DefaultSchema = "acme-hub", "ACME_HUB_", ":18910", "acme_hub"
	id.DefaultRedisDB, id.RedisPrefix = 4, "achub:"
	env := map[string]string{
		"DATABASE_URL": "postgres://localhost/db", "REDIS_URL": "redis://localhost:6379",
		"ACME_HUB_MASTER_KEY": "secret-at-least-16", "ACME_HUB_EXTRA": " x ",
		"CODEX_HUB_LISTEN": ":1", "CODEX_HUB_SCHEMA": "other",
	}
	cfg, err := config.FromLookup(id, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ListenAddr != ":18910" || cfg.DBSchema != "acme_hub" || cfg.RedisDB != 4 || cfg.RedisPrefix != "achub:" {
		t.Fatalf("config = %+v", cfg)
	}
	if cfg.ExtraEnv("EXTRA") != "x" || cfg.ExtraEnv("MISSING") != "" || cfg.Identity() != id {
		t.Fatalf("extra = %q", cfg.ExtraEnv("EXTRA"))
	}
	id.LeaseKey = ""
	if _, err := config.FromLookup(id, func(k string) string { return env[k] }); err == nil || !strings.Contains(err.Error(), "LeaseKey") {
		t.Fatalf("incomplete identity: err = %v", err)
	}
}
