package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/authz"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
)

const (
	HeaderGatewaySig     = "X-Codex-Hub-Gateway-Sig"
	gatewaySigVersion    = "codex-hub-gw-v1"
	adminKeyHashCacheTTL = 5 * time.Second
)

// ComputeGatewaySig computes the lowercase hex HMAC-SHA256 gateway signature for
// X-Codex-Hub-Gateway-Sig: HMAC-SHA256(admin_key_hash_lower_hex, "codex-hub-gw-v1|<account_key_hash_lower_hex>|<0|1>").
func ComputeGatewaySig(adminKeyOrHash, accountKeyOrHash string, isProbe bool) string {
	adminHash := crypto.NormalizeKeyHash(adminKeyOrHash)
	acctHash := crypto.NormalizeKeyHash(accountKeyOrHash)
	if adminHash == "" || acctHash == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(adminHash))
	_, _ = io.WriteString(mac, formatGatewaySigMessage(acctHash, isProbe))
	return hex.EncodeToString(mac.Sum(nil))
}

func formatGatewaySigMessage(acctHashLower string, isProbe bool) string {
	probeBit := "0"
	if isProbe {
		probeBit = "1"
	}
	return gatewaySigVersion + "|" + acctHashLower + "|" + probeBit
}

type gatewaySigVerifier struct {
	st        *store.Store
	mu        sync.Mutex
	hashes    []string
	expiresAt time.Time
}

func newGatewaySigVerifier(st *store.Store) *gatewaySigVerifier {
	return &gatewaySigVerifier{st: st}
}

func (v *gatewaySigVerifier) invalidate() {
	if v == nil {
		return
	}
	v.mu.Lock()
	v.hashes = nil
	v.expiresAt = time.Time{}
	v.mu.Unlock()
}

func (v *gatewaySigVerifier) activeAdminHashes(ctx context.Context) ([]string, error) {
	now := time.Now()
	v.mu.Lock()
	if now.Before(v.expiresAt) {
		cached := slices.Clone(v.hashes)
		v.mu.Unlock()
		return cached, nil
	}
	v.mu.Unlock()

	fresh, err := v.st.ListActiveAdminKeyHashes(ctx)
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	v.hashes = slices.Clone(fresh)
	v.expiresAt = time.Now().Add(adminKeyHashCacheTTL)
	v.mu.Unlock()
	return fresh, nil
}

func (v *gatewaySigVerifier) verify(ctx context.Context, sigHeader, accountRawToken string, isProbe bool) bool {
	if v == nil || v.st == nil {
		return false
	}
	cleanSig := strings.ToLower(strings.TrimSpace(sigHeader))
	if len(cleanSig) != sha256.Size*2 {
		return false
	}
	sigBytes, err := hex.DecodeString(cleanSig)
	if err != nil || len(sigBytes) != sha256.Size {
		return false
	}
	acctHash := crypto.NormalizeKeyHash(accountRawToken)
	if acctHash == "" {
		return false
	}
	adminHashes, err := v.activeAdminHashes(ctx)
	if err != nil || len(adminHashes) == 0 {
		return false
	}
	msg := []byte(formatGatewaySigMessage(acctHash, isProbe))
	matched := false
	for _, adminHash := range adminHashes {
		mac := hmac.New(sha256.New, []byte(adminHash))
		_, _ = mac.Write(msg)
		if hmac.Equal(mac.Sum(nil), sigBytes) {
			matched = true
		}
	}
	return matched
}

func (s *Server) enforceGatewaySigPolicy(
	ctx context.Context,
	h http.Header,
	p *authz.Principal,
	meta *engine.RelayMeta,
	isProbe *bool,
) {
	if p == nil || !p.IsAccountKey() {
		return
	}
	if s != nil && s.gwSig != nil && s.gwSig.verify(ctx, h.Get(HeaderGatewaySig), p.RawToken, *isProbe) {
		return
	}
	*isProbe = false
	meta.APIKeyID = p.APIKeyID
	meta.UserID = 0
	fp := strings.TrimSpace(meta.SessionFingerprint)
	if len(fp) >= len("probe-") && strings.EqualFold(fp[:len("probe-")], "probe-") {
		meta.SessionFingerprint = "sfp-" + fp[len("probe-"):]
	}
}
