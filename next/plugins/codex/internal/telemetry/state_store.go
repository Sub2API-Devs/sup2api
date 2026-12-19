package telemetry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

const (
	// Namespace is the single colon-free Host.KV namespace used for all shared
	// telemetry, cookie, session-pool, turn-state, reasoning, and OTel shard keys.
	Namespace = "telemetry"

	// BroadcastTopic is the low-frequency cluster L1 invalidation/sync topic.
	BroadcastTopic = "state.v1"

	TTLClientState     = 24 * time.Hour
	TTLClientAuth      = 30 * time.Minute
	TTLCookies         = 24 * time.Hour
	TTLPool            = 12 * time.Hour
	TTLThreadMeta      = 4 * time.Hour
	TTLThreadOwner     = 4 * time.Hour
	TTLResponseLineage = 2 * time.Hour
	TTLReasoningCache  = 2 * time.Hour
	TTLOtelNode        = 20 * time.Minute
	TTLOtelShard       = 15 * time.Minute

	LockTTLThreadInit = 5 * time.Second
	LockTTLBoot       = 10 * time.Second
	LockTTLOwner      = 90 * time.Second

	maxL1Entries          = 8192
	maxSingleKVBytes      = 64 * 1024
	maxRetiredTokenHashes = 8
	activeWriteStep       = 20_000 // throttle cli:state last_active_ms writes to once per 20s
)

// ClientState is stored at cli:state:<acct_id> (TTL 24h, < 4 KiB, zero secrets).
type ClientState struct {
	BootedAtMs         int64           `json:"booted_at_ms"`
	LastActiveMs       int64           `json:"last_active_ms"`
	AccountsCheckDueMs int64           `json:"accounts_check_due_ms"`
	PlanType           string          `json:"plan_type,omitempty"`
	ModelsETag         string          `json:"models_etag,omitempty"`
	LastModelsMs       int64           `json:"last_models_ms"`
	LastStatsigMs      int64           `json:"last_statsig_ms"`
	LastBundleMs       int64           `json:"last_bundle_ms"`
	SettingsFetched    bool            `json:"settings_fetched"`
	StatsigUser        json.RawMessage `json:"statsig_user,omitempty"`
	LastTokenHash      string          `json:"last_token_hash,omitempty"`
	RetiredTokenHashes []string        `json:"retired_token_hashes,omitempty"`
}

// PendingTurnAggregate accumulates multi-step tool-call sampling loops across nodes
// under one logical User Turn (keyed by TurnID) so codex_turn_event fires ONCE per
// completed User Turn with true sampling_request_count, tool_blocking_ms, and total tokens.
type PendingTurnAggregate struct {
	TurnID               string           `json:"turn_id"`
	ThreadID             string           `json:"thread_id,omitempty"`
	RootTurnID           string           `json:"root_turn_id,omitempty"`
	ParentThreadID       string           `json:"parent_thread_id,omitempty"`
	SessionID            string           `json:"session_id,omitempty"`
	Model                string           `json:"model,omitempty"`
	ServiceTier          string           `json:"service_tier,omitempty"`
	Effort               string           `json:"effort,omitempty"`
	Summary              string           `json:"summary,omitempty"`
	ThreadSource         string           `json:"thread_source,omitempty"`
	RequestKind          string           `json:"request_kind,omitempty"`
	Subagent             string           `json:"subagent,omitempty"`
	IsSubagent           bool             `json:"is_subagent,omitempty"`
	IsFirstTurn          bool             `json:"is_first_turn,omitempty"`
	StartedAtMs          int64            `json:"started_at_ms"`
	LastStepCompletedMs  int64            `json:"last_step_completed_ms"`
	FirstTTFTMs          *int64           `json:"first_ttft_ms,omitempty"`
	SamplingRequestCount uint32           `json:"sampling_request_count"`
	SamplingMs           uint64           `json:"sampling_ms"`
	CompactionMs         uint64           `json:"compaction_ms"`
	OverheadMs           uint64           `json:"overhead_ms"`
	ToolBlockingMs       uint64           `json:"tool_blocking_ms"`
	Usage                UsageObservation `json:"usage"`
	Tools                ToolsObservation `json:"tools"`
	WebSearchIDs         []string         `json:"web_search_ids,omitempty"`
	ImageGenerationIDs   []string         `json:"image_generation_ids,omitempty"`
	CompactionCompleted  bool             `json:"compaction_completed,omitempty"`
	LastResponseID       string           `json:"last_response_id,omitempty"`
}

