package crypto_test

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

func TestCipherKeyFormatsAndAEAD(t *testing.T) {
	t.Parallel()

	raw32 := bytes.Repeat([]byte{0x42}, 32)
	keys := []struct {
		name string
		key  string
	}{
		{"hex64", hex.EncodeToString(raw32)},
		{"base64std", base64.StdEncoding.EncodeToString(raw32)},
		{"base64rawurl", base64.RawURLEncoding.EncodeToString(raw32)},
		{"passphrase", "synthetic-unit-test-master-passphrase"},
	}

	for _, tc := range keys {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, err := crypto.NewCipher(tc.key)
			if err != nil {
				t.Fatalf("NewCipher(%s): %v", tc.name, err)
			}
			plain := []byte(`{"access_token":"tok_1","refresh_token":"ref_1"}`)
			aad := []byte("gpt_accounts:credentials")
			sealed1, err := c.Encrypt(plain, aad)
			if err != nil {
				t.Fatalf("Encrypt: %v", err)
			}
			sealed2, err := c.Encrypt(plain, aad)
			if err != nil {
				t.Fatalf("Encrypt 2: %v", err)
			}
			if bytes.Equal(sealed1, sealed2) {
				t.Fatal("Encrypt must use random nonces")
			}
			got, err := c.Decrypt(sealed1, aad)
			if err != nil {
				t.Fatalf("Decrypt: %v", err)
			}
			if !bytes.Equal(got, plain) {
				t.Fatalf("Decrypt = %q, want %q", got, plain)
			}
			if _, err := c.Decrypt(sealed1, []byte("wrong-aad")); err == nil {
				t.Fatal("expected AAD mismatch error")
			}
			tampered := append([]byte(nil), sealed1...)
			tampered[len(tampered)-1] ^= 0xff
			if _, err := c.Decrypt(tampered, aad); err == nil {
				t.Fatal("expected tampered ciphertext error")
			}
		})
	}

	if _, err := crypto.NewCipher("short-key"); err == nil {
		t.Fatal("expected short master key to fail")
	}
}

func TestGenerateTokens(t *testing.T) {
	t.Parallel()

	admRaw, admPref, admHash, err := crypto.GenerateAPIKey(crypto.KeyPrefixesFor(codexIdentity()), crypto.KeyKindAdmin)
	if err != nil {
		t.Fatalf("GenerateAPIKey admin: %v", err)
	}
	if !strings.HasPrefix(admRaw, "cxh_adm_") || len(admRaw) != len("cxh_adm_")+48 {
		t.Fatalf("unexpected admin key format: %q", admRaw)
	}
	if admPref != admRaw[:16]+"..." || admHash != crypto.HashToken(admRaw) || len(admHash) != 64 {
		t.Fatalf("unexpected admin prefix/hash: %q / %q", admPref, admHash)
	}

	akRaw, akPref, akHash, err := crypto.GenerateAPIKey(crypto.KeyPrefixesFor(codexIdentity()), crypto.KeyKindAccount)
	if err != nil {
		t.Fatalf("GenerateAPIKey account: %v", err)
	}
	if !strings.HasPrefix(akRaw, "cxh_ak_") || len(akRaw) != len("cxh_ak_")+48 {
		t.Fatalf("unexpected account key format: %q", akRaw)
	}
	if akPref != akRaw[:16]+"..." || akHash != crypto.HashToken(akRaw) {
		t.Fatalf("unexpected account prefix/hash: %q / %q", akPref, akHash)
	}

	if _, _, _, err := crypto.GenerateAPIKey(crypto.KeyPrefixesFor(codexIdentity()), "invalid"); err == nil {
		t.Fatal("expected error on invalid key kind")
	}

	sessRaw, sessHash, err := crypto.GenerateSessionToken(codexIdentity().SessionTokenPrefix())
	if err != nil {
		t.Fatalf("GenerateSessionToken: %v", err)
	}
	if !strings.HasPrefix(sessRaw, "s2h_") || len(sessRaw) != len("s2h_")+48 || sessHash != crypto.HashToken(sessRaw) {
		t.Fatalf("unexpected session token: %q / %q", sessRaw, sessHash)
	}
}

func TestValidateAndMaskProxyURL(t *testing.T) {
	t.Parallel()

	norm, masked, err := crypto.ValidateAndMaskProxyURL("   ")
	if err != nil || norm != "" || masked != "" {
		t.Fatalf("empty proxy = (%q, %q, %v), want empty nil", norm, masked, err)
	}

	norm, masked, err = crypto.ValidateAndMaskProxyURL("HTTPS://user123:superSecretPw@198.51.100.42:8443/")
	if err != nil {
		t.Fatalf("valid proxy failed: %v", err)
	}
	if norm != "https://user123:superSecretPw@198.51.100.42:8443" {
		t.Fatalf("normalized = %q", norm)
	}
	if masked != "https://u***@198.51.100.42:8443" {
		t.Fatalf("masked = %q, want https://u***@198.51.100.42:8443", masked)
	}
	if strings.Contains(masked, "superSecretPw") || strings.Contains(masked, "user123") {
		t.Fatalf("masked leaked credentials: %q", masked)
	}

	norm2, masked2, err := crypto.ValidateAndMaskProxyURL("socks5h://Proxy.Example.Test:1080")
	if err != nil || norm2 != "socks5h://proxy.example.test:1080" || masked2 != "socks5h://proxy.example.test:1080" {
		t.Fatalf("no-auth socks5h = (%q, %q, %v)", norm2, masked2, err)
	}

	badInputs := []string{
		"ftp://user:secretLeakCheck@198.51.100.1:21",
		"http://user:secretLeakCheck@198.51.100.1",
		"http://user:secretLeakCheck@198.51.100.1:70000",
		"http://user:secretLeakCheck@198.51.100.1:8080/subpath",
		"http://user:secretLeakCheck@198.51.100.1:8080?foo=bar",
		"http://:bad:url:secretLeakCheck@[",
	}
	for _, raw := range badInputs {
		_, _, err := crypto.ValidateAndMaskProxyURL(raw)
		if err == nil {
			t.Fatalf("expected error for %q", raw)
		}
		if strings.Contains(err.Error(), "secretLeakCheck") {
			t.Fatalf("error leaked secret from URL: %v", err)
		}
	}
}
