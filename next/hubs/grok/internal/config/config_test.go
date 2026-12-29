package config_test

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
)

func lookup(extra map[string]string) func(string) string {
	env := map[string]string{
		"DATABASE_URL":        "postgres://localhost:5432/testdb?sslmode=disable",
		"REDIS_URL":           "redis://localhost:6379/0",
		"GROK_HUB_MASTER_KEY": "test-master-secret-at-least-16-chars",
	}
	for k, v := range extra {
		env[k] = v
	}
	return func(k string) string { return env[k] }
}

func TestDefaults(t *testing.T) {
	t.Parallel()
	cfg, err := config.FromLookup(lookup(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ListenAddr != ":18910" || cfg.DBSchema != "grok_hub" || cfg.RedisDB != 1 || cfg.RedisPrefix != "gkhub:" {
		t.Fatalf("defaults = %s %s %d %s", cfg.ListenAddr, cfg.DBSchema, cfg.RedisDB, cfg.RedisPrefix)
	}
	if cfg.Endpoints != grok.OfficialEndpoints() {
		t.Fatalf("endpoints = %+v", cfg.Endpoints)
	}
}

func TestEndpointOverrides(t *testing.T) {
	t.Parallel()
	cfg, err := config.FromLookup(lookup(map[string]string{
		"GROK_HUB_ALLOW_PRIVATE":     "true",
		"GROK_HUB_AUTH_BASE_URL":     "http://127.0.0.1:1/",
		"GROK_HUB_ACCOUNTS_BASE_URL": "http://127.0.0.1:2",
		"GROK_HUB_CLI_BASE_URL":      "http://127.0.0.1:3/v1/",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := grok.Endpoints{Auth: "http://127.0.0.1:1", Accounts: "http://127.0.0.1:2", CLIBase: "http://127.0.0.1:3/v1", APIBase: grok.OfficialAPIBase, AllowPrivate: true}
	if cfg.Endpoints != want {
		t.Fatalf("endpoints = %+v", cfg.Endpoints)
	}
	for _, env := range []func(string) string{
		func(string) string { return "" },
		lookup(map[string]string{"GROK_HUB_CLI_BASE_URL": "not a url"}),
	} {
		if _, err := config.FromLookup(env); err == nil {
			t.Error("an invalid environment was accepted")
		}
	}
}