// TurnEpoch records the outbound turn_id assigned to one user-turn round (ordinal 0..N)
// of a logical conversation, matching official codex-rs per-session turn history stamping.
type TurnEpoch struct {
	TurnID       string `json:"t"`
	AnchorDigest string `json:"d,omitempty"`
}

// ThreadMeta is stored at thr:meta:<acct_id>:<logical_thread_id> (TTL 4h, < 4 KiB).
type ThreadMeta struct {
	InitializedSent  bool                  `json:"initialized_sent,omitempty"`
	LastResponseID   string                `json:"last_response_id,omitempty"`
	LastStepFailed   bool                  `json:"last_step_failed,omitempty"`
	ActiveTurnAnchor string                `json:"active_turn_anchor,omitempty"`
	TurnState        string                `json:"turn_state,omitempty"`
	LastSessionID    string                `json:"last_session_id,omitempty"`
	LastTurnID       string                `json:"last_turn_id,omitempty"`
	LastRootTurnID   string                `json:"last_root_turn_id,omitempty"`
	LastParentTurnID string                `json:"last_parent_turn_id,omitempty"`
	LastIsPrewarm    bool                  `json:"last_is_prewarm,omitempty"`
	LastModel        string                `json:"last_model,omitempty"`
	LastServiceTier  string                `json:"last_service_tier,omitempty"`
	LastEffort       string                `json:"last_effort,omitempty"`
	LastSummary      string                `json:"last_summary,omitempty"`
	LastThreadSource string                `json:"last_thread_source,omitempty"`
	LastRequestKind  string                `json:"last_request_kind,omitempty"`
	LastSubagent     string                `json:"last_subagent,omitempty"`
	LastIsSubagent   bool                  `json:"last_is_subagent,omitempty"`
	LastParentThread string                `json:"last_parent_thread,omitempty"`
	TurnCount        int                   `json:"turn_count,omitempty"`
	TurnEpochs       []TurnEpoch           `json:"turn_epochs,omitempty"`
	PendingTurn      *PendingTurnAggregate `json:"pending_turn,omitempty"`
	UpdatedAtMs      int64                 `json:"updated_at_ms"`
}

// ResponseLineage is stored at resp:<acct_id>:<response_id> (TTL 2h, < 512 B)
// so WebSocket tool-continuation frames carrying previous_response_id without a
// user message recover their exact (logical_thread_id, thread_id, session_id, turn_id, root_turn_id, parent_turn_id).
type ResponseLineage struct {
	LogicalThreadID string `json:"logical_thread_id,omitempty"`
	ThreadID        string `json:"thread_id"`
	SessionID       string `json:"session_id"`
	TurnID          string `json:"turn_id"`
	RootTurnID      string `json:"root_turn_id,omitempty"`
	ParentTurnID    string `json:"parent_turn_id,omitempty"`
	IsPrewarm       bool   `json:"is_prewarm,omitempty"`
	TurnState       string `json:"turn_state,omitempty"`
}

// BroadcastEventKind enumerates the low-frequency events allowed to call Host.Publish.
const (
	BroadcastEventCookiesUpdated   = "cookies_updated"
	BroadcastEventAffinityEvicted  = "affinity_evicted"
	BroadcastEventPoolSlotAssigned = "pool_slot_assigned"
	BroadcastEventModelsETag       = "models_etag"
	BroadcastEventThreadStateSync  = "thread_state_sync"
	BroadcastEventClientStateSync  = "client_state_sync"
	BroadcastEventOwnerAuthAbort   = "owner_auth_abort"
)

type broadcastMessage struct {
	Event string `json:"event"`
	Key   string `json:"key"`
	Value []byte `json:"value"`
	TTLMs int64  `json:"ttl_ms"`
}

// Key builders (all under Namespace = "telemetry").
func keyClientState(accountID int64) string {
	return "cli:state:" + strconv.FormatInt(accountID, 10)
}

func keyClientAuth(accountID int64) string {
	return "cli:auth:" + strconv.FormatInt(accountID, 10)
}

func keyOwnerAbort(accountID int64) string {
	return "cli:abort:" + strconv.FormatInt(accountID, 10)
}

func keyCookies(accountID int64, proxyFP string) string {
	if proxyFP == "" {
		proxyFP = "direct"
	}
	return "cli:cookies:" + strconv.FormatInt(accountID, 10) + ":" + safeKeySegment(proxyFP, 64)
}

