package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"

	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

const maxAuxResponseBodyBytes = 4 << 20

// SessionSealer optionally encrypts transient OAuth session payloads before they are persisted in Valkey or KV
// storage, bound to their flow and session ID. *crypto.OAuthSessionSealer implements it.
type SessionSealer interface {
	Seal(flow, sessionID string, raw []byte) ([]byte, error)
	Unseal(flow, sessionID string, stored []byte) ([]byte, error)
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

func codexExchangeLockName(sessionID string) string {
	cand := "oauth:codex:" + sessionID
	if protocol.ValidLockName(cand) {
		return cand
	}
	sum := sha256.Sum256([]byte(sessionID))
	return "oauth:codex:" + hex.EncodeToString(sum[:16])
}
