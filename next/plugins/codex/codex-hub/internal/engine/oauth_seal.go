package engine

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

const (
	oauthSessionSealPrefix  = "enc:v1:"
	maxAuxResponseBodyBytes = 4 << 20
)

// SessionSealer optionally encrypts and authenticates transient OAuth session payloads
// before persisting them in Valkey or KV storage.
type SessionSealer interface {
	Encrypt(plaintext, aad []byte) ([]byte, error)
	Decrypt(ciphertext, aad []byte) ([]byte, error)
}

func readBoundedBody(r io.Reader, maxBytes int64) ([]byte, error) {
	if r == nil {
		return nil, nil
	}
	if maxBytes <= 0 {
		maxBytes = maxAuxResponseBodyBytes
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("response body exceeds %d bytes limit", maxBytes)
	}
	return data, nil
}

func oauthSessionAAD(kind, sessionID string) []byte {
	return []byte("codex_hub:oauth:" + kind + ":" + sessionID)
}

func (e *Engine) sealOAuthSessionBytes(kind, sessionID string, rawJSON []byte) ([]byte, error) {
	if e == nil || e.sealer == nil {
		return rawJSON, nil
	}
	ct, err := e.sealer.Encrypt(rawJSON, oauthSessionAAD(kind, sessionID))
	if err != nil {
		return nil, fmt.Errorf("seal oauth session: %w", err)
	}
	return []byte(oauthSessionSealPrefix + base64.RawURLEncoding.EncodeToString(ct)), nil
}

func (e *Engine) unsealOAuthSessionBytes(kind, sessionID string, stored []byte) ([]byte, error) {
	s := string(stored)
	hasPrefix := strings.HasPrefix(s, oauthSessionSealPrefix)
	if e != nil && e.sealer != nil {
		if !hasPrefix {
			return nil, errors.New("engine: unencrypted oauth session rejected")
		}
		ct, err := base64.RawURLEncoding.DecodeString(s[len(oauthSessionSealPrefix):])
		if err != nil {
			return nil, fmt.Errorf("decode sealed oauth session: %w", err)
		}
		plain, err := e.sealer.Decrypt(ct, oauthSessionAAD(kind, sessionID))
		if err != nil {
			return nil, fmt.Errorf("unseal oauth session: %w", err)
		}
		return plain, nil
	}
	if hasPrefix {
		return nil, errors.New("engine: encrypted oauth session requires SessionSealer")
	}
	return stored, nil
}

func codexExchangeLockName(sessionID string) string {
	cand := "oauth:codex:" + sessionID
	if protocol.ValidLockName(cand) {
		return cand
	}
	sum := sha256.Sum256([]byte(sessionID))
	return "oauth:codex:" + hex.EncodeToString(sum[:16])
}