func keyPool(accountID int64) string {
	return "cli:pool:" + strconv.FormatInt(accountID, 10)
}

func keyThreadMeta(accountID int64, logicalThreadID string) string {
	return "thr:meta:" + strconv.FormatInt(accountID, 10) + ":" + safeKeySegment(logicalThreadID, 128)
}

func keyThreadInit(accountID int64, finalThreadID string) string {
	return "thr:init:" + strconv.FormatInt(accountID, 10) + ":" + safeKeySegment(finalThreadID, 128)
}

func keyResponseLineage(accountID int64, responseID string) string {
	return "resp:" + strconv.FormatInt(accountID, 10) + ":" + safeKeySegment(responseID, 128)
}

// keyThreadOwner requires rawUUID36 to be strictly validated by IsCanonicalUUID BEFORE calling.
func keyThreadOwner(rawUUID36 string) (string, bool) {
	if !IsCanonicalUUID(rawUUID36) {
		return "", false
	}
	return "thr:owner:" + strings.ToLower(rawUUID36), true
}

func keyReasoningCache(accountID int64, logicalThreadID string) string {
	return "thr:rs:" + strconv.FormatInt(accountID, 10) + ":" + safeKeySegment(logicalThreadID, 128)
}

func keyOtelNodePrefix(accountID int64) string {
	return "otel:node:" + strconv.FormatInt(accountID, 10) + ":"
}

func keyOtelNode(accountID int64, nodeID string) string {
	return keyOtelNodePrefix(accountID) + safeKeySegment(nodeID, 96)
}

func keyOtelShard(accountID, minEpoch int64, nodeID string) string {
	return fmt.Sprintf("otel:shard:%d:%d:%s", accountID, minEpoch, safeKeySegment(nodeID, 96))
}

func lockNameBoot(accountID int64) string {
	return "telemetry:boot:" + strconv.FormatInt(accountID, 10)
}

func lockNameOwner(accountID int64) string {
	return "telemetry:owner:" + strconv.FormatInt(accountID, 10)
}

func lockNameThreadInit(accountID int64, threadID string) string {
	return "telemetry:init:" + strconv.FormatInt(accountID, 10) + ":" + safeLockSegment(threadID, 64)
}

func safeKeySegment(raw string, maxBytes int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "_"
	}
	clean := true
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			clean = false
			break
		}
	}
	if clean && len(s) <= maxBytes {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	return "h_" + hex.EncodeToString(sum[:16])
}

func safeLockSegment(raw string, maxBytes int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "_"
	}
	valid := len(s) <= maxBytes
	if valid {
		for i := 0; i < len(s); i++ {
			c := s[i]
			ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
				c == '.' || c == '_' || c == ':' || c == '/' || c == '-'
			if !ok {
				valid = false
				break
			}
		}
	}
	if valid {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:16])
}

type l1Entry struct {
	value     []byte
	expiresMs int64
	touchedMs int64
}

// stateStore manages the bounded local L1 cache, single-RPC KVGetMany reads,
// micro-batched and synchronous KVSetMany writes, low-frequency broadcasts,
// and seamless pure-memory fallback when host == nil.
type stateStore struct {
	host  pluginsdk.Host
	clock func() time.Time

	mu    sync.RWMutex
	l1    map[string]l1Entry
	dirty map[string]pluginsdk.KVItem

	// Offline fallback locks when host == nil.
	localLocksMu sync.Mutex
	localLocks   map[string]int64
}

func newStateStore(host pluginsdk.Host, clock func() time.Time) *stateStore {
	if clock == nil {
		clock = time.Now
	}
	return &stateStore{
		host:       host,
		clock:      clock,
		l1:         make(map[string]l1Entry, 256),
		dirty:      make(map[string]pluginsdk.KVItem, 64),
		localLocks: make(map[string]int64),
	}
}

func (s *stateStore) now() time.Time {
	return s.clock()
}

func (s *stateStore) nowMs() int64 {
	return s.clock().UnixMilli()
}

// getL1 returns a copy of key's value from L1 if present and unexpired.
func (s *stateStore) getL1(key string) ([]byte, bool) {
	nowMs := s.nowMs()
	s.mu.RLock()
	e, ok := s.l1[key]
	s.mu.RUnlock()
	if !ok || (e.expiresMs > 0 && nowMs >= e.expiresMs) {
		return nil, false
	}
	return append([]byte(nil), e.value...), true
}

