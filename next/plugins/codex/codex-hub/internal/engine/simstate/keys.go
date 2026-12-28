// Package simstate implements the distributed single-client runtime state
// manager for the Codex plugin (RFC 6265 CookieJar, SessionSlotPool,
// RootTurnPool, WebSocket connection leases, ThreadMeta, ResponseLineage, and
// encrypted reasoning backfill) with zero dependency on OTLP or Analytics.
package simstate

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/kvstore"
)

const (
	// Namespace is the shared Host.KV namespace for all Codex runtime state keys.
	Namespace = "telemetry"
	// BroadcastTopic is the shared Host.Publish topic for multi-node L1 cache sync.
	BroadcastTopic = "state.v1"

	// ObsHeaderName carries per-request observation correlation metadata to sub2api-codex-cli.
	ObsHeaderName = "x-sub2api-codex-obs-ctx"
	// WSObsMetaKey carries per-frame WebSocket observation metadata inside client_metadata.
	WSObsMetaKey = "__sub2api_obs_ctx"

	// Distributed KV TTLs (rolling-upgrade compatible with Valkey).
	TTLAccountEncRing  = 7 * 24 * time.Hour
	TTLClientState     = 24 * time.Hour
	TTLCookies         = 24 * time.Hour
	TTLPool            = 12 * time.Hour
	TTLThreadMeta      = 4 * time.Hour
	TTLThreadOwner     = 4 * time.Hour
	TTLResponseLineage = 2 * time.Hour
	TTLReasoningCache  = 2 * time.Hour
	TTLWSLeases        = 70 * time.Minute

	// SoftRefreshAge bounds maximum L1 staleness during dropped Pub/Sub partitions ([P1] F-04).
	SoftRefreshAge = 20 * time.Second

	// WebSocket cluster lease durations.
	WSConnLeaseDuration     = 45 * time.Second
	WSPendingLeaseDuration  = 15 * time.Second
	WSHeartbeatInterval     = 15 * time.Second
	WSMaxLifetimeDuration   = 65 * time.Minute
	MaxWSLeasesPerAccount   = 256
	maxWSRespBindings       = MaxWSLeasesPerAccount * 4
	SessionSlotInFlightMs   = 45_000
	defaultChatGPTResponses = "https://chatgpt.com/backend-api/codex/responses"

	// Broadcast event names on BroadcastTopic (rolling-upgrade compatible).
	BroadcastEventCookiesUpdated   = "cookies_updated"
	BroadcastEventPoolSlotAssigned = "pool_slot_assigned"
	BroadcastEventThreadStateSync  = "thread_state_sync"
	BroadcastEventClientStateSync  = "client_state_sync"
	BroadcastEventWSLeaseSync      = "ws_lease_sync"
	BroadcastEventAccountEncSync   = "account_enc_sync"

	// PrefixClientState is the KV key prefix for per-account client runtime state (`cli:state:<acct_id>`).
	PrefixClientState = "cli:state:"
	// PrefixAccountEncRing is the KV key prefix for per-account encrypted-token hash rings (`cli:enc:<acct_id>`).
	PrefixAccountEncRing = "cli:enc:"
	// PrefixWSLeases is the KV key prefix for per-account WebSocket cluster leases (`cli:ws:<acct_id>`).
	PrefixWSLeases = "cli:ws:"
)

// KeyClientState formats `cli:state:<acct_id>`.
func KeyClientState(accountID int64) string {
	return PrefixClientState + strconv.FormatInt(accountID, 10)
}

// KeyAccountEncRing formats `cli:enc:<acct_id>`.
func KeyAccountEncRing(accountID int64) string {
	return PrefixAccountEncRing + strconv.FormatInt(accountID, 10)
}

// KeyCookiesAccountPrefix formats `cli:cookies:<acct_id>:` for prefix scans ([P1] F-07).
func KeyCookiesAccountPrefix(accountID int64) string {
	return "cli:cookies:" + strconv.FormatInt(accountID, 10) + ":"
}

// KeyCookies formats `cli:cookies:<acct_id>:<proxy_fp>`.
func KeyCookies(accountID int64, proxyFP string) string {
	fp := kvstore.SafeKeySegment(cmp.Or(strings.TrimSpace(proxyFP), "direct"), 64)
	return KeyCookiesAccountPrefix(accountID) + fp
}

// KeyPool formats `cli:pool:<acct_id>`.
func KeyPool(accountID int64) string {
	return "cli:pool:" + strconv.FormatInt(accountID, 10)
}

// KeyWSLeases formats `cli:ws:<acct_id>`.
func KeyWSLeases(accountID int64) string {
	return PrefixWSLeases + strconv.FormatInt(accountID, 10)
}

// KeyThreadMetaAccountPrefix formats `thr:meta:<acct_id>:`.
func KeyThreadMetaAccountPrefix(accountID int64) string {
	return "thr:meta:" + strconv.FormatInt(accountID, 10) + ":"
}

// KeyThreadMeta formats `thr:meta:<acct_id>:<logical_thread_id>`.
func KeyThreadMeta(accountID int64, logicalThreadID string) string {
	return KeyThreadMetaAccountPrefix(accountID) + kvstore.SafeKeySegment(logicalThreadID, 128)
}

// KeyResponseLineageAccountPrefix formats `resp:<acct_id>:`.
func KeyResponseLineageAccountPrefix(accountID int64) string {
	return "resp:" + strconv.FormatInt(accountID, 10) + ":"
}

