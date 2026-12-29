package crypto_test

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

// A ciphertext assembled by hand from the documented format (0x01, 12 byte nonce, AES-256-GCM) must open, so rows
// written by the deployed Hub stay readable.
func TestStoredCiphertextFormat(t *testing.T) {
	t.Parallel()

	const passphrase = "deployed-master-passphrase"
	key := sha256.Sum256([]byte(passphrase))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := []byte("0123456789ab")
	aad := []byte("codex_hub:gpt_accounts:7:credentials")
	sealed := gcm.Seal(append([]byte{0x01}, nonce...), nonce, []byte("secret"), aad)

	c, err := crypto.NewCipher(passphrase)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Decrypt(sealed, crypto.AADBuilderFor(codexIdentity()).AccountCredentials(7))
	if err != nil || string(got) != "secret" {
		t.Fatalf("Decrypt = %q, %v", got, err)
	}
	own, err := c.Encrypt([]byte("secret"), aad)
	if err != nil || len(own) != len(sealed) || own[0] != 0x01 {
		t.Fatalf("Encrypt = %x, %v", own, err)
	}
}

func TestAADStringsOfTheDeployedHub(t *testing.T) {
	t.Parallel()

	b := crypto.AADBuilderFor(codexIdentity())
	for want, got := range map[string][]byte{
		"codex_hub:gpt_accounts:42:credentials":    b.AccountCredentials(42),
		"codex_hub:gpt_accounts:42:proxy":          b.AccountProxy(42),
		"codex_hub:api_keys:9:account:42:key":      b.AccountAPIKey(9, 42),
		"codex_hub:gpt_accounts:credentials":       b.LegacyAccountCredentials(),
		"codex_hub:gpt_accounts:proxy":             b.LegacyAccountProxy(),
		"codex_hub:api_keys:key":                   b.LegacyAPIKey(),
		"codex_hub:oauth:device:0123456789abcdef0": b.OAuthSession("device", "0123456789abcdef0"),
	} {
		if string(got) != want {
			t.Errorf("AAD = %q, want %q", got, want)
		}
	}
}

func TestHashTokenIsPlainSHA256(t *testing.T) {
	t.Parallel()

	sum := sha256.Sum256([]byte("cxh_ak_1"))
	want := hex.EncodeToString(sum[:])
	if got := crypto.HashToken("cxh_ak_1"); got != want {
		t.Fatalf("HashToken = %s, want %s", got, want)
	}
	for _, in := range []string{"cxh_ak_1", want, " " + strings.ToUpper(want) + " "} {
		if got := crypto.NormalizeKeyHash(in); got != want {
			t.Errorf("NormalizeKeyHash(%q) = %q", in, got)
		}
	}
}

func TestOAuthSessionSealer(t *testing.T) {
	t.Parallel()

	c, err := crypto.NewCipher("synthetic-unit-test-master-passphrase")
	if err != nil {
		t.Fatal(err)
	}
	s := crypto.NewOAuthSessionSealer(c, crypto.AADBuilderFor(codexIdentity()))
	plain := []byte(`{"verifier":"pkce-secret"}`)
	sealed, err := s.Seal("codex", "sid-1", plain)
	if err != nil || !bytes.HasPrefix(sealed, []byte("enc:v1:")) || bytes.Contains(sealed, []byte("pkce-secret")) {
		t.Fatalf("Seal = %q, %v", sealed, err)
	}
	if got, err := s.Unseal("codex", "sid-1", sealed); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("Unseal = %q, %v", got, err)
	}
	for name, open := range map[string]func() ([]byte, error){
		"other session": func() ([]byte, error) { return s.Unseal("codex", "sid-2", sealed) },
		"other flow":    func() ([]byte, error) { return s.Unseal("device", "sid-1", sealed) },
		"plaintext":     func() ([]byte, error) { return s.Unseal("codex", "sid-1", plain) },
		"damaged":       func() ([]byte, error) { return s.Unseal("codex", "sid-1", append([]byte("enc:v1:!"), plain...)) },
	} {
		if got, err := open(); err == nil {
			t.Errorf("%s was accepted: %q", name, got)
		}
	}
}

func TestTokensNeedAConfiguredPrefix(t *testing.T) {
	t.Parallel()

	if _, _, _, err := crypto.GenerateAPIKey(crypto.KeyPrefixes{}, crypto.KeyKindAdmin); err == nil {
		t.Error("an admin key without a prefix was issued")
	}
	if _, _, err := crypto.GenerateSessionToken(""); err == nil {
		t.Error("a session token without a prefix was issued")
	}
}