// putL1 updates L1 memory only (used by reads, writes, and OnBroadcast).
func (s *stateStore) putL1(key string, value []byte, ttl time.Duration) {
	if key == "" || len(value) > maxSingleKVBytes {
		return
	}
	nowMs := s.nowMs()
	var expMs int64
	if ttl > 0 {
		expMs = nowMs + ttl.Milliseconds()
	}
	cp := append([]byte(nil), value...)

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.l1[key]; !exists && len(s.l1) >= maxL1Entries {
		s.evictL1Locked(nowMs)
	}
	s.l1[key] = l1Entry{
		value:     cp,
		expiresMs: expMs,
		touchedMs: nowMs,
	}
}

// putL1AndClearDirty updates L1 memory and clears any pending dirty staging for
// key so a deferred micro-batch flush never overwrites a newer peer broadcast or CAS write.
func (s *stateStore) putL1AndClearDirty(key string, value []byte, ttl time.Duration) {
	if key == "" || len(value) > maxSingleKVBytes {
		return
	}
	nowMs := s.nowMs()
	var expMs int64
	if ttl > 0 {
		expMs = nowMs + ttl.Milliseconds()
	}
	cp := append([]byte(nil), value...)

	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.dirty, key)
	if _, exists := s.l1[key]; !exists && len(s.l1) >= maxL1Entries {
		s.evictL1Locked(nowMs)
	}
	s.l1[key] = l1Entry{
		value:     cp,
		expiresMs: expMs,
		touchedMs: nowMs,
	}
}

func (s *stateStore) deleteL1(keys ...string) {
	s.mu.Lock()
	for _, k := range keys {
		delete(s.l1, k)
		delete(s.dirty, k)
	}
	s.mu.Unlock()
}

func (s *stateStore) evictL1Locked(nowMs int64) {
	for k, e := range s.l1 {
		if e.expiresMs > 0 && nowMs >= e.expiresMs {
			delete(s.l1, k)
		}
	}
	if len(s.l1) < maxL1Entries {
		return
	}
	var oldestKey string
	var oldestTs int64
	first := true
	for k, e := range s.l1 {
		if first || e.touchedMs < oldestTs {
			oldestKey, oldestTs, first = k, e.touchedMs, false
		}
	}
	if !first {
		delete(s.l1, oldestKey)
	}
}

// getMany fetches multiple keys: serves L1 hits immediately and issues at most
// ONE pluginsdk.KVGetMany RPC for all L1 misses.
func (s *stateStore) getMany(ctx context.Context, keys []string, defaultTTLs map[string]time.Duration) map[string][]byte {
	out := make(map[string][]byte, len(keys))
	if len(keys) == 0 {
		return out
	}
	var missing []string
	seenMissing := make(map[string]bool)
	for _, k := range keys {
		if k == "" {
			continue
		}
		if val, ok := s.getL1(k); ok {
			out[k] = val
			continue
		}
		if !seenMissing[k] {
			seenMissing[k] = true
			missing = append(missing, k)
		}
	}
	if len(missing) == 0 || s.host == nil || s.host.KV() == nil {
		return out
	}
	for chunk := range slices.Chunk(missing, protocol.KVBatchMaxKeys) {
		vals, err := pluginsdk.KVGetMany(ctx, s.host.KV(), Namespace, chunk)
		if err != nil || len(vals) != len(chunk) {
			continue
		}
		for i, kvVal := range vals {
			if !kvVal.Found {
				continue
			}
			k := chunk[i]
			ttl := defaultTTLs[k]
			if ttl <= 0 {
				ttl = time.Hour
			}
			s.putL1(k, kvVal.Value, ttl)
			out[k] = append([]byte(nil), kvVal.Value...)
		}
	}
	return out
}

// readBackendOnly reads directly from Host.KV without touching local L1.
func (s *stateStore) readBackendOnly(ctx context.Context, key string) ([]byte, bool) {
	if s.host == nil || s.host.KV() == nil {
		return nil, false
	}
	val, found, err := s.host.KV().Get(ctx, Namespace, key)
	if err != nil || !found {
		return nil, false
	}
	return append([]byte(nil), val...), true
}

