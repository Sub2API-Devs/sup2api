package crypto

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// KeyPrefixes holds the prefixes of the three token kinds of one Hub.
type KeyPrefixes struct {
	Admin   string
	Account string
	Session string
}

// KeyPrefixesFor returns the token prefixes of id.
func KeyPrefixesFor(id hubcore.HubIdentity) KeyPrefixes {
	return KeyPrefixes{Admin: id.AdminKeyPrefix, Account: id.AccountKeyPrefix, Session: id.SessionTokenPrefix()}
}

// AADBuilder builds the additional authenticated data that binds every ciphertext to its row. The strings are part
// of the stored format: changing one makes existing secrets undecryptable.
type AADBuilder struct {
	accounts string // "<namespace>:<account table>"
	keys     string // "<namespace>:api_keys"
	oauth    string // "<namespace>:oauth"
}

// NewAADBuilder returns the builder of a namespace and its accounts table.
func NewAADBuilder(namespace, accountTable string) *AADBuilder {
	return &AADBuilder{accounts: namespace + ":" + accountTable, keys: namespace + ":api_keys", oauth: namespace + ":oauth"}
}

// AADBuilderFor returns the builder of id.
func AADBuilderFor(id hubcore.HubIdentity) *AADBuilder {
	return NewAADBuilder(id.AADNamespace, id.AccountTable)
}

// AccountCredentials binds the credentials of an account row.
func (b *AADBuilder) AccountCredentials(accountID int64) []byte {
	return fmt.Appendf(nil, "%s:%d:credentials", b.accounts, accountID)
}

// AccountProxy binds the proxy URL of an account row.
func (b *AADBuilder) AccountProxy(accountID int64) []byte {
	return fmt.Appendf(nil, "%s:%d:proxy", b.accounts, accountID)
}

// AccountAPIKey binds an account key to its row and account.
func (b *AADBuilder) AccountAPIKey(keyID, accountID int64) []byte {
	return fmt.Appendf(nil, "%s:%d:account:%d:key", b.keys, keyID, accountID)
}

// LegacyAccountCredentials is the credentials AAD from before ciphertexts were bound to rows.
func (b *AADBuilder) LegacyAccountCredentials() []byte { return []byte(b.accounts + ":credentials") }

// LegacyAccountProxy is the proxy AAD from before ciphertexts were bound to rows.
func (b *AADBuilder) LegacyAccountProxy() []byte { return []byte(b.accounts + ":proxy") }

// LegacyAPIKey is the account key AAD from before ciphertexts were bound to rows.
func (b *AADBuilder) LegacyAPIKey() []byte { return []byte(b.keys + ":key") }

// OAuthSession binds a transient authorization session to its flow and ID.
func (b *AADBuilder) OAuthSession(flow, sessionID string) []byte {
	return []byte(b.oauth + ":" + flow + ":" + sessionID)
}

const oauthSealPrefix = "enc:v1:"

// OAuthSessionSealer encrypts transient authorization sessions (PKCE verifiers, proxies) before they reach Valkey.
type OAuthSessionSealer struct {
	cipher *Cipher
	aad    *AADBuilder
}

// NewOAuthSessionSealer returns a sealer using c and aad.
func NewOAuthSessionSealer(c *Cipher, aad *AADBuilder) *OAuthSessionSealer {
	return &OAuthSessionSealer{cipher: c, aad: aad}
}

// Seal encrypts raw for (flow, sessionID).
func (s *OAuthSessionSealer) Seal(flow, sessionID string, raw []byte) ([]byte, error) {
	ct, err := s.cipher.Encrypt(raw, s.aad.OAuthSession(flow, sessionID))
	if err != nil {
		return nil, fmt.Errorf("crypto: seal oauth session: %w", err)
	}
	return []byte(oauthSealPrefix + base64.RawURLEncoding.EncodeToString(ct)), nil
}

// Unseal decrypts a value of Seal. Plaintext and values of another flow or session are refused.
func (s *OAuthSessionSealer) Unseal(flow, sessionID string, stored []byte) ([]byte, error) {
	encoded, ok := strings.CutPrefix(string(stored), oauthSealPrefix)
	if !ok {
		return nil, errors.New("crypto: unencrypted oauth session rejected")
	}
	ct, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("crypto: decode sealed oauth session: %w", err)
	}
	plain, err := s.cipher.Decrypt(ct, s.aad.OAuthSession(flow, sessionID))
	if err != nil {
		return nil, fmt.Errorf("crypto: unseal oauth session: %w", err)
	}
	return plain, nil
}