// KeyResponseLineage formats `resp:<acct_id>:<response_id>`.
func KeyResponseLineage(accountID int64, responseID string) string {
	return KeyResponseLineageAccountPrefix(accountID) + kvstore.SafeKeySegment(responseID, 128)
}

// IsValidOwnerKey reports whether raw is a 36-byte canonical RFC 9562 UUID
// or a 35-byte `ck_<32hex>` client session ownership key.
func IsValidOwnerKey(raw string) bool {
	if IsCanonicalUUID(raw) {
		return true
	}
	if len(raw) != 35 || !strings.EqualFold(raw[:3], "ck_") {
		return false
	}
	for i := 3; i < 35; i++ {
		c := raw[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// KeyThreadOwner formats `thr:owner:<lower_key>` for a canonical 36-byte UUID
// or a 35-byte `ck_<32hex>` non-UUIDv7 session ownership key.
func KeyThreadOwner(rawKey string) (string, bool) {
	trimmed := strings.TrimSpace(rawKey)
	if !IsValidOwnerKey(trimmed) {
		return "", false
	}
	return "thr:owner:" + strings.ToLower(trimmed), true
}

// KeyReasoningCacheAccountPrefix formats `thr:rs:<acct_id>:`.
func KeyReasoningCacheAccountPrefix(accountID int64) string {
	return "thr:rs:" + strconv.FormatInt(accountID, 10) + ":"
}

// KeyReasoningCache formats `thr:rs:<acct_id>:<logical_thread_id>`.
func KeyReasoningCache(accountID int64, logicalThreadID string) string {
	return KeyReasoningCacheAccountPrefix(accountID) + kvstore.SafeKeySegment(logicalThreadID, 128)
}

// KeyThreadInitAccountPrefix formats `thr:init:<acct_id>:`.
func KeyThreadInitAccountPrefix(accountID int64) string {
	return "thr:init:" + strconv.FormatInt(accountID, 10) + ":"
}

// FormatCallerScope formats an isolated caller identity scope for ResponseLineage checks.
// It returns "" when both userID <= 0 and apiKeyID <= 0.
func FormatCallerScope(userID, apiKeyID int64) string {
	if userID <= 0 && apiKeyID <= 0 {
		return ""
	}
	return fmt.Sprintf("u:%d:k:%d", userID, apiKeyID)
}

func callerScopeAllows(linScope, reqScope string) bool {
	ls := strings.TrimSpace(linScope)
	rs := strings.TrimSpace(reqScope)
	return ls == "" || rs == "" || ls == rs
}

// ParseAccountKeyWithPrefix extracts a positive accountID from `<prefix><acct_id>`.
func ParseAccountKeyWithPrefix(key, prefix string) (int64, bool) {
	rawID, ok := strings.CutPrefix(key, prefix)
	if !ok || rawID == "" {
		return 0, false
	}
	if colon := strings.IndexByte(rawID, ':'); colon >= 0 {
		rawID = rawID[:colon]
	}
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// IsAuxHelper is the single authoritative predicate identifying internal helper,
// memory consolidation, probe, or Claude Code PreferBorrow auxiliary requests
// that must never touch user SessionSlots, main conversation ThreadMeta, or
// user thread lifecycle events ([P0] F-02).
func IsAuxHelper(requestKind, threadSource string, preferBorrow, isProbe bool) bool {
	if isProbe || preferBorrow {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(requestKind)) {
	case "probe", "memory", "memory_consolidation", "thread_title",
		"aux_helper", "helper", "classifier", "suggestion":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(threadSource)) {
	case "memory_consolidation", "thread_title", "aux_helper", "helper":
		return true
	}
	return false
}

// NormalizeAuxRequestKind returns a canonical auxiliary request_kind tag so
// PreferBorrow helper requests survive NDJSON round-tripping through sub2api-codex-cli ([P0] F-02).
func NormalizeAuxRequestKind(requestKind, threadSource string, preferBorrow, isProbe bool) string {
	if isProbe {
		return "probe"
	}
	rk := strings.TrimSpace(requestKind)
	if IsAuxHelper(rk, threadSource, false, false) {
		if rk != "" {
			return rk
		}
		return strings.TrimSpace(threadSource)
	}
	if preferBorrow {
		return "aux_helper"
	}
	return rk
}

// ObsContext is the compact correlation payload passed to sub2api-codex-cli
// via x-sub2api-codex-obs-ctx or WebSocket __sub2api_obs_ctx.
type ObsContext struct {
	AccountID       int64  `json:"account_id"`
	ProxyFP         string `json:"proxy_fp,omitempty"`
	ThreadID        string `json:"thread_id,omitempty"`
	LogicalThreadID string `json:"logical_thread_id,omitempty"`
	TurnID          string `json:"turn_id,omitempty"`
	RequestKind     string `json:"request_kind,omitempty"`
	WSPendingKey    string `json:"ws_pending_key,omitempty"`
	AuxHelper       bool   `json:"aux_helper,omitempty"`
}

// Encode serializes ObsContext as compact single-line JSON.
func (c ObsContext) Encode() string {
	b, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return string(b)
}

// ParseObsContext parses a JSON-encoded ObsContext string.
func ParseObsContext(raw string) (ObsContext, bool) {
	var c ObsContext
	if strings.TrimSpace(raw) == "" {
		return c, false
	}
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return ObsContext{}, false
	}
	return c, c.AccountID > 0
}