// getFresh bypasses L1 and reads directly from Host.KV (used inside short cluster locks),
// falling back to L1 when host == nil.
func (s *stateStore) getFresh(ctx context.Context, key string, ttl time.Duration) ([]byte, bool) {
	if s.host == nil || s.host.KV() == nil {
		return s.getL1(key)
	}
	val, found, err := s.host.KV().Get(ctx, Namespace, key)
	if err != nil || !found {
		return nil, false
	}
	s.putL1(key, val, ttl)
	return append([]byte(nil), val...), true
}

// stageDirty updates L1 immediately and queues the item for the next 100ms / on-demand KVSetMany flush.
func (s *stateStore) stageDirty(key string, value []byte, ttl time.Duration) {
	if key == "" || len(value) > maxSingleKVBytes {
		return
	}
	cp := append([]byte(nil), value...)
	s.putL1(key, cp, ttl)
	if s.host == nil || s.host.KV() == nil {
		return
	}
	s.mu.Lock()
	s.dirty[key] = pluginsdk.KVItem{Key: key, Value: cp, TTL: ttl}
	s.mu.Unlock()
}

// writeNow writes items to L1 and immediately flushes them via pluginsdk.KVSetMany.
func (s *stateStore) writeNow(ctx context.Context, items ...pluginsdk.KVItem) error {
	if len(items) == 0 {
		return nil
	}
	valid := make([]pluginsdk.KVItem, 0, len(items))
	s.mu.Lock()
	for _, it := range items {
		if it.Key == "" || len(it.Value) > maxSingleKVBytes {
			continue
		}
		delete(s.dirty, it.Key)
		valid = append(valid, pluginsdk.KVItem{
			Key:   it.Key,
			Value: append([]byte(nil), it.Value...),
			TTL:   it.TTL,
		})
	}
	s.mu.Unlock()

	for _, it := range valid {
		s.putL1(it.Key, it.Value, it.TTL)
	}
	if s.host == nil || s.host.KV() == nil || len(valid) == 0 {
		return nil
	}
	return s.sendKVSetMany(ctx, valid)
}

// writeBackendOnly writes items directly to Host.KV without caching plaintext in local L1.
func (s *stateStore) writeBackendOnly(ctx context.Context, items ...pluginsdk.KVItem) error {
	if len(items) == 0 {
		return nil
	}
	valid := make([]pluginsdk.KVItem, 0, len(items))
	s.mu.Lock()
	for _, it := range items {
		if it.Key == "" || len(it.Value) > maxSingleKVBytes {
			continue
		}
		delete(s.l1, it.Key)
		delete(s.dirty, it.Key)
		valid = append(valid, pluginsdk.KVItem{
			Key:   it.Key,
			Value: append([]byte(nil), it.Value...),
			TTL:   it.TTL,
		})
	}
	s.mu.Unlock()

	if s.host == nil || s.host.KV() == nil || len(valid) == 0 {
		return nil
	}
	return s.sendKVSetMany(ctx, valid)
}

