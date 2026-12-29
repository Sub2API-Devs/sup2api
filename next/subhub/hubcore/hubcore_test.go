package hubcore

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestIdentityNamesOfTheDeployedHub(t *testing.T) {
	t.Parallel()

	id := codexIdentity()
	if err := id.Validate(); err != nil {
		t.Fatal(err)
	}
	for want, got := range map[string]string{
		"X-Codex-Hub-Gateway-Sig":         id.HeaderGatewaySig(),
		"X-Codex-Hub-Gateway-Sig-V2":      id.HeaderGatewaySigV2(),
		"X-Codex-Hub-Verify-Key-Hash":     id.HeaderVerifyKeyHash(),
		"X-Codex-Hub-Request-Id":          id.HeaderRequestID(),
		"X-Codex-Hub-Client-Protocol":     id.HeaderClientProtocol(),
		"X-Codex-Hub-Session-FP":          id.HeaderSessionFingerprint(),
		"X-Codex-Hub-Session-Fingerprint": id.HeaderSessionFingerprintLong(),
		"X-Codex-Hub-Upstream-Model":      id.HeaderUpstreamModel(),
		"X-Codex-Hub-Endpoint":            id.HeaderEndpoint(),
		"X-Codex-Hub-Api-Key-Id":          id.HeaderAPIKeyID(),
		"X-Codex-Hub-User-Id":             id.HeaderUserID(),
		"X-Codex-Hub-Is-Probe":            id.HeaderIsProbe(),
		"X-Codex-Hub-Account-Id":          id.HeaderAccountID(),
		"CODEX_HUB_LISTEN":                id.Env("LISTEN"),
	} {
		if got != want {
			t.Errorf("name = %q, want %q", got, want)
		}
	}
	id.SessionPrefix, id.DefaultRedisDB = "", 0
	if id.SessionTokenPrefix() != "s2h_" || id.RedisDB() != 1 {
		t.Errorf("defaults = %q, %d", id.SessionTokenPrefix(), id.RedisDB())
	}
	if err := (HubIdentity{}).Validate(); err == nil {
		t.Error("an empty identity is valid")
	}
}

func TestHubErrorEnvelope(t *testing.T) {
	t.Parallel()

	for want, e := range map[string]*HubError{
		`{"error":{"code":"rate_limited","message":"slow","type":"rate_limit_error"}}`: {
			HTTPStatus: 429, RetryAfterSec: 9, Message: "slow", Type: TypeRateLimit, Code: CodeRateLimited,
		},
		`{"error":{"appeal_url":"https://a","code":"account_banned","message":"m","model":"x","type":"account_error","verify_url":"https://v"}}`: {
			Message: "m", Type: TypeAccount, Code: CodeAccountBanned, Model: "x", VerifyURL: "https://v", AppealURL: "https://a",
		},
	} {
		if got := string(e.Envelope()); got != want {
			t.Errorf("envelope = %s, want %s", got, want)
		}
	}
	var err error = &HubError{HTTPStatus: 502, Code: CodeProxyError, Message: "m"}
	if err.Error() != "502 proxy_error: m" {
		t.Errorf("Error() = %q", err)
	}
	for wait, want := range map[time.Duration]int{-1: 0, 0: 0, 1: 1, time.Second: 1, 1001 * time.Millisecond: 2} {
		if got := RetryAfterSeconds(wait); got != want {
			t.Errorf("RetryAfterSeconds(%s) = %d, want %d", wait, got, want)
		}
	}
}

func TestIsClientFaultStatus(t *testing.T) {
	t.Parallel()

	for status := 100; status < 600; status++ {
		want := false
		switch status {
		case 400, 404, 405, 413, 415, 422:
			want = true
		}
		if got := IsClientFaultStatus(status); got != want {
			t.Errorf("IsClientFaultStatus(%d) = %v", status, got)
		}
	}
}

