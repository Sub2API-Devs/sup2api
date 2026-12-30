package httpapi

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const (
	adminKeyHashCacheTTL = 5 * time.Second

	probePrefix     = "probe-"
	downgradePrefix = "sfp-"
)

// CallerClaims is what the calling gateway says about its downstream caller. Only a valid gateway signature makes it
// trustworthy; see GatewaySigVerifier.Enforce.
type CallerClaims struct {
	IsProbe            bool
	UserID             int64
	APIKeyID           int64
	SessionFingerprint string
}

// ParseCallerClaims reads the claims from the protocol headers of id. Malformed numbers count as absent.
func ParseCallerClaims(id hubcore.HubIdentity, h http.Header) CallerClaims {
	get := func(name string) string { return strings.TrimSpace(h.Get(name)) }
	number := func(name string) int64 {
		n, err := strconv.ParseInt(get(name), 10, 64)
		if err != nil {
			return 0
		}
		return n
	}
	probe := get(id.HeaderIsProbe())
	return CallerClaims{
		IsProbe:            probe == "1" || strings.EqualFold(probe, "true"),
		UserID:             number(id.HeaderUserID()),
		APIKeyID:           number(id.HeaderAPIKeyID()),
		SessionFingerprint: cmp.Or(get(id.HeaderSessionFingerprint()), get(id.HeaderSessionFingerprintLong())),
	}
}

// ComputeGatewaySigV1 returns the legacy signature, hex HMAC-SHA256 over "<tag>|<account key hash>|<0|1>" keyed with
// the lowercase hex hash of the admin key. It does not cover the user and API key IDs.
func ComputeGatewaySigV1(tag, adminKeyOrHash, accountKeyOrHash string, isProbe bool) string {
	return computeSig(adminKeyOrHash, accountKeyOrHash, func(acct string) string {
		return sigMessageV1(tag, acct, isProbe)
	})
}

// ComputeGatewaySigV2 returns the signature over "<tag>|<account key hash>|<0|1>|<user ID>|<API key ID>".
func ComputeGatewaySigV2(tag, adminKeyOrHash, accountKeyOrHash string, isProbe bool, userID, apiKeyID int64) string {
	return computeSig(adminKeyOrHash, accountKeyOrHash, func(acct string) string {
		return sigMessageV2(tag, acct, CallerClaims{IsProbe: isProbe, UserID: userID, APIKeyID: apiKeyID})
	})
}

func computeSig(adminKeyOrHash, accountKeyOrHash string, message func(accountHash string) string) string {
	adminHash := crypto.NormalizeKeyHash(adminKeyOrHash)
	acctHash := crypto.NormalizeKeyHash(accountKeyOrHash)
	if adminHash == "" || acctHash == "" {
		return ""
	}
	return hex.EncodeToString(hmacSHA256(adminHash, message(acctHash)))
}

func hmacSHA256(key, message string) []byte {
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(message))
	return mac.Sum(nil)
}

func sigMessageV1(tag, acctHash string, isProbe bool) string {
	return tag + "|" + acctHash + "|" + probeBit(isProbe)
}

func sigMessageV2(tag, acctHash string, claims CallerClaims) string {
	return sigMessageV1(tag, acctHash, claims.IsProbe) + "|" +
		strconv.FormatInt(claims.UserID, 10) + "|" + strconv.FormatInt(claims.APIKeyID, 10)
}

func probeBit(isProbe bool) string {
	if isProbe {
		return "1"
	}
	return "0"
}

// AdminKeyHashes lists the lowercase SHA-256 hashes of the active admin keys. *store.BaseStore implements it.
type AdminKeyHashes interface {
	ListActiveAdminKeyHashes(ctx context.Context) ([]string, error)
}

