package store

import (
	"encoding/base64"
	"errors"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

const sessionSealPrefix = "enc:v1:"

// SessionSealer encrypts the session state kept in Valkey with the master key: it links callers to conversations. A value
// is bound to its key.
type SessionSealer struct{ cipher *crypto.Cipher }

// SessionSealer returns the sealer for session state.
func (s *Store) SessionSealer() SessionSealer { return SessionSealer{cipher: s.Cipher()} }

func sessionAAD(key string) []byte {
	return []byte(identity.GrokIdentity.AADNamespace + ":session:" + key)
}

// Seal encrypts the value of key.
func (s SessionSealer) Seal(key string, plain []byte) ([]byte, error) {
	sealed, err := s.cipher.Encrypt(plain, sessionAAD(key))
	if err != nil {
		return nil, err
	}
	return []byte(sessionSealPrefix + base64.RawURLEncoding.EncodeToString(sealed)), nil
}

// Unseal decrypts a value of Seal. Plaintext and the value of another key are refused.
func (s SessionSealer) Unseal(key string, stored []byte) ([]byte, error) {
	encoded, ok := strings.CutPrefix(string(stored), sessionSealPrefix)
	if !ok {
		return nil, errors.New("store: unencrypted session state")
	}
	sealed, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	return s.cipher.Decrypt(sealed, sessionAAD(key))
}