func TestProxyHTML403(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		status      int
		contentType string
		body        string
		want        bool
	}{
		{"edge page", 403, "text/html; charset=UTF-8", "<!DOCTYPE html><html><title>Just a moment...</title>", true},
		{"mislabelled page", 403, "application/json", "\ufeff \n<html lang=en>", true},
		{"comment first", 403, "text/html", "<!-- blocked --><html>", true},
		{"JSON", 403, "application/json", `{"error":{"code":"account_banned"}}`, false},
		{"JSON labelled HTML", 403, "text/html", `{"error":"mentions <html>"}`, false},
		{"JSON quoting HTML", 403, "application/json", `{"m":"<html>"}`, false},
		{"plain text", 403, "text/plain", "forbidden", false},
		{"empty", 403, "text/html", "", false},
		{"other status", 401, "text/html", "<html>", false},
	} {
		if got := IsProxyHTML403(tc.status, tc.contentType, []byte(tc.body)); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	e := NewProxyHTML403Error("", 5)
	if e.HTTPStatus != http.StatusBadGateway || e.Code != CodeProxyError || e.Type != TypeUpstream || e.RetryAfterSec != 5 || !strings.Contains(e.Message, " / ") {
		t.Errorf("error = %+v", e)
	}
}

func TestUUID(t *testing.T) {
	t.Parallel()

	id := NewUUIDv4()
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id) || id == NewUUIDv4() {
		t.Fatalf("NewUUIDv4 = %q", id)
	}
	raw, version, ok := ParseUUIDBytes(strings.ToUpper(id))
	if !ok || version != 4 || FormatUUID(raw) != id {
		t.Fatalf("round trip = %x, version %d, %v", raw, version, ok)
	}
	if _, _, ok := ParseUUIDBytes("not-a-uuid"); ok {
		t.Error("garbage parsed as a UUID")
	}
}

func TestRedactor(t *testing.T) {
	t.Parallel()

	r := NewRedactor(codexIdentity().SecretPrefixes(), "SUB2API_CODEX_BRIDGE_TOKEN")
	in := "via http://user1:pass1@10.0.0.2:80 enc=socks5h%3A%2F%2Fuser2%3Apass2%4010.0.0.3 a=cxh_adm_secret0001 b=cxh_ak_secret0002 " +
		"c=s2h_secret0003 rt_secret000004 password=secret5 Bearer secret000006 SUB2API_CODEX_BRIDGE_TOKEN=secret7"
	for name, got := range map[string]string{"configured": r.Redact(in), "nil": (*Redactor)(nil).Redact(in)} {
		if name == "nil" { // it knows no environment names
			got = strings.ReplaceAll(got, "secret7", "")
		}
		for _, secret := range []string{"user1", "pass1", "user2", "pass2", "secret"} {
			if strings.Contains(got, secret) {
				t.Errorf("%s redactor leaked %q: %s", name, secret, got)
			}
		}
		if !strings.Contains(got, "10.0.0.2:80") {
			t.Errorf("%s redactor removed the host: %s", name, got)
		}
	}
	if got := RedactSecrets("t=a+b/c== q=a%2Bb%2Fc%3D%3D x=ab", "a+b/c==", "ab"); got != "t=[redacted] q=[redacted] x=ab" {
		t.Errorf("RedactSecrets = %q", got)
	}
}

func TestWrapConnError(t *testing.T) {
	t.Parallel()

	const url = "postgres://hub:p%40ss-word@db:5432/x"
	base := errors.New("dial " + url + ": refused; tried p@ss-word")
	err := WrapConnError("database ping failed", base, url)
	if strings.Contains(err.Error(), "ss-word") || !strings.HasPrefix(err.Error(), "database ping failed: ") || errors.Is(err, base) {
		t.Errorf("err = %v", err)
	}
	clean := errors.New("refused")
	if err := WrapConnError("p", clean, url); !errors.Is(err, clean) {
		t.Errorf("a clean error lost its chain: %v", err)
	}
	if WrapConnError("p", nil) != nil {
		t.Error("nil became an error")
	}
}