// deleteNow removes keys from dirty staging, local L1, and Host.KV immediately.
func (s *stateStore) deleteNow(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	valid := make([]string, 0, len(keys))
	s.mu.Lock()
	for _, k := range keys {
		if k == "" {
			continue
		}
		delete(s.dirty, k)
		valid = append(valid, k)
	}
	s.mu.Unlock()

	s.deleteL1(valid...)
	if s.host == nil || s.host.KV() == nil || len(valid) == 0 {
		return nil
	}
	var firstErr error
	for chunk := range slices.Chunk(valid, protocol.KVBatchMaxKeys) {
		if err := pluginsdk.KVDeleteMany(ctx, s.host.KV(), Namespace, chunk); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// flushDirty drains all staged dirty items and writes them with KVSetMany.
func (s *stateStore) flushDirty(ctx context.Context, extra ...pluginsdk.KVItem) error {
	s.mu.Lock()
	if len(s.dirty) == 0 && len(extra) == 0 {
		s.mu.Unlock()
		return nil
	}
	merged := make(map[string]pluginsdk.KVItem, len(s.dirty)+len(extra))
	for k, it := range s.dirty {
		merged[k] = it
	}
	clear(s.dirty)
	for _, it := range extra {
		if it.Key != "" && len(it.Value) <= maxSingleKVBytes {
			merged[it.Key] = it
		}
	}
	s.mu.Unlock()

	for _, it := range extra {
		if it.Key != "" && len(it.Value) <= maxSingleKVBytes {
			s.putL1(it.Key, it.Value, it.TTL)
		}
	}
	if s.host == nil || s.host.KV() == nil || len(merged) == 0 {
		return nil
	}
	batch := make([]pluginsdk.KVItem, 0, len(merged))
	for _, it := range merged {
		batch = append(batch, it)
	}
	return s.sendKVSetMany(ctx, batch)
}

func (s *stateStore) sendKVSetMany(ctx context.Context, items []pluginsdk.KVItem) error {
	// Respect both KVBatchMaxKeys (512) and KVBatchMaxBytes (3 MiB).
	var firstErr error
	var cur []pluginsdk.KVItem
	curBytes := 0
	flushChunk := func() {
		if len(cur) == 0 {
			return
		}
		if err := pluginsdk.KVSetMany(ctx, s.host.KV(), Namespace, cur); err != nil && firstErr == nil {
			firstErr = err
		}
		cur = cur[:0]
		curBytes = 0
	}
	for _, it := range items {
		itemSize := len(it.Key) + len(it.Value)
		if len(cur) >= protocol.KVBatchMaxKeys || (len(cur) > 0 && curBytes+itemSize > protocol.KVBatchMaxBytes) {
			flushChunk()
		}
		cur = append(cur, it)
		curBytes += itemSize
	}
	flushChunk()
	return firstErr
}

// publishState broadcasts one of the 4 permitted low-frequency L1 sync events.
func (s *stateStore) publishState(ctx context.Context, event, key string, value []byte, ttl time.Duration) {
	if s.host == nil {
		return
	}
	switch event {
	case BroadcastEventCookiesUpdated,
		BroadcastEventAffinityEvicted,
		BroadcastEventPoolSlotAssigned,
		BroadcastEventModelsETag,
		BroadcastEventThreadStateSync,
		BroadcastEventClientStateSync,
		BroadcastEventOwnerAuthAbort:
	default:
		return
	}
	// If value is too large for a single 64 KiB broadcast frame (e.g. a large reasoning cache),
	// broadcast an empty value so peer nodes invalidate their L1 entry and fetch fresh from Host.KV.
	bval := value
	if len(bval) > 32*1024 {
		bval = nil
	}
	payload, err := json.Marshal(broadcastMessage{
		Event: event,
		Key:   key,
		Value: bval,
		TTLMs: ttl.Milliseconds(),
	})
	if err != nil || len(payload) > pluginsdk.MaxBroadcastPayload {
		return
	}
	_ = s.host.Publish(ctx, BroadcastTopic, payload)
}

// handleBroadcast updates ONLY in-memory L1 state and NEVER calls Host.KV or Host.Publish.
func (s *stateStore) handleBroadcast(topic string, payload []byte) (event, key string, err error) {
	if topic != BroadcastTopic || len(payload) == 0 {
		return "", "", nil
	}
	var msg broadcastMessage
	if err := json.Unmarshal(payload, &msg); err != nil || msg.Key == "" {
		return "", "", nil
	}
	ttl := time.Duration(msg.TTLMs) * time.Millisecond
	if ttl <= 0 {
		ttl = time.Hour
	}
	if len(msg.Value) == 0 {
		s.deleteL1(msg.Key)
		return msg.Event, msg.Key, nil
	}
	s.putL1AndClearDirty(msg.Key, msg.Value, ttl)
	return msg.Event, msg.Key, nil
}

// tryAcquireLock acquires a cluster lock via Host.Locks(), or an in-process lock when host == nil.
func (s *stateStore) tryAcquireLock(ctx context.Context, name string, ttl time.Duration) (release func(context.Context), sdkLock *pluginsdk.Lock, ok bool) {
	if s.host != nil && s.host.Locks() != nil {
		lk, acquired, err := s.host.Locks().TryAcquire(ctx, name, ttl)
		if err != nil || !acquired || lk == nil {
			return nil, nil, false
		}
		return func(rctx context.Context) {
			_ = lk.Release(rctx)
		}, lk, true
	}

	nowMs := s.nowMs()
	s.localLocksMu.Lock()
	defer s.localLocksMu.Unlock()
	if exp, held := s.localLocks[name]; held && nowMs < exp {
		return nil, nil, false
	}
	expMs := nowMs + ttl.Milliseconds()
	s.localLocks[name] = expMs
	return func(context.Context) {
		s.localLocksMu.Lock()
		if s.localLocks[name] == expMs {
			delete(s.localLocks, name)
		}
		s.localLocksMu.Unlock()
	}, nil, true
}
