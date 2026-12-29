package bridge

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// The Rust bridge enforces the network policy (net_policy.rs); the hub only passes the flags on.
func TestRequestSpecKeepsPrivateTargetAndPrivateProxyFlagsApart(t *testing.T) {
	t.Parallel()

	for _, cfg := range []Config{{AllowPrivate: true}, {AllowPrivateProxy: true}, {}} {
		c := &Client{cfg: cfg}
		spec := c.buildRequestSpec(http.MethodGet, "https://chatgpt.com/v1", nil, 1, " http://127.0.0.1:8080 ", "", false, false)
		if spec.AllowPrivate != cfg.AllowPrivate || spec.AllowPrivateProxy != cfg.AllowPrivateProxy {
			t.Fatalf("config %+v produced spec %+v", cfg, spec)
		}
		if spec.Proxy == nil || *spec.Proxy != "http://127.0.0.1:8080" {
			t.Fatalf("spec.Proxy = %v", spec.Proxy)
		}
	}
}

func TestSupervisorStderrRedactsTokensAndCredentials(t *testing.T) {
	t.Parallel()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cfg := codexConfig(Config{})
	sup := &supervisor{
		name:     cfg.BinarySpec.BinaryName,
		redactor: hubcore.NewRedactor(cfg.SecretKeyPrefixes, cfg.BridgeTokenEnv),
		log:      logger,
	}

	rawLine := "sub2api-codex-cli: warning: failed via http://proxy_u1:proxy_p1@10.0.0.2:8080 " +
		"enc=socks5h%3A%2F%2Fenc_user%3Aenc_pass%4010.0.0.3%3A1080 " +
		"key=cxh_adm_secretadminkey12345 ak=cxh_ak_secretacctkey12345 sess=s2h_secretsession12345 " +
		"jwt=eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c " +
		"rt=rt_secret_refresh_token_98765 password=super_secret_pw! " +
		"Authorization: Bearer bearer_secret_tok_999 SUB2API_CODEX_BRIDGE_TOKEN=bridge_tok_secret_123456"

	sup.logStderr(rawLine)
	logged := logBuf.String()

	for _, secret := range []string{
		"proxy_u1",
		"proxy_p1",
		"enc_user",
		"enc_pass",
		"cxh_adm_secretadminkey12345",
		"cxh_ak_secretacctkey12345",
		"s2h_secretsession12345",
		"eyJhbGciOiJSUzI1NiJ9",
		"SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c",
		"rt_secret_refresh_token_98765",
		"super_secret_pw!",
		"bearer_secret_tok_999",
		"bridge_tok_secret_123456",
	} {
		if strings.Contains(logged, secret) {
			t.Fatalf("stderr log leaked secret %q in %q", secret, logged)
		}
	}
}
