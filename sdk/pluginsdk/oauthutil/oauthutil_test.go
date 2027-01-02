package oauthutil

import (
	"encoding/base64"
	"encoding/json"
	"testing"
)

func TestRandomTokenAndPKCE(t *testing.T) {
	tok := RandomToken(32)
	if len(tok) == 0 {
		t.Fatal("expected non-empty token")
	}
	// RFC 7636 Appendix B test vector.
	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	want := "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if got := PKCEChallenge(verifier); got != want {
		t.Fatalf("PKCEChallenge = %q, want %q", got, want)
	}
}

func TestIsTerminalRefreshCode(t *testing.T) {
	if !IsTerminalRefreshCode(" Invalid_Grant ") {
		t.Fatal("expected invalid_grant to be terminal")
	}
	if !IsTerminalRefreshCode("refresh_token_reused") {
		t.Fatal("expected refresh_token_reused to be terminal")
	}
	if IsTerminalRefreshCode("temporarily_unavailable") {
		t.Fatal("unexpected terminal code")
	}
}

func TestExtractError(t *testing.T) {
	c1, d1 := ExtractError([]byte(`{"error":"invalid_grant","error_description":"expired token"}`))
	if c1 != "invalid_grant" || d1 != "expired token" {
		t.Fatalf("got (%q, %q)", c1, d1)
	}
	c2, d2 := ExtractError([]byte(`{"error":{"code":"token_expired","message":"please sign in"}}`))
	if c2 != "token_expired" || d2 != "please sign in" {
		t.Fatalf("got (%q, %q)", c2, d2)
	}
}

func TestDecodeJWTClaimsAndParseExpiresAt(t *testing.T) {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"u@example.com","exp":1700000000}`))
	claims, ok := DecodeJWTClaims(hdr + "." + payload + ".sig")
	if !ok || claims["email"] != "u@example.com" {
		t.Fatalf("unexpected claims: %#v, ok=%v", claims, ok)
	}
	if sec, ok := ParseExpiresAt(float64(1700000000000)); !ok || sec != 1700000000 {
		t.Fatalf("ParseExpiresAt ms = (%d, %v)", sec, ok)
	}
	if sec, ok := ParseExpiresAt(json.Number("1700000000")); !ok || sec != 1700000000 {
		t.Fatalf("ParseExpiresAt json.Number = (%d, %v)", sec, ok)
	}
}