// GatewaySigVerifier checks that a data-plane call made with an account key really comes from a gateway holding an
// admin key.
type GatewaySigVerifier struct {
	id   hubcore.HubIdentity
	keys AdminKeyHashes

	mu        sync.Mutex
	hashes    []string
	expiresAt time.Time
	epoch     uint64 // advanced by Invalidate, so a list read before it is not cached after it
}

// NewGatewaySigVerifier returns a verifier for the tags and headers of id. Without id.GatewaySigV1Tag it accepts v2
// signatures only.
func NewGatewaySigVerifier(id hubcore.HubIdentity, keys AdminKeyHashes) *GatewaySigVerifier {
	return &GatewaySigVerifier{id: id, keys: keys}
}

// Invalidate drops the cached admin key hashes. Call it when an admin key is created or deleted.
func (v *GatewaySigVerifier) Invalidate() {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.hashes, v.expiresAt = nil, time.Time{}
	v.epoch++
}

// Enforce returns the claims to act on for a call by p. Claims of an account key without a valid signature are
// downgraded: no probe, no user, the account key's own ID, and no fingerprint that looks like a probe's.
func (v *GatewaySigVerifier) Enforce(ctx context.Context, h http.Header, p *authz.Principal, claims CallerClaims) CallerClaims {
	if p == nil || !p.IsAccountKey() || v.Verify(ctx, h, p.RawToken, claims) {
		return claims
	}
	claims.IsProbe, claims.UserID, claims.APIKeyID = false, 0, p.APIKeyID
	fp := strings.TrimSpace(claims.SessionFingerprint)
	if len(fp) >= len(probePrefix) && strings.EqualFold(fp[:len(probePrefix)], probePrefix) {
		claims.SessionFingerprint = downgradePrefix + fp[len(probePrefix):]
	}
	return claims
}

// Verify reports whether h carries a valid signature of claims for accountKey. A present v2 header, even an empty
// one, must hold a v2 signature. The plain header may hold either version, so gateways and Hubs can be upgraded in
// any order.
func (v *GatewaySigVerifier) Verify(ctx context.Context, h http.Header, accountKey string, claims CallerClaims) bool {
	if v == nil || v.keys == nil {
		return false
	}
	acctHash := crypto.NormalizeKeyHash(accountKey)
	if acctHash == "" {
		return false
	}
	messages := []string{sigMessageV2(v.id.GatewaySigV2Tag, acctHash, claims)}
	sigHeader := v.id.HeaderGatewaySigV2()
	if len(h.Values(sigHeader)) == 0 {
		sigHeader = v.id.HeaderGatewaySig()
		if v.id.GatewaySigV1Tag != "" {
			messages = append(messages, sigMessageV1(v.id.GatewaySigV1Tag, acctHash, claims.IsProbe))
		}
	}
	sig, err := hex.DecodeString(strings.ToLower(strings.TrimSpace(h.Get(sigHeader))))
	if err != nil || len(sig) != sha256.Size {
		return false
	}
	adminHashes, err := v.activeAdminHashes(ctx)
	if err != nil {
		return false
	}
	matched := false
	for _, adminHash := range adminHashes {
		for _, message := range messages {
			// No early exit: the time taken must not tell which key matched.
			matched = hmac.Equal(hmacSHA256(adminHash, message), sig) || matched
		}
	}
	return matched
}

func (v *GatewaySigVerifier) activeAdminHashes(ctx context.Context) ([]string, error) {
	v.mu.Lock()
	cached, fresh, epoch := v.hashes, time.Now().Before(v.expiresAt), v.epoch
	v.mu.Unlock()
	if fresh {
		return cached, nil
	}
	hashes, err := v.keys.ListActiveAdminKeyHashes(ctx)
	if err != nil {
		return nil, err
	}
	hashes = slices.Clone(hashes) // never modified after this, so the cache can be handed out as is
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.epoch == epoch {
		v.hashes, v.expiresAt = hashes, time.Now().Add(adminKeyHashCacheTTL)
	}
	return hashes, nil
}
