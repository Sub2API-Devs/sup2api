package telemetry

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

const (
	DefaultChatGPTBase    = "https://chatgpt.com"
	DefaultStatsigOTLPURL = "https://ab.chatgpt.com/otlp/v1/metrics"
	DefaultStatsigAPIURL  = "https://ab.chatgpt.com/v1/rgstr"

	defaultOTLPInterval         = 60 * time.Second
	defaultModelsInterval       = 270 * time.Second
	defaultStatsigInterval      = 10 * time.Minute
	defaultConfigBundleInterval = 15 * time.Minute
	defaultIdleTimeout          = 15 * time.Minute
	microBatchInterval          = 100 * time.Millisecond
	shutdownHardLimit           = 1500 * time.Millisecond
	accountsCheckTimeout        = 5 * time.Second
	fedRAMPHeaderName           = "x-openai-fedramp"
)

// Endpoints configures the upstream roots used by the telemetry engine.
type Endpoints struct {
	ChatGPT     string
	StatsigOTLP string
	StatsigAPI  string
}

// EngineConfig configures a multi-node telemetry and state Engine.
type EngineConfig struct {
	Host            pluginsdk.Host
	Endpoints       Endpoints
	OfficialVersion string
	Clock           func() time.Time
	NodeID          string

	// Optional timer overrides for deterministic tests (0 = official defaults).
	OTLPInterval         time.Duration
	ModelsInterval       time.Duration
	StatsigInterval      time.Duration
	ConfigBundleInterval time.Duration
	IdleTimeout          time.Duration
	OwnerLockTTL         time.Duration
	BootLockTTL          time.Duration
}

// PrepareInput supplies the per-request context to Engine.PrepareRequest.
type PrepareInput struct {
	AccountID             int64
	AccountType           string
	AccessToken           string
	ChatGPTAccountID      string
	InstallationID        string
	PlanType              string
	FedRAMP               bool
	ProxyURL              string
	UserAgent             string
	Originator            string
	TelemetryEnabled      bool
	Ephemeral             bool // true for console test requests (skips background telemetry)
	SessionPoolSize       int
	SessionTTLMinutes     int
	TurnPoolSize          int
	TurnTTLMinutes        int
	SynthesizedThreadUUID bool
	SynthesizedTurnUUID   bool
	PreferBorrow          bool
	ThreadOnlyPrev        bool
	LogicalThreadID       string
	LogicalSessionID      string
	RawClientThreadUUID   string
	RawClientTurnID       string
	TurnID                string
	RootTurnID            string
	ParentThreadID        string
	ParentTurnID          string
	ActiveTurnAnchor      string
	IsToolContinuation    bool
	IsSubagent            bool
	IsPrewarm             bool
	WebSocket             bool
	RequestKind           string
	PreviousResponseID    string
	Model                 string
	ReasoningEffort       string
	ReasoningSummary      string
	ServiceTier           string
	ThreadSource          string
	Subagent              string
	UserTurnDigests       []string
	TargetURL             string
	ExistingCookie        string
	Fetch                 func(ctx context.Context, req *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error)
}

// PrepareOutput returns the synchronized multi-node routing, cookie, pool,
// turn-state, lineage, and wire-observation correlation values for one request.
type PrepareOutput struct {
	CookieHeader         string
	CrossAccountFailover bool
	PoolDecision         PoolDecision
	TurnHistory          []string
	ReplayTurnState      string
	LookupPrevTurn       *ResponseLineage
	ObsHeaderValue       string
	WSObsMetaValue       string
	PlanType             string
}

type accountAuthSnapshot struct {
	AccessToken      string  `json:"access_token"`
	ChatGPTAccountID string  `json:"chatgpt_account_id,omitempty"`
	InstallationID   string  `json:"installation_id,omitempty"`
	FedRAMP          bool    `json:"fedramp,omitempty"`
	ProxyURL         string  `json:"proxy_url,omitempty"`
	ProxyFP          string  `json:"proxy_fp,omitempty"`
	Persona          Persona `json:"persona"`
}

func (a *accountAuthSnapshot) zero() {
	if a == nil {
		return
	}
	a.AccessToken = ""
	a.ChatGPTAccountID = ""
	a.ProxyURL = ""
}

type activeTurnRecord struct {
	AccountID          int64
	LogicalThreadID    string
	FinalThreadID      string
	SessionID          string
	TurnID             string
	RootTurnID         string
	ParentTurnID       string
	ParentThreadID     string
	Model              string
	ServiceTier        string
	Effort             string
	Summary            string
	ThreadSource       string
	RequestKind        string
	Subagent           string
	MultiAgentTurnKind string
	IsSubagent         bool
	IsPrewarm          bool
	IsFirstTurn        bool
	TelemetryEnabled   bool
	WireAccessToken    string
	Auth               accountAuthSnapshot
	CreatedAtMs        int64
	prev               *activeTurnRecord
}

func (r *activeTurnRecord) zeroAll() {
	for cur := r; cur != nil; {
		next := cur.prev
		cur.prev = nil
		cur.WireAccessToken = ""
		cur.Auth.zero()
		cur = next
	}
}

type savedAuthDigest struct {
	digest    [32]byte
	savedAtMs int64
}

type accountWorker struct {
	mu           sync.Mutex
	accountID    int64
	persona      Persona
	proxyFP      string
	installID    string
	lastWokenMs  int64
	holdingOwner bool
	ownerLock    *pluginsdk.Lock
	releaseOwner func(context.Context)
	stopKeep     context.CancelFunc
	keepCtx      context.Context
	// auth is ONLY populated while holdingOwner == true; zeroed immediately on lock loss/idle/401/Shutdown.
	auth           accountAuthSnapshot
	bootDispatched bool

	wakeCh  chan chan struct{}
	stopCh  chan struct{}
	stopped bool
}

// Engine coordinates multi-node Codex session/turn state, Cloudflare/LB cookies,
// reasoning backfill, and rust-v0.179.0 client & request telemetry.
type Engine struct {
	host            pluginsdk.Host
	store           *stateStore
	clock           func() time.Time
	nodeID          string
	officialVersion string

	chatgptBase  string
	chatgptHost  string
	statsigOTLP  string
	statsigRgstr string

	otlpInterval    time.Duration
	modelsInterval  time.Duration
	statsigInterval time.Duration
	bundleInterval  time.Duration
	idleTimeout     time.Duration
	ownerLockTTL    time.Duration
	bootLockTTL     time.Duration

	bgCtx        context.Context
	bgCancel     context.CancelFunc
	shuttingDown atomic.Bool
	// sendMu prevents ANY outbound HTTP / SendAccountRequest call from starting once Shutdown begins.
	sendMu sync.RWMutex

	workersOnce sync.Once
	wg          sync.WaitGroup
	obsCh       chan any // BridgeWireObservation or chan struct{} barrier
	asyncSendCh chan func(context.Context)

	poolMu sync.Mutex

	turnsMu sync.Mutex
	turns   map[string]*activeTurnRecord

	flushMu  sync.Mutex
	shardsMu sync.Mutex
	// shards maps accountID -> minEpoch -> *OtelMinuteShard (local node accumulator).
	shards      map[int64]map[int64]*OtelMinuteShard
	dirtyShards map[int64]map[int64]bool

	authMemoMu sync.Mutex
	// authMemo stores ONLY 32-byte SHA-256 digests of last-written cli:auth snapshots for write throttling (zero plaintext).
	authMemo map[int64]savedAuthDigest

	ownersMu sync.Mutex
	owners   map[int64]*accountWorker
}

// NewEngine creates a new telemetry Engine. It spawns NO background goroutines
// until real gateway traffic or bridge observations arrive.
func NewEngine(cfg EngineConfig) *Engine {
	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}
	chatgptBase, chatgptHost := normalizeChatGPTBase(cfg.Endpoints.ChatGPT)
	nodeID := strings.TrimSpace(cfg.NodeID)
	if cfg.Host != nil && strings.TrimSpace(cfg.Host.Info().NodeID) != "" {
		nodeID = strings.TrimSpace(cfg.Host.Info().NodeID)
	}
	if nodeID == "" {
		nodeID = "node-" + randomHex(4)
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())

	return &Engine{
		host:            cfg.Host,
		store:           newStateStore(cfg.Host, clock),
		clock:           clock,
		nodeID:          nodeID,
		officialVersion: cmp.Or(strings.TrimSpace(cfg.OfficialVersion), DefaultOfficialVersion),
		chatgptBase:     chatgptBase,
		chatgptHost:     chatgptHost,
		statsigOTLP:     FormatStatsigOTLPURL(cfg.Endpoints.StatsigOTLP),
		statsigRgstr:    FormatStatsigRgstrURL(cfg.Endpoints.StatsigAPI),
		otlpInterval:    cmp.Or(cfg.OTLPInterval, defaultOTLPInterval),
		modelsInterval:  cmp.Or(cfg.ModelsInterval, defaultModelsInterval),
		statsigInterval: cmp.Or(cfg.StatsigInterval, defaultStatsigInterval),
		bundleInterval:  cmp.Or(cfg.ConfigBundleInterval, defaultConfigBundleInterval),
		idleTimeout:     cmp.Or(cfg.IdleTimeout, defaultIdleTimeout),
		ownerLockTTL:    cmp.Or(cfg.OwnerLockTTL, LockTTLOwner),
		bootLockTTL:     cmp.Or(cfg.BootLockTTL, LockTTLBoot),
		bgCtx:           bgCtx,
		bgCancel:        bgCancel,
		obsCh:           make(chan any, 4096),
		asyncSendCh:     make(chan func(context.Context), 1024),
		turns:           make(map[string]*activeTurnRecord),
		shards:          make(map[int64]map[int64]*OtelMinuteShard),
		dirtyShards:     make(map[int64]map[int64]bool),
		authMemo:        make(map[int64]savedAuthDigest),
		owners:          make(map[int64]*accountWorker),
	}
}

func normalizeChatGPTBase(raw string) (base, host string) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		s = DefaultChatGPTBase
	}
	s = strings.TrimSuffix(s, "/backend-api")
	if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
		host = strings.ToLower(u.Hostname())
	} else {
		host = "chatgpt.com"
	}
	return s, host
}

func (e *Engine) chatgptURL(path string) string {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return e.chatgptBase + path
}

func (e *Engine) now() time.Time {
	return e.clock()
}

func (e *Engine) nowMs() int64 {
	return e.clock().UnixMilli()
}

func (e *Engine) ensureWorkersStarted() {
	if e.shuttingDown.Load() {
		return
	}
	e.workersOnce.Do(func() {
		e.wg.Add(3)
		go e.runObsWorker()
		go e.runAsyncSender()
		go e.runMicroBatchFlusher()
	})
}

// HandleBroadcast processes an incoming cluster broadcast on BroadcastTopic ("state.v1").
// It updates ONLY local in-memory L1 state synchronously and NEVER calls Host.KV or Host.Publish.
func (e *Engine) HandleBroadcast(_ context.Context, topic string, payload []byte) error {
	event, key, err := e.store.handleBroadcast(topic, payload)
	if err != nil || event == "" || e.shuttingDown.Load() {
		return err
	}
	switch event {
	case BroadcastEventModelsETag:
		if acctID, ok := parseClientStateAccountKey(key); ok {
			if e.isHoldingOwner(acctID) {
				e.enqueueAsyncSend(func(sctx context.Context) {
					auth, ok := e.refreshHeldOwnerAuthByID(sctx, acctID)
					if !ok || auth.AccessToken == "" {
						return
					}
					defer auth.zero()
					e.fetchModelsBackground(sctx, acctID, auth)
				})
			}
		}
	case BroadcastEventClientStateSync:
		if acctID, ok := parseClientAuthAccountKey(key); ok {
			e.clearAuthMemo(acctID)
			if e.isHoldingOwner(acctID) {
				e.enqueueAsyncSend(func(sctx context.Context) {
					_, _ = e.refreshHeldOwnerAuthByID(sctx, acctID)
				})
			}
		} else if acctID, ok := parseClientStateAccountKey(key); ok {
			if e.isHoldingOwner(acctID) {
				e.enqueueAsyncSend(func(sctx context.Context) {
					auth, _ := e.refreshHeldOwnerAuthByID(sctx, acctID)
					if auth.AccessToken == "" {
						e.yieldTokenlessOwner(acctID)
					}
				})
			} else {
				e.yieldTokenlessOwner(acctID)
			}
		}
	case BroadcastEventOwnerAuthAbort:
		if acctID, ok := parseOwnerAbortAccountKey(key); ok {
			e.abortLocalOwnerFromBroadcast(acctID)
		}
	}
	return nil
}

func parseClientStateAccountKey(key string) (int64, bool) {
	rawID, ok := strings.CutPrefix(key, "cli:state:")
	if !ok || rawID == "" {
		return 0, false
	}
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func parseClientAuthAccountKey(key string) (int64, bool) {
	rawID, ok := strings.CutPrefix(key, "cli:auth:")
	if !ok || rawID == "" {
		return 0, false
	}
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func (e *Engine) isHoldingOwner(accountID int64) bool {
	e.ownersMu.Lock()
	w := e.owners[accountID]
	e.ownersMu.Unlock()
	if w == nil {
		return false
	}
	w.mu.Lock()
	held := w.holdingOwner && !w.stopped
	w.mu.Unlock()
	return held
}

func (e *Engine) refreshHeldOwnerAuthByID(ctx context.Context, accountID int64) (accountAuthSnapshot, bool) {
	e.ownersMu.Lock()
	w := e.owners[accountID]
	e.ownersMu.Unlock()
	if w == nil {
		return accountAuthSnapshot{}, false
	}
	auth, _ := e.refreshHeldOwnerAuth(ctx, w)
	return auth, auth.AccessToken != ""
}

func (e *Engine) clearAuthMemo(accountID int64) {
	if accountID <= 0 {
		return
	}
	e.authMemoMu.Lock()
	delete(e.authMemo, accountID)
	e.authMemoMu.Unlock()
}

func (e *Engine) clearAllAuthMemo() {
	e.authMemoMu.Lock()
	clear(e.authMemo)
	e.authMemoMu.Unlock()
}

func (e *Engine) updateHeldOwnerAuth(accountID int64, snap accountAuthSnapshot) {
	if snap.AccessToken == "" {
		return
	}
	e.ownersMu.Lock()
	w := e.owners[accountID]
	e.ownersMu.Unlock()
	if w == nil {
		return
	}
	w.mu.Lock()
	if !w.stopped {
		w.persona = snap.Persona
		w.proxyFP = snap.ProxyFP
		w.installID = snap.InstallationID
		if w.holdingOwner {
			w.auth = snap
		}
	}
	w.mu.Unlock()
}

func parseOwnerAbortAccountKey(key string) (int64, bool) {
	rawID, ok := strings.CutPrefix(key, "cli:abort:")
	if !ok || rawID == "" {
		return 0, false
	}
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func (e *Engine) abortLocalOwnerFromBroadcast(accountID int64) {
	e.clearAuthMemo(accountID)
	e.store.deleteL1(keyClientAuth(accountID))
	e.ownersMu.Lock()
	w := e.owners[accountID]
	if w != nil {
		delete(e.owners, accountID)
	}
	e.ownersMu.Unlock()
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.stopKeep != nil {
		w.stopKeep()
		w.stopKeep = nil
	}
	w.keepCtx = nil
	rel := w.releaseOwner
	w.releaseOwner = nil
	w.ownerLock = nil
	w.holdingOwner = false
	w.bootDispatched = false
	w.auth.zero()
	if !w.stopped {
		w.stopped = true
		close(w.stopCh)
	}
	w.mu.Unlock()
	if rel != nil {
		e.enqueueAsyncSend(func(sctx context.Context) {
			rel(sctx)
		})
	}
}

func (e *Engine) yieldTokenlessOwner(accountID int64) {
	e.ownersMu.Lock()
	w := e.owners[accountID]
	e.ownersMu.Unlock()
	if w == nil {
		return
	}
	w.mu.Lock()
	shouldYield := w.holdingOwner && !w.stopped && w.auth.AccessToken == ""
	if shouldYield {
		rctx, cancel := context.WithTimeout(e.bgCtx, 2*time.Second)
		e.releaseOwnerLocked(rctx, w)
		cancel()
	}
	w.mu.Unlock()
}

// BroadcastHandler returns a pluginsdk.BroadcastFunc suitable for BroadcastMux.OnTopic(BroadcastTopic, ...).
func (e *Engine) BroadcastHandler() pluginsdk.BroadcastFunc {
	return func(ctx context.Context, b pluginsdk.Broadcast) error {
		return e.HandleBroadcast(ctx, b.Topic, b.Payload)
	}
}

// CookieHeaderForAccount returns the ChatGPT Cookie header (strictly empty for
// non-ChatGPT hosts such as ab.chatgpt.com) and the loopback ObsHeaderName value
// for auxiliary requests (BuildTestRequest, BuildQuotaRequest, resetcredits).
func (e *Engine) CookieHeaderForAccount(ctx context.Context, accountID int64, proxyURL, targetURL string) (cookieHdr, obsHdr string) {
	if accountID <= 0 {
		return "", ""
	}
	proxyFP := ProxyFingerprint(proxyURL)
	obsHdr = (ObsContext{AccountID: accountID, ProxyFP: proxyFP}).Encode()
	if !IsChatGPTCookieTarget(targetURL, e.chatgptHost) {
		return "", obsHdr
	}
	jar := e.loadCookieJar(ctx, accountID, proxyFP)
	return jar.HeaderValue(), obsHdr
}

// BackfillReasoning idempotently splices missing cached reasoning.encrypted_content
// blocks into a Responses JSON request body before their anchored assistant messages
// or function_call / custom_tool_call items.
func (e *Engine) BackfillReasoning(body []byte, accountID int64, logicalThreadID string) []byte {
	thr := strings.TrimSpace(logicalThreadID)
	if len(body) == 0 || accountID <= 0 || thr == "" {
		return body
	}
	key := keyReasoningCache(accountID, thr)
	raw, ok := e.store.getL1(key)
	if !ok && e.host != nil && e.host.KV() != nil && !e.shuttingDown.Load() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		fetched := e.store.getMany(ctx, []string{key}, map[string]time.Duration{key: TTLReasoningCache})
		cancel()
		raw, ok = fetched[key]
	}
	if !ok || len(raw) == 0 {
		return body
	}
	var cache ThreadReasoningCache
	if err := json.Unmarshal(raw, &cache); err != nil || len(cache.Entries) == 0 {
		return body
	}
	patched, changed := cache.ApplyBackfill(body)
	if !changed {
		return body
	}
	return patched
}

// PrecheckRequest checks cross-account failover ownership on a client-supplied
// canonical UUID thread ID (`thr:owner:<uuid36>`) and looks up any WebSocket
// `previous_response_id` continuation lineage (`resp:<acct_id>:<response_id>`)
// in a single batched `KVGetMany`, warming the L1 cache for `PrepareRequest`.
func (e *Engine) PrecheckRequest(
	ctx context.Context,
	accountID int64,
	rawClientThreadUUID, previousResponseID string,
) (crossAccountFailover bool, prevLineage *ResponseLineage) {
	if accountID <= 0 {
		return false, nil
	}
	kOwner, hasOwnerKey := keyThreadOwner(rawClientThreadUUID)
	var kPrevResp string
	if prev := strings.TrimSpace(previousResponseID); prev != "" {
		kPrevResp = keyResponseLineage(accountID, prev)
	}
	if !hasOwnerKey && kPrevResp == "" {
		return false, nil
	}

	keys := make([]string, 0, 2)
	ttls := make(map[string]time.Duration, 2)
	if hasOwnerKey {
		keys = append(keys, kOwner)
		ttls[kOwner] = TTLThreadOwner
	}
	if kPrevResp != "" {
		keys = append(keys, kPrevResp)
		ttls[kPrevResp] = TTLResponseLineage
	}
	fetched := e.store.getMany(ctx, keys, ttls)

	if hasOwnerKey {
		if rawOwner, found := fetched[kOwner]; found && len(rawOwner) > 0 {
			if ownerID, err := strconv.ParseInt(strings.TrimSpace(string(rawOwner)), 10, 64); err == nil && ownerID > 0 {
				if ownerID != accountID {
					crossAccountFailover = true
				}
			}
		} else {
			_ = e.store.writeNow(ctx, pluginsdk.KVItem{
				Key:   kOwner,
				Value: []byte(strconv.FormatInt(accountID, 10)),
				TTL:   TTLThreadOwner,
			})
		}
	}
	if kPrevResp != "" {
		if rawLin, ok := fetched[kPrevResp]; ok && len(rawLin) > 0 {
			var lin ResponseLineage
			if json.Unmarshal(rawLin, &lin) == nil && lin.ThreadID != "" {
				prevLineage = &lin
			}
		}
	}
	return crossAccountFailover, prevLineage
}

// PrepareRequest resolves multi-node shared cookies, cross-account failover isolation,
// SessionSlotPool & RootTurnPool assignment, sticky TurnState, WS previous_response_id
// lineage, synchronous cold-boot wham/accounts/check, and lazy telemetry activation.
func (e *Engine) PrepareRequest(ctx context.Context, in PrepareInput) (PrepareOutput, error) {
	var out PrepareOutput
	now := e.now()
	nowMs := now.UnixMilli()
	persona := ResolvePersona(in.UserAgent, in.Originator, e.officialVersion)
	proxyFP := ProxyFingerprint(in.ProxyURL)
	installID := cmp.Or(strings.TrimSpace(in.InstallationID), AccountInstallationID(in.AccountID))
	rawReqKind := strings.TrimSpace(in.RequestKind)
	isTestReq := in.Ephemeral || strings.EqualFold(rawReqKind, "test")

	if isTestReq {
		thrPassthrough := cmp.Or(strings.TrimSpace(in.LogicalThreadID), strings.TrimSpace(in.RawClientThreadUUID))
		sessPassthrough := cmp.Or(strings.TrimSpace(in.LogicalSessionID), thrPassthrough)
		turnPassthrough := strings.TrimSpace(in.TurnID)
		out.PoolDecision = PoolDecision{
			ThreadID:       thrPassthrough,
			SessionID:      sessPassthrough,
			ParentThreadID: strings.TrimSpace(in.ParentThreadID),
			TurnID:         turnPassthrough,
			RootTurnID:     strings.TrimSpace(in.RootTurnID),
			ParentTurnID:   strings.TrimSpace(in.ParentTurnID),
		}
		targetURL := cmp.Or(strings.TrimSpace(in.TargetURL), e.chatgptURL("/backend-api/codex/responses"))
		if in.AccountID > 0 && IsChatGPTCookieTarget(targetURL, e.chatgptHost) {
			jar := e.loadCookieJar(ctx, in.AccountID, proxyFP)
			out.CookieHeader = jar.MergedHeaderValue(in.ExistingCookie)
		}
		obsCtx := ObsContext{
			AccountID:       in.AccountID,
			ProxyFP:         proxyFP,
			ThreadID:        thrPassthrough,
			LogicalThreadID: thrPassthrough,
			TurnID:          turnPassthrough,
			RequestKind:     "test",
		}
		out.ObsHeaderValue = obsCtx.Encode()
		out.WSObsMetaValue = obsCtx.Encode()
		return out, nil
	}

	// 1. Batch-prefetch all L1 misses in a SINGLE KVGetMany RPC (never prefetch cli:auth into L1).
	kCookies := keyCookies(in.AccountID, proxyFP)
	kPool := keyPool(in.AccountID)
	kState := keyClientState(in.AccountID)
	kOwner, hasOwnerKey := keyThreadOwner(in.RawClientThreadUUID)
	logicalInput := cmp.Or(strings.TrimSpace(in.LogicalThreadID), strings.TrimSpace(in.RawClientThreadUUID))

	var kPrevResp string
	if prev := strings.TrimSpace(in.PreviousResponseID); prev != "" && in.AccountID > 0 {
		kPrevResp = keyResponseLineage(in.AccountID, prev)
	}
	var kReasoning, kPrefetchMeta string
	if logicalInput != "" && in.AccountID > 0 {
		kReasoning = keyReasoningCache(in.AccountID, logicalInput)
		kPrefetchMeta = keyThreadMeta(in.AccountID, logicalInput)
	}

	prefetchKeys := make([]string, 0, 9)
	ttls := make(map[string]time.Duration, 9)
	addPrefetch := func(k string, ttl time.Duration) {
		if k != "" && in.AccountID > 0 {
			prefetchKeys = append(prefetchKeys, k)
			ttls[k] = ttl
		}
	}
	addPrefetch(kCookies, TTLCookies)
	addPrefetch(kPool, TTLPool)
	if in.TelemetryEnabled && !in.Ephemeral {
		addPrefetch(kState, TTLClientState)
	}
	if hasOwnerKey && in.AccountID > 0 {
		prefetchKeys = append(prefetchKeys, kOwner)
		ttls[kOwner] = TTLThreadOwner
	}
	addPrefetch(kPrevResp, TTLResponseLineage)
	addPrefetch(kReasoning, TTLReasoningCache)
	addPrefetch(kPrefetchMeta, TTLThreadMeta)

	prefetched := e.store.getMany(ctx, prefetchKeys, ttls)

	// 2. Cross-account failover check on strictly validated 36-byte canonical client thread UUID.
	if hasOwnerKey && in.AccountID > 0 {
		rawOwner, found := prefetched[kOwner]
		if found && len(rawOwner) > 0 {
			if ownerID, err := strconv.ParseInt(strings.TrimSpace(string(rawOwner)), 10, 64); err == nil && ownerID > 0 {
				if ownerID != in.AccountID {
					out.CrossAccountFailover = true
				}
			}
		} else {
			_ = e.store.writeNow(ctx, pluginsdk.KVItem{
				Key:   kOwner,
				Value: []byte(strconv.FormatInt(in.AccountID, 10)),
				TTL:   TTLThreadOwner,
			})
		}
	}

	// 3. Lookup WS previous_response_id lineage if provided.
	if kPrevResp != "" {
		if rawLin, ok := prefetched[kPrevResp]; ok && len(rawLin) > 0 {
			var lin ResponseLineage
			if json.Unmarshal(rawLin, &lin) == nil && lin.ThreadID != "" {
				out.LookupPrevTurn = &lin
			}
		}
	}

	// 4. Deterministic SessionSlotPool & RootTurnPool resolution.
	poolCfg := NormalizePoolConfig(in.SessionPoolSize, in.SessionTTLMinutes, in.TurnPoolSize, in.TurnTTLMinutes)
	poolParams := poolResolveParams{
		Cfg:                   poolCfg,
		NowMs:                 nowMs,
		CrossAccountFailover:  out.CrossAccountFailover,
		SynthesizedThreadUUID: in.SynthesizedThreadUUID,
		SynthesizedTurnUUID:   in.SynthesizedTurnUUID,
		PreferBorrow:          in.PreferBorrow,
		ThreadOnlyPrev:        in.ThreadOnlyPrev,
		LogicalThreadID:       strings.TrimSpace(in.LogicalThreadID),
		LogicalSessionID:      strings.TrimSpace(in.LogicalSessionID),
		RawClientThreadUUID:   strings.TrimSpace(in.RawClientThreadUUID),
		RawClientTurnID:       strings.TrimSpace(in.RawClientTurnID),
		ParentThreadID:        strings.TrimSpace(in.ParentThreadID),
		TurnID:                strings.TrimSpace(in.TurnID),
		RootTurnID:            strings.TrimSpace(in.RootTurnID),
		ParentTurnID:          strings.TrimSpace(in.ParentTurnID),
		ActiveTurnAnchor:      strings.TrimSpace(in.ActiveTurnAnchor),
		IsToolContinuation:    in.IsToolContinuation,
		IsSubagent:            in.IsSubagent,
		IsPrewarm:             in.IsPrewarm,
		RequestKind:           strings.TrimSpace(in.RequestKind),
		ThreadSource:          strings.TrimSpace(in.ThreadSource),
		PrevLineage:           out.LookupPrevTurn,
	}
	out.PoolDecision = e.resolveAccountPools(ctx, in.AccountID, kPool, prefetched[kPool], poolParams)

	finalThreadID := cmp.Or(out.PoolDecision.ThreadID, logicalInput)
	finalSessionID := cmp.Or(out.PoolDecision.SessionID, finalThreadID)
	finalTurnID := out.PoolDecision.TurnID
	if !in.IsPrewarm && finalTurnID == "" {
		finalTurnID = strings.TrimSpace(in.TurnID)
	}
	logicalThreadID := cmp.Or(logicalInput, finalThreadID)
	if out.LookupPrevTurn != nil && out.LookupPrevTurn.LogicalThreadID != "" && logicalInput == "" {
		logicalThreadID = out.LookupPrevTurn.LogicalThreadID
	}
	effectiveSubagent := cmp.Or(out.PoolDecision.BorrowedSubagent, strings.TrimSpace(in.Subagent))
	effectiveIsSubagent := in.IsSubagent || effectiveSubagent != ""
	effectiveThreadSource := strings.TrimSpace(in.ThreadSource)
	if out.PoolDecision.BorrowedSubagent != "" && (effectiveThreadSource == "" || strings.EqualFold(effectiveThreadSource, "user")) {
		effectiveThreadSource = "subagent"
	}

	// 5. ThreadMeta (strictly isolated per logicalThreadID), TurnEpochs & ReplayTurnState.
	var meta ThreadMeta
	var kMeta string
	if in.AccountID > 0 && logicalThreadID != "" {
		kMeta = keyThreadMeta(in.AccountID, logicalThreadID)
		if kMeta == kPrefetchMeta {
			if rawMeta, ok := prefetched[kMeta]; ok && len(rawMeta) > 0 {
				_ = json.Unmarshal(rawMeta, &meta)
			}
		} else {
			metaMap := e.store.getMany(ctx, []string{kMeta}, map[string]time.Duration{kMeta: TTLThreadMeta})
			if rawMeta, ok := metaMap[kMeta]; ok && len(rawMeta) > 0 {
				_ = json.Unmarshal(rawMeta, &meta)
			}
		}
		// Guard against cross-node pub/sub lag on back-to-back tool-call continuations.
		if in.IsToolContinuation && (meta.TurnState == "" || meta.PendingTurn == nil) {
			if rawFresh, okFresh := e.store.getFresh(ctx, kMeta, TTLThreadMeta); okFresh && len(rawFresh) > 0 {
				_ = json.Unmarshal(rawFresh, &meta)
			}
		}
	}
	// If this is a tool-call continuation on a disguised client and ThreadMeta already tracks
	// the in-flight turn on logicalThreadID, preserve that exact turn lineage even if leading
	// synthetic context items shifted!
	if !in.PreferBorrow && !in.IsPrewarm && in.IsToolContinuation && in.SynthesizedTurnUUID && meta.LastTurnID != "" {
		finalTurnID = meta.LastTurnID
		out.PoolDecision.TurnID = meta.LastTurnID
		if meta.LastRootTurnID != "" {
			out.PoolDecision.RootTurnID = meta.LastRootTurnID
		}
		if meta.LastParentTurnID != "" {
			out.PoolDecision.ParentTurnID = meta.LastParentTurnID
		}
	}
	var effectivePrevForTurnState *ResponseLineage
	if out.LookupPrevTurn != nil && !out.LookupPrevTurn.IsPrewarm && out.LookupPrevTurn.TurnID != "" &&
		!in.ThreadOnlyPrev && strings.EqualFold(finalTurnID, out.LookupPrevTurn.TurnID) {
		effectivePrevForTurnState = out.LookupPrevTurn
	}
	reqKind := strings.TrimSpace(in.RequestKind)
	if in.IsPrewarm && reqKind == "" {
		reqKind = "prewarm"
	}
	isAuxHelper := in.PreferBorrow || strings.EqualFold(reqKind, "thread_title") || strings.EqualFold(effectiveThreadSource, "thread_title")
	if !isAuxHelper {
		out.ReplayTurnState = computeReplayTurnState(in, meta, effectivePrevForTurnState)
	}
	var supersededPending *PendingTurnAggregate
	var multiAgentTurnKind string
	isFirstTurn := false
	if !isAuxHelper {
		isContinuation := in.IsToolContinuation || effectivePrevForTurnState != nil
		if !isContinuation &&
			meta.ActiveTurnAnchor != "" && in.ActiveTurnAnchor != "" && meta.ActiveTurnAnchor != in.ActiveTurnAnchor {
			meta.TurnState = ""
		}
		if !in.IsPrewarm && meta.PendingTurn != nil && meta.PendingTurn.TurnID != "" &&
			finalTurnID != "" && !strings.EqualFold(meta.PendingTurn.TurnID, finalTurnID) {
			supersededPending = meta.PendingTurn
			meta.PendingTurn = nil
		}
		isFirstTurn = meta.TurnCount == 0 && !isContinuation
		if !in.IsPrewarm && !isContinuation {
			meta.TurnCount++
			if isMultiAgentSpawnSource(effectiveSubagent, effectiveThreadSource, effectiveIsSubagent) {
				if isFirstTurn {
					multiAgentTurnKind = "initial"
				} else {
					multiAgentTurnKind = "follow_up"
				}
			}
		}
		if !in.IsPrewarm && finalTurnID != "" {
			meta.TurnEpochs, out.TurnHistory = syncTurnEpochs(
				meta.TurnEpochs,
				in.UserTurnDigests,
				finalTurnID,
				strings.TrimSpace(in.PreviousResponseID) != "",
				isContinuation,
			)
		}
		if in.ActiveTurnAnchor != "" {
			meta.ActiveTurnAnchor = in.ActiveTurnAnchor
		}
		meta.LastSessionID = finalSessionID
		meta.LastTurnID = finalTurnID
		meta.LastRootTurnID = out.PoolDecision.RootTurnID
		meta.LastParentTurnID = out.PoolDecision.ParentTurnID
		meta.LastIsPrewarm = in.IsPrewarm
		meta.LastModel = strings.TrimSpace(in.Model)
		meta.LastServiceTier = strings.TrimSpace(in.ServiceTier)
		meta.LastEffort = strings.TrimSpace(in.ReasoningEffort)
		meta.LastSummary = strings.TrimSpace(in.ReasoningSummary)
		meta.LastThreadSource = effectiveThreadSource
		meta.LastRequestKind = reqKind
		meta.LastSubagent = effectiveSubagent
		meta.LastIsSubagent = effectiveIsSubagent
		meta.LastParentThread = out.PoolDecision.ParentThreadID
		meta.UpdatedAtMs = nowMs
		if kMeta != "" {
			if b, err := json.Marshal(meta); err == nil {
				e.store.stageDirty(kMeta, b, TTLThreadMeta)
			}
		}
	}

	// 6. Cookie header & loopback observation context values.
	targetURL := cmp.Or(strings.TrimSpace(in.TargetURL), e.chatgptURL("/backend-api/codex/responses"))
	if in.AccountID > 0 && IsChatGPTCookieTarget(targetURL, e.chatgptHost) {
		jar := e.decodeOrLoadCookieJar(ctx, in.AccountID, proxyFP, prefetched[kCookies])
		out.CookieHeader = jar.MergedHeaderValue(in.ExistingCookie)
	}
	obsCtx := ObsContext{
		AccountID:       in.AccountID,
		ProxyFP:         proxyFP,
		ThreadID:        finalThreadID,
		LogicalThreadID: logicalThreadID,
		TurnID:          finalTurnID,
		RequestKind:     reqKind,
	}
	out.ObsHeaderValue = obsCtx.Encode()
	out.WSObsMetaValue = obsCtx.Encode()

	authSnap := accountAuthSnapshot{
		AccessToken:      strings.TrimSpace(in.AccessToken),
		ChatGPTAccountID: strings.TrimSpace(in.ChatGPTAccountID),
		InstallationID:   installID,
		FedRAMP:          in.FedRAMP,
		ProxyURL:         strings.TrimSpace(in.ProxyURL),
		ProxyFP:          proxyFP,
		Persona:          persona,
	}

	// Register short-lived active turn record on THIS node so turn_done on THIS node
	// knows logicalThreadID (for thr:rs) and can emit codex_turn_event without cross-node token storage.
	var rec *activeTurnRecord
	if in.AccountID > 0 && finalThreadID != "" {
		rec = &activeTurnRecord{
			AccountID:          in.AccountID,
			LogicalThreadID:    logicalThreadID,
			FinalThreadID:      finalThreadID,
			SessionID:          finalSessionID,
			TurnID:             finalTurnID,
			RootTurnID:         out.PoolDecision.RootTurnID,
			ParentTurnID:       out.PoolDecision.ParentTurnID,
			ParentThreadID:     out.PoolDecision.ParentThreadID,
			Model:              strings.TrimSpace(in.Model),
			ServiceTier:        strings.TrimSpace(in.ServiceTier),
			Effort:             strings.TrimSpace(in.ReasoningEffort),
			Summary:            strings.TrimSpace(in.ReasoningSummary),
			ThreadSource:       effectiveThreadSource,
			RequestKind:        reqKind,
			Subagent:           effectiveSubagent,
			MultiAgentTurnKind: multiAgentTurnKind,
			IsSubagent:         effectiveIsSubagent,
			IsPrewarm:          in.IsPrewarm,
			IsFirstTurn:        isFirstTurn,
			TelemetryEnabled:   in.TelemetryEnabled && !in.Ephemeral,
			WireAccessToken:    authSnap.AccessToken,
			CreatedAtMs:        nowMs,
		}
		if rec.TelemetryEnabled {
			rec.Auth = authSnap
		}
		e.storeTurnRecord(rec)
	}

	// 7. Client-level & thread-level telemetry when TelemetryEnabled && !Ephemeral.
	if !in.TelemetryEnabled || in.Ephemeral || in.AccountID <= 0 || authSnap.AccessToken == "" || e.shuttingDown.Load() {
		return out, nil
	}

	e.ensureWorkersStarted()

	var cliState ClientState
	if rawSt, ok := prefetched[kState]; ok && len(rawSt) > 0 {
		_ = json.Unmarshal(rawSt, &cliState)
	}
	if cliState.PlanType == "" && strings.TrimSpace(in.PlanType) != "" {
		cliState.PlanType = strings.ToLower(strings.TrimSpace(in.PlanType))
	}

	curTokHash := tokenShortHash(authSnap.AccessToken)
	isRetiredTok := curTokHash != "" && slices.Contains(cliState.RetiredTokenHashes, curTokHash)
	isWSFrozenCont := in.WebSocket && (strings.TrimSpace(in.PreviousResponseID) != "" || out.LookupPrevTurn != nil) && cliState.BootedAtMs > 0
	effAuth := authSnap
	if isRetiredTok || isWSFrozenCont {
		if ownerAuth, ok := e.ownerAuthSnapshot(in.AccountID); ok && ownerAuth.AccessToken != "" {
			effAuth = ownerAuth
			if rec != nil && rec.TelemetryEnabled {
				e.turnsMu.Lock()
				rec.Auth = ownerAuth
				e.turnsMu.Unlock()
			}
		}
	}

	// 7a. Synchronous preflight GET /backend-api/wham/accounts/check via in.Fetch (zero audit logs!)
	if nowMs >= cliState.AccountsCheckDueMs && in.Fetch != nil {
		authRejected := e.runAccountsCheckPreflight(ctx, in, effAuth, &cliState, now)
		// Re-read cookies in case accounts/check returned Set-Cookie!
		if IsChatGPTCookieTarget(targetURL, e.chatgptHost) {
			jar := e.loadCookieJar(ctx, in.AccountID, proxyFP)
			out.CookieHeader = jar.MergedHeaderValue(in.ExistingCookie)
		}
		if authRejected {
			return out, nil
		}
		isRetiredTok = curTokHash != "" && slices.Contains(cliState.RetiredTokenHashes, curTokHash)
	}
	out.PlanType = cliState.PlanType

	// 7b. Refresh last_active_ms (throttled to every 20s), guard against stale WS token writeback, and wake owner/standby worker.
	stateDirty := false
	if cliState.BootedAtMs == 0 {
		cliState.BootedAtMs = nowMs
		stateDirty = true
	}
	if nowMs-cliState.LastActiveMs >= activeWriteStep || cliState.LastActiveMs == 0 {
		cliState.LastActiveMs = nowMs
		stateDirty = true
	}
	if !isRetiredTok && !isWSFrozenCont && curTokHash != "" && cliState.LastTokenHash != curTokHash {
		if cliState.LastTokenHash != "" {
			cliState.RetiredTokenHashes = appendRetiredTokenHash(cliState.RetiredTokenHashes, cliState.LastTokenHash)
		}
		cliState.LastTokenHash = curTokHash
		stateDirty = true
	}
	if stateDirty {
		e.saveClientState(ctx, in.AccountID, &cliState)
	}

	if isRetiredTok || isWSFrozenCont {
		if stateDirty {
			e.touchClientAuthTTL(ctx, in.AccountID)
		}
		e.wakeOrUpdateOwner(ctx, in.AccountID, accountAuthSnapshot{
			InstallationID: installID,
			ProxyFP:        proxyFP,
			Persona:        persona,
		}, cliState)
	} else {
		if e.shouldSaveClientAuth(in.AccountID, authSnap, stateDirty, nowMs) {
			effAuth = e.saveClientAuth(ctx, in.AccountID, authSnap, &cliState, nowMs)
		}
		e.wakeOrUpdateOwner(ctx, in.AccountID, effAuth, cliState)
	}

	// 7c. Flush any abandoned intermediate PendingTurn when a brand-new user turn superseded it.
	if supersededPending != nil {
		e.emitSupersededPendingTurn(in.AccountID, finalThreadID, supersededPending, effAuth, nowMs)
	}

	// 7d. Record multi-agent spawned & turn-started OTLP counters when a spawned subagent begins a turn.
	if multiAgentTurnKind != "" {
		e.recordShardMutation(in.AccountID, now, func(sh *OtelMinuteShard) {
			if multiAgentTurnKind == "initial" {
				sh.RecordMultiAgentSpawned(persona, now.UnixNano())
			}
			sh.RecordMultiAgentTurnLifecycle(persona, multiAgentTurnKind, "started", "", "", now.UnixNano())
		})
	}

	// 7e. Single-fire codex_thread_initialized per outbound (account_id, final_thread_id).
	if !in.IsPrewarm && !strings.EqualFold(reqKind, "memory") && !strings.EqualFold(reqKind, "thread_title") && finalThreadID != "" {
		if _, alreadyInit := e.store.getL1(keyThreadInit(in.AccountID, finalThreadID)); !alreadyInit {
			e.maybeEmitThreadInitialized(
				ctx,
				in.AccountID,
				finalThreadID,
				finalSessionID,
				in.Model,
				effectiveThreadSource,
				out.PoolDecision.ParentThreadID,
				effectiveSubagent,
				effectiveIsSubagent,
				effAuth,
				now,
			)
		}
	}

	return out, nil
}

// SyncActiveTurn updates the post-rewrite model, service_tier, reasoning effort/summary,
// and request_kind on the active turn record and local L1 ThreadMeta after buildUpstreamBody.
func (e *Engine) SyncActiveTurn(accountID int64, logicalThreadID, finalThreadID, finalTurnID, model, serviceTier, effort, summary, reqKind string) {
	metaThreadID := cmp.Or(strings.TrimSpace(logicalThreadID), strings.TrimSpace(finalThreadID))
	if accountID <= 0 || metaThreadID == "" {
		return
	}
	e.turnsMu.Lock()
	var rec *activeTurnRecord
	if finalTurnID != "" {
		rec = e.turns[turnRecordKey(accountID, metaThreadID, finalTurnID)]
		if rec == nil && finalThreadID != "" && finalThreadID != metaThreadID {
			rec = e.turns[turnRecordKey(accountID, finalThreadID, finalTurnID)]
		}
	}
	if rec == nil {
		rec = e.turns[turnRecordKey(accountID, metaThreadID, "")]
	}
	if rec != nil {
		if m := strings.TrimSpace(model); m != "" {
			rec.Model = m
		}
		if st := strings.TrimSpace(serviceTier); st != "" {
			rec.ServiceTier = st
		}
		rec.Effort = strings.TrimSpace(effort)
		rec.Summary = strings.TrimSpace(summary)
		if rk := strings.TrimSpace(reqKind); rk != "" {
			rec.RequestKind = rk
		}
	}
	e.turnsMu.Unlock()

	if strings.EqualFold(strings.TrimSpace(reqKind), "thread_title") {
		return
	}
	kMeta := keyThreadMeta(accountID, metaThreadID)
	if raw, ok := e.store.getL1(kMeta); ok && len(raw) > 0 {
		var meta ThreadMeta
		if json.Unmarshal(raw, &meta) == nil {
			if m := strings.TrimSpace(model); m != "" {
				meta.LastModel = m
			}
			if st := strings.TrimSpace(serviceTier); st != "" {
				meta.LastServiceTier = st
			}
			meta.LastEffort = strings.TrimSpace(effort)
			meta.LastSummary = strings.TrimSpace(summary)
			if rk := strings.TrimSpace(reqKind); rk != "" {
				meta.LastRequestKind = rk
			}
			if b, err := json.Marshal(meta); err == nil {
				e.store.stageDirty(kMeta, b, TTLThreadMeta)
			}
		}
	}
}

const maxTurnEpochsPerThread = 64

func isMultiAgentSpawnSource(subagent, threadSource string, isSubagent bool) bool {
	s := strings.ToLower(strings.TrimSpace(subagent))
	switch s {
	case "collab_spawn", "thread_spawn":
		return true
	case "review", "compact", "guardian", "memory_consolidation":
		return false
	default:
		return isSubagent && strings.EqualFold(strings.TrimSpace(threadSource), "subagent")
	}
}

func syncTurnEpochs(
	epochs []TurnEpoch,
	userDigests []string,
	finalTurnID string,
	isIncrementalWS bool,
	isContinuation bool,
) (updated []TurnEpoch, history []string) {
	if finalTurnID == "" {
		return epochs, nil
	}
	if isIncrementalWS {
		var curDigest string
		if len(userDigests) > 0 {
			curDigest = userDigests[len(userDigests)-1]
		}
		out := slices.Clone(epochs)
		if len(out) > 0 && (isContinuation || strings.EqualFold(out[len(out)-1].TurnID, finalTurnID)) {
			out[len(out)-1].TurnID = finalTurnID
			if curDigest != "" && out[len(out)-1].AnchorDigest == "" {
				out[len(out)-1].AnchorDigest = curDigest
			}
		} else {
			out = append(out, TurnEpoch{TurnID: finalTurnID, AnchorDigest: curDigest})
		}
		if len(out) > maxTurnEpochsPerThread {
			out = out[len(out)-maxTurnEpochsPerThread:]
		}
		return out, []string{finalTurnID}
	}

	n := len(userDigests)
	if n == 0 {
		return epochs, []string{finalTurnID}
	}

	history = make([]string, n)
	for k := 0; k < n-1; k++ {
		want := userDigests[k]
		if k < len(epochs) && (epochs[k].AnchorDigest == want || epochs[k].AnchorDigest == "") && epochs[k].TurnID != "" {
			history[k] = epochs[k].TurnID
			continue
		}
		if want != "" {
			for i := len(epochs) - 1; i >= 0; i-- {
				if epochs[i].AnchorDigest == want && epochs[i].TurnID != "" {
					history[k] = epochs[i].TurnID
					break
				}
			}
		}
	}
	history[n-1] = finalTurnID

	// Reconcile stored TurnEpochs against current full-history userDigests (handling /clear, /rewind, edit, or front compaction).
	startOffset := -1
	if len(epochs) > 0 && userDigests[0] != "" {
		for i := range epochs {
			if epochs[i].AnchorDigest == userDigests[0] {
				startOffset = i
				break
			}
		}
	}
	if startOffset < 0 {
		updated = make([]TurnEpoch, n)
		for k := range n {
			updated[k] = TurnEpoch{TurnID: history[k], AnchorDigest: userDigests[k]}
		}
	} else {
		prefix := slices.Clone(epochs[:startOffset])
		tail := make([]TurnEpoch, n)
		for k := range n {
			tid := history[k]
			if k < n-1 && tid == "" && startOffset+k < len(epochs) && epochs[startOffset+k].AnchorDigest == userDigests[k] {
				tid = epochs[startOffset+k].TurnID
				history[k] = tid
			}
			tail[k] = TurnEpoch{TurnID: tid, AnchorDigest: userDigests[k]}
		}
		updated = append(prefix, tail...)
	}
	if len(updated) > maxTurnEpochsPerThread {
		updated = updated[len(updated)-maxTurnEpochsPerThread:]
	}
	return updated, history
}

func computeReplayTurnState(in PrepareInput, meta ThreadMeta, prevLin *ResponseLineage) string {
	if prevLin != nil && prevLin.TurnState != "" {
		return prevLin.TurnState
	}
	if !in.IsToolContinuation || meta.TurnState == "" {
		return ""
	}
	return meta.TurnState
}

func (e *Engine) resolveAccountPools(
	ctx context.Context,
	accountID int64,
	kPool string,
	cachedRaw []byte,
	params poolResolveParams,
) PoolDecision {
	if accountID <= 0 || (params.Cfg.SessionPoolSize == 0 && params.Cfg.TurnPoolSize == 0) {
		var empty AccountPoolState
		d, _ := empty.Resolve(params)
		return d
	}

	e.poolMu.Lock()
	defer e.poolMu.Unlock()

	baseRaw, okL1 := e.store.getL1(kPool)
	if !okL1 || len(baseRaw) == 0 {
		baseRaw = cachedRaw
	}

	var l1State AccountPoolState
	if len(baseRaw) > 0 {
		_ = json.Unmarshal(baseRaw, &l1State)
	}
	satisfiedFromL1 := l1State.CanSatisfyFromL1(params)
	if satisfiedFromL1 {
		decision, dirty := l1State.Resolve(params)
		encoded := l1State.MarshalBounded()
		if !dirty || e.host == nil || e.host.KV() == nil {
			e.store.putL1AndClearDirty(kPool, encoded, TTLPool)
			return decision
		}
		// Throttled (>=30s) IdleDeadlineMs refresh: commit via CAS below so we never blind-overwrite peer slots.
	}

	if e.host == nil || e.host.KV() == nil {
		decision, _ := l1State.Resolve(params)
		e.store.putL1AndClearDirty(kPool, l1State.MarshalBounded(), TTLPool)
		return decision
	}

	kv := e.host.KV()
	curRaw := baseRaw
	curFound := len(curRaw) > 0
	if curFound && len(curRaw) > maxSingleKVBytes {
		curRaw, curFound = e.store.readBackendOnly(ctx, kPool)
	}

	var lastDecision PoolDecision
	var lastEncoded []byte
	for range 12 {
		var state AccountPoolState
		if curFound && len(curRaw) > 0 {
			_ = json.Unmarshal(curRaw, &state)
		}
		decision, dirty := state.Resolve(params)
		encoded := state.MarshalBounded()
		lastDecision, lastEncoded = decision, encoded
		if !dirty {
			e.store.putL1AndClearDirty(kPool, encoded, TTLPool)
			return decision
		}
		if curFound && len(curRaw) > maxSingleKVBytes {
			_ = e.store.writeNow(ctx, pluginsdk.KVItem{Key: kPool, Value: encoded, TTL: TTLPool})
			if decision.SessionSlotNew || decision.TurnSlotNew || !satisfiedFromL1 {
				e.store.publishState(ctx, BroadcastEventPoolSlotAssigned, kPool, encoded, TTLPool)
			}
			return decision
		}
		res, err := pluginsdk.KVCompareAndSwap(ctx, kv, Namespace, kPool, pluginsdk.KVCASRequest{
			ExpectFound: curFound,
			Expect:      curRaw,
			Value:       encoded,
			TTL:         TTLPool,
		})
		if errors.Is(err, pluginsdk.ErrKVCASUnsupported) {
			_ = e.store.writeNow(ctx, pluginsdk.KVItem{Key: kPool, Value: encoded, TTL: TTLPool})
			if decision.SessionSlotNew || decision.TurnSlotNew || !satisfiedFromL1 {
				e.store.publishState(ctx, BroadcastEventPoolSlotAssigned, kPool, encoded, TTLPool)
			}
			return decision
		}
		if err != nil {
			e.store.putL1(kPool, encoded, TTLPool)
			return decision
		}
		if res.Swapped {
			e.store.putL1AndClearDirty(kPool, encoded, TTLPool)
			if decision.SessionSlotNew || decision.TurnSlotNew || !satisfiedFromL1 {
				e.store.publishState(ctx, BroadcastEventPoolSlotAssigned, kPool, encoded, TTLPool)
			}
			return decision
		}
		curFound = res.Found && len(res.Current) > 0
		curRaw = res.Current
	}

	e.store.putL1(kPool, lastEncoded, TTLPool)
	return lastDecision
}

func (e *Engine) runAccountsCheckPreflight(
	ctx context.Context,
	in PrepareInput,
	auth accountAuthSnapshot,
	cliState *ClientState,
	now time.Time,
) bool {
	release, _, ok := e.store.tryAcquireLock(ctx, lockNameBoot(in.AccountID), e.bootLockTTL)
	if !ok {
		// Another concurrent cold-start request holds the boot lock; wait (bounded by
		// accountsCheckTimeout / ctx) for it to finish so we observe its Set-Cookie and PlanType.
		waitCtx, waitCancel := context.WithTimeout(ctx, accountsCheckTimeout)
		defer waitCancel()
		kState := keyClientState(in.AccountID)
		for range 100 {
			if raw, found := e.store.getFresh(waitCtx, kState, TTLClientState); found && len(raw) > 0 {
				_ = json.Unmarshal(raw, cliState)
				if e.nowMs() < cliState.AccountsCheckDueMs {
					return false
				}
			}
			var got bool
			release, _, got = e.store.tryAcquireLock(waitCtx, lockNameBoot(in.AccountID), e.bootLockTTL)
			if got {
				break
			}
			if !sleepWithContext(waitCtx, 10*time.Millisecond) {
				return false
			}
		}
		if release == nil {
			return false
		}
	}
	defer release(ctx)

	kState := keyClientState(in.AccountID)
	if raw, found := e.store.getFresh(ctx, kState, TTLClientState); found && len(raw) > 0 {
		_ = json.Unmarshal(raw, cliState)
		if now.UnixMilli() < cliState.AccountsCheckDueMs {
			return false
		}
	}

	targetURL := e.chatgptURL("/backend-api/wham/accounts/check")
	headers := map[string]string{
		"user-agent":    auth.Persona.WhamUserAgent,
		"authorization": "Bearer " + auth.AccessToken,
		"accept":        "*/*",
		ObsHeaderName:   (ObsContext{AccountID: in.AccountID, ProxyFP: auth.ProxyFP, RequestKind: "accounts_check"}).Encode(),
	}
	if auth.ChatGPTAccountID != "" {
		headers["chatgpt-account-id"] = auth.ChatGPTAccountID
	}
	if auth.FedRAMP {
		headers[fedRAMPHeaderName] = "true"
	}
	if IsChatGPTCookieTarget(targetURL, e.chatgptHost) {
		if cookieVal := e.loadCookieJar(ctx, in.AccountID, auth.ProxyFP).HeaderValue(); cookieVal != "" {
			headers["cookie"] = cookieVal
		}
	}

	fctx, cancel := context.WithTimeout(ctx, accountsCheckTimeout)
	resp, err := in.Fetch(fctx, &pluginv1.ExecutionHTTPRequest{
		Method:  http.MethodGet,
		Url:     targetURL,
		Headers: headers,
	})
	cancel()

	nowMs := e.nowMs()
	// Schedule next accounts/check in random [30m, 60m] window even on transient error so we never block Execute repeatedly.
	cliState.AccountsCheckDueMs = nowMs + randomJitterMs(30*time.Minute, 60*time.Minute)

	if err == nil && resp != nil {
		var setCookies []string
		for k, hv := range resp.GetHeaders() {
			if strings.EqualFold(k, "set-cookie") && strings.TrimSpace(hv) != "" {
				setCookies = append(setCookies, hv)
			}
		}
		if len(setCookies) > 0 && IsChatGPTCookieTarget(targetURL, e.chatgptHost) {
			e.applyCookieUpdates(ctx, in.AccountID, auth.ProxyFP, setCookies, e.now())
		}
		if resp.GetStatus() >= 200 && resp.GetStatus() < 300 {
			if pt := ParseAccountsCheckPlanType(resp.GetBody(), auth.ChatGPTAccountID); pt != "" {
				cliState.PlanType = pt
			}
		} else if resp.GetStatus() >= 400 {
			e.evictCookieAffinity(ctx, in.AccountID, auth.ProxyFP, e.now())
			if e.checkAuthRejected(ctx, in.AccountID, auth.AccessToken, resp) {
				return true
			}
		}
	}

	cliState.LastActiveMs = nowMs
	if cliState.BootedAtMs == 0 {
		cliState.BootedAtMs = nowMs
	}
	if b, merr := json.Marshal(cliState); merr == nil {
		_ = e.store.writeNow(ctx, pluginsdk.KVItem{Key: kState, Value: b, TTL: TTLClientState})
	}
	return false
}

func (e *Engine) maybeEmitThreadInitialized(
	ctx context.Context,
	accountID int64,
	threadID, sessionID, model, threadSource, parentThreadID, subagent string,
	isSubagent bool,
	auth accountAuthSnapshot,
	now time.Time,
) {
	lockName := lockNameThreadInit(accountID, threadID)
	release, _, ok := e.store.tryAcquireLock(ctx, lockName, LockTTLThreadInit)
	if !ok {
		return
	}
	defer release(ctx)

	kInit := keyThreadInit(accountID, threadID)
	if _, found := e.store.getL1(kInit); found {
		return
	}
	if raw, found := e.store.readBackendOnly(ctx, kInit); found && len(raw) > 0 {
		e.store.putL1(kInit, raw, TTLThreadMeta)
		return
	}
	marker := []byte("1")
	_ = e.store.writeNow(ctx, pluginsdk.KVItem{Key: kInit, Value: marker, TTL: TTLThreadMeta})
	e.store.publishState(ctx, BroadcastEventThreadStateSync, kInit, marker, TTLThreadMeta)

	// Record codex.thread.started counter into current minute shard.
	e.recordShardMutation(accountID, now, func(sh *OtelMinuteShard) {
		sh.AddCounter("codex.thread.started", 1, SessionMetricTags(auth.Persona, model), now.UnixNano())
	})

	payload, err := BuildThreadInitializedPayload(
		auth.Persona,
		threadID,
		sessionID,
		model,
		threadSource,
		parentThreadID,
		subagent,
		isSubagent,
		uint64(max(now.Unix(), 0)),
	)
	if err != nil {
		return
	}
	authCopy := auth
	e.enqueueAsyncSend(func(sctx context.Context) {
		defer authCopy.zero()
		_, _ = e.postAnalyticsEvents(sctx, accountID, authCopy, payload)
	})
}

// ---------------------------------------------------------------- Cookie helpers

func (e *Engine) loadCookieJar(ctx context.Context, accountID int64, proxyFP string) CookieJar {
	k := keyCookies(accountID, proxyFP)
	m := e.store.getMany(ctx, []string{k}, map[string]time.Duration{k: TTLCookies})
	return e.decodeOrLoadCookieJar(ctx, accountID, proxyFP, m[k])
}

func (e *Engine) decodeOrLoadCookieJar(_ context.Context, _ int64, _ string, raw []byte) CookieJar {
	var jar CookieJar
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &jar)
	}
	return jar
}

func (e *Engine) applyCookieUpdates(ctx context.Context, accountID int64, proxyFP string, setCookies []string, now time.Time) {
	if accountID <= 0 || len(setCookies) == 0 {
		return
	}
	if e.host == nil || e.host.KV() == nil {
		e.applyCookieUpdatesL1Fast(accountID, proxyFP, setCookies, now)
		return
	}
	k := keyCookies(accountID, proxyFP)
	var jar CookieJar
	if raw, ok := e.store.readBackendOnly(ctx, k); ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &jar)
	}
	if !jar.ApplySetCookies(setCookies, now) {
		return
	}
	b, err := json.Marshal(jar)
	if err != nil {
		return
	}
	_ = e.store.writeNow(ctx, pluginsdk.KVItem{Key: k, Value: b, TTL: TTLCookies})
	e.store.publishState(ctx, BroadcastEventCookiesUpdated, k, b, TTLCookies)
}

func (e *Engine) applyCookieUpdatesL1Fast(accountID int64, proxyFP string, setCookies []string, now time.Time) {
	if accountID <= 0 || len(setCookies) == 0 {
		return
	}
	k := keyCookies(accountID, proxyFP)
	var jar CookieJar
	if raw, ok := e.store.getL1(k); ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &jar)
	}
	if jar.ApplySetCookies(setCookies, now) {
		if b, err := json.Marshal(jar); err == nil {
			e.store.putL1(k, b, TTLCookies)
		}
	}
}

func (e *Engine) evictCookieAffinity(ctx context.Context, accountID int64, proxyFP string, now time.Time) {
	if accountID <= 0 {
		return
	}
	if e.host == nil || e.host.KV() == nil {
		e.evictCookieAffinityL1Fast(accountID, proxyFP, now)
		return
	}
	k := keyCookies(accountID, proxyFP)
	var jar CookieJar
	if raw, ok := e.store.readBackendOnly(ctx, k); ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &jar)
	}
	if !jar.EvictRoutingAffinity(now) {
		return
	}
	b, err := json.Marshal(jar)
	if err != nil {
		return
	}
	_ = e.store.writeNow(ctx, pluginsdk.KVItem{Key: k, Value: b, TTL: TTLCookies})
	e.store.publishState(ctx, BroadcastEventAffinityEvicted, k, b, TTLCookies)
}

func (e *Engine) evictCookieAffinityL1Fast(accountID int64, proxyFP string, now time.Time) {
	if accountID <= 0 {
		return
	}
	k := keyCookies(accountID, proxyFP)
	var jar CookieJar
	if raw, ok := e.store.getL1(k); ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &jar)
	}
	if jar.EvictRoutingAffinity(now) {
		if b, err := json.Marshal(jar); err == nil {
			e.store.putL1(k, b, TTLCookies)
		}
	}
}

// ---------------------------------------------------------------- OnStdoutLine & wire observation processing

// OnStdoutLine processes one stdout NDJSON observation line from sub2api-codex-cli
// in microseconds without blocking the stdout reader goroutine.
func (e *Engine) OnStdoutLine(line []byte) {
	if e.shuttingDown.Load() {
		return
	}
	obs, ok := ParseBridgeWireObservation(line)
	if !ok || obs.AccountID <= 0 {
		return
	}
	now := e.now()
	proxyFP := cmp.Or(strings.TrimSpace(obs.ProxyFP), "direct")
	isChatGPT := obs.URL == "" || IsChatGPTCookieTarget(obs.URL, e.chatgptHost)

	// Immediate microsecond L1 update so back-to-back requests on the same node
	// immediately observe Set-Cookie, 529 affinity eviction, or x-codex-turn-state.
	if isChatGPT {
		if len(obs.SetCookies) > 0 {
			e.applyCookieUpdatesL1Fast(obs.AccountID, proxyFP, obs.SetCookies, now)
		}
		if obs.IsUpstreamFailure() {
			e.evictCookieAffinityL1Fast(obs.AccountID, proxyFP, now)
		}
	}
	if strings.EqualFold(obs.RequestKind, "test") {
		if isChatGPT && (len(obs.SetCookies) > 0 || obs.IsUpstreamFailure()) {
			e.ensureWorkersStarted()
			select {
			case e.obsCh <- obs:
			default:
			}
		}
		return
	}
	obsThr := strings.TrimSpace(obs.ThreadID)
	obsLogical := strings.TrimSpace(obs.LogicalThreadID)
	obsTurn := strings.TrimSpace(obs.TurnID)
	rec := e.lookupTurnRecord(obs.AccountID, cmp.Or(obsLogical, obsThr), obsThr, obsTurn, false, obs.IsUpstreamFailure())
	metaThreadID := cmp.Or(obsLogical, recString(rec, func(r *activeTurnRecord) string { return r.LogicalThreadID }), obsThr)
	if metaThreadID != "" && !obs.IsWSUpgradeRequired() && !strings.EqualFold(obs.RequestKind, "thread_title") {
		kMeta := keyThreadMeta(obs.AccountID, metaThreadID)
		var meta ThreadMeta
		if raw, found := e.store.getL1(kMeta); found && len(raw) > 0 {
			_ = json.Unmarshal(raw, &meta)
		}
		metaChanged := false
		if obs.IsUpstreamFailure() {
			if meta.TurnState != "" || !meta.LastStepFailed {
				meta.TurnState = ""
				meta.LastStepFailed = true
				metaChanged = true
			}
		} else if ts := strings.TrimSpace(obs.TurnState); ts != "" && meta.TurnState != ts {
			meta.TurnState = ts
			meta.LastStepFailed = false
			metaChanged = true
		}
		if metaChanged {
			meta.UpdatedAtMs = now.UnixMilli()
			if b, err := json.Marshal(meta); err == nil {
				e.store.putL1(kMeta, b, TTLThreadMeta)
			}
		}
		if obs.Kind == ObsKindTurnDone && !obs.IsUpstreamFailure() && obsThr != "" {
			if rid := strings.TrimSpace(obs.ResponseID); rid != "" {
				lin := ResponseLineage{
					LogicalThreadID: cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.LogicalThreadID }), metaThreadID),
					ThreadID:        obsThr,
					SessionID:       cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.SessionID }), meta.LastSessionID, obsThr),
					TurnID:          cmp.Or(obsTurn, recString(rec, func(r *activeTurnRecord) string { return r.TurnID }), meta.LastTurnID),
					RootTurnID:      cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.RootTurnID }), meta.LastRootTurnID),
					ParentTurnID:    cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ParentTurnID }), meta.LastParentTurnID),
					IsPrewarm:       (rec != nil && rec.IsPrewarm) || meta.LastIsPrewarm || strings.EqualFold(obs.RequestKind, "prewarm"),
					TurnState:       cmp.Or(strings.TrimSpace(obs.TurnState), meta.TurnState),
				}
				if lb, err := json.Marshal(lin); err == nil {
					e.store.putL1(keyResponseLineage(obs.AccountID, rid), lb, TTLResponseLineage)
				}
			}
		}
	}

	e.ensureWorkersStarted()
	select {
	case e.obsCh <- obs:
	default:
		// Bounded queue full: drop telemetry observation without blocking data plane.
	}
}

func (e *Engine) runObsWorker() {
	defer e.wg.Done()
	for {
		select {
		case <-e.bgCtx.Done():
			return
		case item := <-e.obsCh:
			switch v := item.(type) {
			case BridgeWireObservation:
				e.processObservation(e.bgCtx, v)
			case chan struct{}:
				close(v)
			}
		}
	}
}

func (e *Engine) runAsyncSender() {
	defer e.wg.Done()
	for {
		select {
		case <-e.bgCtx.Done():
			return
		case fn := <-e.asyncSendCh:
			if fn != nil && !e.shuttingDown.Load() {
				fn(e.bgCtx)
			}
		}
	}
}

func (e *Engine) enqueueAsyncSend(fn func(context.Context)) {
	if e.shuttingDown.Load() {
		return
	}
	e.ensureWorkersStarted()
	select {
	case e.asyncSendCh <- fn:
	default:
	}
}

func (e *Engine) runMicroBatchFlusher() {
	defer e.wg.Done()
	ticker := time.NewTicker(microBatchInterval)
	defer ticker.Stop()
	ticks := 0
	for {
		select {
		case <-e.bgCtx.Done():
			return
		case <-ticker.C:
			if !e.shuttingDown.Load() {
				_ = e.flushLocalShardsAndDirty(e.bgCtx)
				ticks++
				if ticks >= 300 {
					ticks = 0
					e.sweepExpiredTurns(e.nowMs())
				}
			}
		}
	}
}

func (e *Engine) processObservation(ctx context.Context, obs BridgeWireObservation) {
	if ctx.Err() != nil || obs.AccountID <= 0 {
		return
	}
	now := e.now()
	nowMs := now.UnixMilli()
	proxyFP := cmp.Or(strings.TrimSpace(obs.ProxyFP), "direct")
	isChatGPT := obs.URL == "" || IsChatGPTCookieTarget(obs.URL, e.chatgptHost)
	failed := obs.IsUpstreamFailure()

	// 1. Cookie updates & 529 / non-2xx affinity eviction (strictly ChatGPT host only; WS 426 is exempted via IsUpstreamFailure).
	if isChatGPT {
		if len(obs.SetCookies) > 0 {
			e.applyCookieUpdates(ctx, obs.AccountID, proxyFP, obs.SetCookies, now)
		}
		if failed {
			e.evictCookieAffinity(ctx, obs.AccountID, proxyFP, now)
		}
	}
	if strings.EqualFold(obs.RequestKind, "test") {
		return
	}

	// 2. Check x-models-etag changes.
	if etag := strings.TrimSpace(obs.ModelsETag); etag != "" && isChatGPT {
		e.handleModelsETagChange(ctx, obs.AccountID, etag, nowMs)
	}
	if obs.IsWSUpgradeRequired() {
		return
	}

	// 3. ThreadMeta (isolated by logicalThreadID), TurnState, ResponseLineage & ReasoningStore.
	threadID := strings.TrimSpace(obs.ThreadID)
	turnID := strings.TrimSpace(obs.TurnID)
	obsLogicalID := cmp.Or(strings.TrimSpace(obs.LogicalThreadID), threadID)
	consumeTurnRec := obs.Kind == ObsKindTurnDone || (obs.Kind == ObsKindHeaders && failed && strings.EqualFold(obs.Transport, "ws"))
	rec := e.lookupTurnRecord(obs.AccountID, obsLogicalID, threadID, turnID, consumeTurnRec, failed)
	if consumeTurnRec && rec != nil {
		defer rec.zeroAll()
	}
	if isChatGPT && !isNonTurnObsRequestKind(obs.RequestKind) && (rec != nil || threadID != "") &&
		(obs.Status == http.StatusUnauthorized || (obs.HTTPErrorStatus != nil && *obs.HTTPErrorStatus == http.StatusUnauthorized)) {
		var usedTok string
		if rec != nil {
			usedTok = rec.WireAccessToken
		}
		e.checkTokenRejected(ctx, obs.AccountID, usedTok)
	}
	metaThreadID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.LogicalThreadID }), obsLogicalID)

	var meta ThreadMeta
	var kMeta string
	isAuxObs := strings.EqualFold(obs.RequestKind, "thread_title")
	if metaThreadID != "" && !isAuxObs {
		kMeta = keyThreadMeta(obs.AccountID, metaThreadID)
		rawL1, okL1 := e.store.getL1(kMeta)
		rawFresh, okFresh := e.store.readBackendOnly(ctx, kMeta)
		if okL1 && len(rawL1) > 0 {
			_ = json.Unmarshal(rawL1, &meta)
		} else if okFresh && len(rawFresh) > 0 {
			_ = json.Unmarshal(rawFresh, &meta)
		}
		if okFresh && len(rawFresh) > 0 {
			var freshMeta ThreadMeta
			if json.Unmarshal(rawFresh, &freshMeta) == nil {
				if freshMeta.InitializedSent {
					meta.InitializedSent = true
				}
				if freshMeta.TurnCount > meta.TurnCount {
					meta.TurnCount = freshMeta.TurnCount
				}
				if len(freshMeta.TurnEpochs) > len(meta.TurnEpochs) && freshMeta.UpdatedAtMs >= meta.UpdatedAtMs {
					meta.TurnEpochs = freshMeta.TurnEpochs
				}
				if meta.PendingTurn == nil && freshMeta.PendingTurn != nil {
					meta.PendingTurn = freshMeta.PendingTurn
				} else if meta.PendingTurn != nil && freshMeta.PendingTurn != nil &&
					strings.EqualFold(meta.PendingTurn.TurnID, freshMeta.PendingTurn.TurnID) &&
					freshMeta.PendingTurn.SamplingRequestCount > meta.PendingTurn.SamplingRequestCount {
					meta.PendingTurn = freshMeta.PendingTurn
				}
			}
		}
		metaDirty := false
		if failed {
			if meta.TurnState != "" || !meta.LastStepFailed || !okFresh {
				meta.TurnState = ""
				meta.LastStepFailed = true
				metaDirty = true
			}
		} else {
			if ts := strings.TrimSpace(obs.TurnState); ts != "" {
				if meta.TurnState != ts || !okFresh {
					meta.TurnState = ts
					meta.LastStepFailed = false
					metaDirty = true
				}
			}
			if rid := strings.TrimSpace(obs.ResponseID); rid != "" {
				if meta.LastResponseID != rid || !okFresh {
					meta.LastResponseID = rid
					metaDirty = true
				}
			}
		}
		if !metaDirty && okFresh {
			var freshMeta ThreadMeta
			if json.Unmarshal(rawFresh, &freshMeta) == nil && freshMeta.TurnState != meta.TurnState {
				metaDirty = true
			}
		}
		if metaDirty && obs.Kind != ObsKindTurnDone {
			meta.UpdatedAtMs = nowMs
			if b, err := json.Marshal(meta); err == nil && (!okFresh || !bytes.Equal(b, rawFresh)) {
				_ = e.store.writeNow(ctx, pluginsdk.KVItem{Key: kMeta, Value: b, TTL: TTLThreadMeta})
				e.store.publishState(ctx, BroadcastEventThreadStateSync, kMeta, b, TTLThreadMeta)
			}
		}
	}

	if obs.Kind != ObsKindTurnDone {
		return
	}

	// 3a. Persist resp:<acct_id>:<response_id> lineage for WS incremental tool continuations.
	if rid := strings.TrimSpace(obs.ResponseID); rid != "" && !failed && threadID != "" {
		lin := ResponseLineage{
			LogicalThreadID: metaThreadID,
			ThreadID:        threadID,
			SessionID:       cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.SessionID }), meta.LastSessionID, threadID),
			TurnID:          cmp.Or(turnID, recString(rec, func(r *activeTurnRecord) string { return r.TurnID }), meta.LastTurnID),
			RootTurnID:      cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.RootTurnID }), meta.LastRootTurnID),
			ParentTurnID:    cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ParentTurnID }), meta.LastParentTurnID),
			IsPrewarm:       (rec != nil && rec.IsPrewarm) || meta.LastIsPrewarm || strings.EqualFold(obs.RequestKind, "prewarm"),
			TurnState:       cmp.Or(strings.TrimSpace(obs.TurnState), meta.TurnState),
		}
		if b, err := json.Marshal(lin); err == nil {
			kLin := keyResponseLineage(obs.AccountID, rid)
			_ = e.store.writeNow(ctx, pluginsdk.KVItem{
				Key:   kLin,
				Value: b,
				TTL:   TTLResponseLineage,
			})
			e.store.publishState(ctx, BroadcastEventThreadStateSync, kLin, b, TTLResponseLineage)
		}
	}

	// 3b. Persist reasoning.encrypted_content bindings at thr:rs:<acct_id>:<logical_thread_id>.
	if len(obs.ReasoningItems) > 0 {
		logicalThr := cmp.Or(
			recString(rec, func(r *activeTurnRecord) string { return r.LogicalThreadID }),
			strings.TrimSpace(obs.LogicalThreadID),
			threadID,
		)
		if logicalThr != "" {
			e.mergeReasoningItems(ctx, obs.AccountID, logicalThr, obs.ReasoningItems, nowMs)
		}
	}

	// 4. Turn-level telemetry (OTel minute shard + multi-step aggregated codex_turn_event).
	auth, persona, telemetryOn := e.resolveTurnTelemetryAuth(obs.AccountID, rec)
	model := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Model }), meta.LastModel, "gpt-5")
	isPrewarm := (rec != nil && rec.IsPrewarm) || meta.LastIsPrewarm || strings.EqualFold(obs.RequestKind, "prewarm")

	effectiveThreadID := cmp.Or(threadID, recString(rec, func(r *activeTurnRecord) string { return r.FinalThreadID }))
	effectiveTurnID := cmp.Or(turnID, recString(rec, func(r *activeTurnRecord) string { return r.TurnID }), meta.LastTurnID)
	effectiveSessionID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.SessionID }), meta.LastSessionID, effectiveThreadID)
	effectiveRootTurnID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.RootTurnID }), meta.LastRootTurnID)
	effectiveParentThreadID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ParentThreadID }), meta.LastParentThread)
	effectiveServiceTier := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ServiceTier }), meta.LastServiceTier, "default")
	effectiveEffort := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Effort }), meta.LastEffort)
	effectiveSummary := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Summary }), meta.LastSummary)
	effectiveThreadSource := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ThreadSource }), meta.LastThreadSource)
	effectiveReqKind := cmp.Or(strings.TrimSpace(obs.RequestKind), recString(rec, func(r *activeTurnRecord) string { return r.RequestKind }), meta.LastRequestKind)
	effectiveSubagent := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Subagent }), meta.LastSubagent)
	effectiveIsSubagent := (rec != nil && rec.IsSubagent) || meta.LastIsSubagent || effectiveSubagent != ""
	effectiveIsFirstTurn := rec == nil || rec.IsFirstTurn

	// Throttle-refresh LastActiveMs on completed real turns so long multi-minute streaming sessions do not idle-out prematurely.
	if telemetryOn && !isPrewarm && !failed {
		e.touchClientLastActive(ctx, obs.AccountID, nowMs)
	}

	if !isPrewarm && effectiveTurnID != "" && !strings.EqualFold(effectiveThreadSource, "thread_title") && !strings.EqualFold(effectiveReqKind, "thread_title") {
		agg := meta.PendingTurn
		if agg == nil || !strings.EqualFold(agg.TurnID, effectiveTurnID) {
			stepDur := int64(0)
			if obs.DurationMs != nil && *obs.DurationMs > 0 {
				stepDur = *obs.DurationMs
			}
			agg = &PendingTurnAggregate{
				TurnID:         effectiveTurnID,
				ThreadID:       effectiveThreadID,
				RootTurnID:     effectiveRootTurnID,
				ParentThreadID: effectiveParentThreadID,
				SessionID:      effectiveSessionID,
				Model:          model,
				ServiceTier:    effectiveServiceTier,
				Effort:         effectiveEffort,
				Summary:        effectiveSummary,
				ThreadSource:   effectiveThreadSource,
				RequestKind:    effectiveReqKind,
				Subagent:       effectiveSubagent,
				IsSubagent:     effectiveIsSubagent,
				IsFirstTurn:    effectiveIsFirstTurn,
				StartedAtMs:    max(nowMs-stepDur, 0),
			}
		} else {
			agg.ThreadID = cmp.Or(agg.ThreadID, effectiveThreadID)
			agg.Model = cmp.Or(model, agg.Model)
			agg.ServiceTier = cmp.Or(effectiveServiceTier, agg.ServiceTier)
			agg.Effort = cmp.Or(effectiveEffort, agg.Effort)
			agg.Summary = cmp.Or(effectiveSummary, agg.Summary)
			agg.Subagent = cmp.Or(effectiveSubagent, agg.Subagent)
		}
		mergeStepIntoAggregate(agg, obs, nowMs)

		if telemetryOn {
			var e2eOverride *int64
			isFinalTurnStep := !obs.HasPendingToolCalls || failed
			if isFinalTurnStep && agg.SamplingRequestCount > 1 && agg.StartedAtMs > 0 && nowMs >= agg.StartedAtMs {
				e2eDur := nowMs - agg.StartedAtMs
				e2eOverride = &e2eDur
			}
			e.recordShardMutation(obs.AccountID, now, func(sh *OtelMinuteShard) {
				sh.RecordTurnMetricsWithE2E(persona, model, isPrewarm, obs, e2eOverride, now.UnixNano())
				if isFinalTurnStep && isMultiAgentSpawnSource(agg.Subagent, agg.ThreadSource, agg.IsSubagent) {
					tKind := "follow_up"
					if agg.IsFirstTurn {
						tKind = "initial"
					}
					statusTag, errKind, abortReason := resolveMultiAgentTerminalTags(obs, failed)
					sh.RecordMultiAgentTurnLifecycle(persona, tKind, statusTag, errKind, abortReason, now.UnixNano())
				}
			})
		}

		if !failed && obs.HasPendingToolCalls {
			meta.PendingTurn = agg
			if kMeta != "" {
				meta.UpdatedAtMs = nowMs
				if b, err := json.Marshal(meta); err == nil {
					_ = e.store.writeNow(ctx, pluginsdk.KVItem{Key: kMeta, Value: b, TTL: TTLThreadMeta})
					e.store.publishState(ctx, BroadcastEventThreadStateSync, kMeta, b, TTLThreadMeta)
				}
			}
			auth.zero()
			if rec != nil {
				rec.Auth.zero()
			}
			return
		}

		// Final step of User Turn (or failed step): clear PendingTurn, persist ThreadMeta, and build aggregated event!
		meta.PendingTurn = nil
		if kMeta != "" {
			meta.UpdatedAtMs = nowMs
			if b, err := json.Marshal(meta); err == nil {
				_ = e.store.writeNow(ctx, pluginsdk.KVItem{Key: kMeta, Value: b, TTL: TTLThreadMeta})
				e.store.publishState(ctx, BroadcastEventThreadStateSync, kMeta, b, TTLThreadMeta)
			}
		}

		if !telemetryOn || auth.AccessToken == "" {
			auth.zero()
			if rec != nil {
				rec.Auth.zero()
			}
			return
		}

		finalObs := applyAggregateToObs(obs, agg, nowMs)
		tc := turnAnalyticsContext{
			Persona:              persona,
			ThreadID:             effectiveThreadID,
			SessionID:            agg.SessionID,
			TurnID:               agg.TurnID,
			RootTurnID:           agg.RootTurnID,
			ParentThreadID:       agg.ParentThreadID,
			Model:                agg.Model,
			ServiceTier:          agg.ServiceTier,
			Effort:               agg.Effort,
			Summary:              agg.Summary,
			ThreadSource:         agg.ThreadSource,
			RequestKind:          agg.RequestKind,
			Subagent:             agg.Subagent,
			IsSubagent:           agg.IsSubagent,
			IsFirstTurn:          agg.IsFirstTurn,
			StartedAtMs:          agg.StartedAtMs,
			CompletedAtMs:        nowMs,
			SamplingRequestCount: agg.SamplingRequestCount,
			SamplingMs:           agg.SamplingMs,
			CompactionMs:         agg.CompactionMs,
			OverheadMs:           agg.OverheadMs,
			ToolBlockingMs:       agg.ToolBlockingMs,
		}
		if rec != nil {
			rec.Auth.zero()
		}
		payload, err := BuildTurnEventsPayload(tc, finalObs)
		if err != nil {
			auth.zero()
			return
		}
		e.enqueueAsyncSend(func(sctx context.Context) {
			defer auth.zero()
			_, _ = e.postAnalyticsEvents(sctx, obs.AccountID, auth, payload)
		})
		return
	}

	if telemetryOn {
		e.recordShardMutation(obs.AccountID, now, func(sh *OtelMinuteShard) {
			sh.RecordTurnMetrics(persona, model, isPrewarm, obs, now.UnixNano())
		})
	}
	if kMeta != "" {
		meta.UpdatedAtMs = nowMs
		if b, err := json.Marshal(meta); err == nil {
			_ = e.store.writeNow(ctx, pluginsdk.KVItem{Key: kMeta, Value: b, TTL: TTLThreadMeta})
			e.store.publishState(ctx, BroadcastEventThreadStateSync, kMeta, b, TTLThreadMeta)
		}
	}
	auth.zero()
	if rec != nil {
		rec.Auth.zero()
	}
}

func mergeStepIntoAggregate(agg *PendingTurnAggregate, obs BridgeWireObservation, nowMs int64) {
	agg.SamplingRequestCount++
	var stepDur uint64
	if obs.DurationMs != nil && *obs.DurationMs > 0 {
		stepDur = uint64(*obs.DurationMs)
	}
	stepStartMs := nowMs - int64(stepDur)
	if agg.LastStepCompletedMs > 0 && stepStartMs > agg.LastStepCompletedMs {
		agg.ToolBlockingMs += uint64(stepStartMs - agg.LastStepCompletedMs)
	}
	agg.LastStepCompletedMs = nowMs

	if agg.FirstTTFTMs == nil {
		if obs.WSTiming != nil && obs.WSTiming.EngineServiceTTFTMs != nil && *obs.WSTiming.EngineServiceTTFTMs >= 0 {
			v := int64(*obs.WSTiming.EngineServiceTTFTMs)
			agg.FirstTTFTMs = &v
		} else if obs.TTFTMs != nil && *obs.TTFTMs >= 0 {
			v := *obs.TTFTMs
			agg.FirstTTFTMs = &v
		}
	}

	var stepOverhead uint64
	if obs.WSTiming != nil && obs.WSTiming.OverheadMs != nil && *obs.WSTiming.OverheadMs >= 0 {
		stepOverhead = uint64(*obs.WSTiming.OverheadMs)
	}
	agg.OverheadMs += stepOverhead
	stepNet := stepDur
	if stepNet > stepOverhead {
		stepNet -= stepOverhead
	}
	isDedicatedCompaction := strings.EqualFold(obs.RequestKind, "compaction") || strings.EqualFold(obs.RequestKind, "compact")
	if isDedicatedCompaction {
		agg.CompactionMs += stepNet
		agg.CompactionCompleted = true
	} else {
		agg.SamplingMs += stepNet
	}
	if obs.CompactionCompleted {
		agg.CompactionCompleted = true
	}
	if rid := strings.TrimSpace(obs.ResponseID); rid != "" {
		agg.LastResponseID = rid
	}
	if obs.Usage != nil {
		agg.Usage.InputTokens += obs.Usage.InputTokens
		agg.Usage.CachedInputTokens += obs.Usage.CachedInputTokens
		agg.Usage.CacheWriteInputTokens += obs.Usage.CacheWriteInputTokens
		agg.Usage.OutputTokens += obs.Usage.OutputTokens
		agg.Usage.ReasoningOutputTokens += obs.Usage.ReasoningOutputTokens
		agg.Usage.TotalTokens += obs.Usage.TotalTokens
	}
	if obs.Tools != nil {
		agg.Tools.Total += obs.Tools.Total
		agg.Tools.ShellCommand += obs.Tools.ShellCommand
		agg.Tools.FileChange += obs.Tools.FileChange
		agg.Tools.MCPTool += obs.Tools.MCPTool
		agg.Tools.DynamicTool += obs.Tools.DynamicTool
		agg.Tools.SubagentTool += obs.Tools.SubagentTool
		agg.Tools.WebSearch += obs.Tools.WebSearch
		agg.Tools.ImageGeneration += obs.Tools.ImageGeneration
		if obs.Tools.WebSearchQueryPresent {
			agg.Tools.WebSearchQueryPresent = true
		}
		if obs.Tools.ImageRevisedPromptPresent {
			agg.Tools.ImageRevisedPromptPresent = true
		}
	}
	for _, id := range obs.WebSearchIDs {
		if len(agg.WebSearchIDs) < 32 && !slices.Contains(agg.WebSearchIDs, id) {
			agg.WebSearchIDs = append(agg.WebSearchIDs, id)
		}
	}
	for _, id := range obs.ImageGenerationIDs {
		if len(agg.ImageGenerationIDs) < 32 && !slices.Contains(agg.ImageGenerationIDs, id) {
			agg.ImageGenerationIDs = append(agg.ImageGenerationIDs, id)
		}
	}
}

func applyAggregateToObs(obs BridgeWireObservation, agg *PendingTurnAggregate, nowMs int64) BridgeWireObservation {
	out := obs
	if agg.FirstTTFTMs != nil {
		v := *agg.FirstTTFTMs
		out.TTFTMs = &v
	}
	if nowMs >= agg.StartedAtMs && agg.StartedAtMs > 0 {
		totalDur := nowMs - agg.StartedAtMs
		out.DurationMs = &totalDur
	}
	u := agg.Usage
	out.Usage = &u
	t := agg.Tools
	out.Tools = &t
	out.WebSearchIDs = agg.WebSearchIDs
	out.ImageGenerationIDs = agg.ImageGenerationIDs
	out.CompactionCompleted = agg.CompactionCompleted
	if out.ResponseID == "" {
		out.ResponseID = agg.LastResponseID
	}
	return out
}

func resolveMultiAgentTerminalTags(obs BridgeWireObservation, failed bool) (statusTag, errKind, abortReason string) {
	if failed {
		var codePtr *int
		if obs.HTTPErrorStatus != nil && *obs.HTTPErrorStatus > 0 {
			c := *obs.HTTPErrorStatus
			codePtr = &c
		} else if obs.Status >= 400 {
			c := obs.Status
			codePtr = &c
		}
		return "failed", classifyAnalyticsErrorKind(obs, codePtr), ""
	}
	if strings.EqualFold(strings.TrimSpace(obs.CompletedStatus), "interrupted") {
		return "interrupted", "", "interrupted"
	}
	return "completed", "", ""
}

func (e *Engine) touchClientLastActive(ctx context.Context, accountID, nowMs int64) {
	if accountID <= 0 || e.shuttingDown.Load() {
		return
	}
	kState := keyClientState(accountID)
	var st ClientState
	if raw, ok := e.store.getL1(kState); ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	} else if rawFresh, okFresh := e.store.getFresh(ctx, kState, TTLClientState); okFresh && len(rawFresh) > 0 {
		_ = json.Unmarshal(rawFresh, &st)
	}
	if st.BootedAtMs == 0 || (st.LastActiveMs > 0 && nowMs-st.LastActiveMs < activeWriteStep) {
		return
	}
	st.LastActiveMs = nowMs
	e.saveClientState(ctx, accountID, &st)
	e.touchClientAuthTTL(ctx, accountID)
}

func (e *Engine) emitSupersededPendingTurn(accountID int64, threadID string, agg *PendingTurnAggregate, auth accountAuthSnapshot, nowMs int64) {
	if agg == nil || auth.AccessToken == "" || e.shuttingDown.Load() {
		return
	}
	effThreadID := cmp.Or(agg.ThreadID, threadID)
	if isMultiAgentSpawnSource(agg.Subagent, agg.ThreadSource, agg.IsSubagent) {
		tKind := "follow_up"
		if agg.IsFirstTurn {
			tKind = "initial"
		}
		now := e.now()
		e.recordShardMutation(accountID, now, func(sh *OtelMinuteShard) {
			sh.RecordMultiAgentTurnLifecycle(auth.Persona, tKind, "interrupted", "", "interrupted", now.UnixNano())
		})
	}
	completedMs := cmp.Or(agg.LastStepCompletedMs, nowMs)
	obs := applyAggregateToObs(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		Status:          200,
		AccountID:       accountID,
		ThreadID:        effThreadID,
		TurnID:          agg.TurnID,
		RequestKind:     agg.RequestKind,
		CompletedStatus: "interrupted",
	}, agg, completedMs)
	tc := turnAnalyticsContext{
		Persona:              auth.Persona,
		ThreadID:             effThreadID,
		SessionID:            cmp.Or(agg.SessionID, effThreadID),
		TurnID:               agg.TurnID,
		RootTurnID:           agg.RootTurnID,
		ParentThreadID:       agg.ParentThreadID,
		Model:                agg.Model,
		ServiceTier:          cmp.Or(agg.ServiceTier, "default"),
		Effort:               agg.Effort,
		Summary:              agg.Summary,
		ThreadSource:         agg.ThreadSource,
		RequestKind:          agg.RequestKind,
		Subagent:             agg.Subagent,
		IsSubagent:           agg.IsSubagent,
		IsFirstTurn:          agg.IsFirstTurn,
		StartedAtMs:          agg.StartedAtMs,
		CompletedAtMs:        completedMs,
		SamplingRequestCount: agg.SamplingRequestCount,
		SamplingMs:           agg.SamplingMs,
		CompactionMs:         agg.CompactionMs,
		OverheadMs:           agg.OverheadMs,
		ToolBlockingMs:       agg.ToolBlockingMs,
	}
	payload, err := BuildTurnEventsPayload(tc, obs)
	if err != nil {
		return
	}
	authCopy := auth
	e.enqueueAsyncSend(func(sctx context.Context) {
		defer authCopy.zero()
		_, _ = e.postAnalyticsEvents(sctx, accountID, authCopy, payload)
	})
}

func recString(r *activeTurnRecord, fn func(*activeTurnRecord) string) string {
	if r == nil {
		return ""
	}
	return fn(r)
}

func (e *Engine) mergeReasoningItems(ctx context.Context, accountID int64, logicalThreadID string, items []ReasoningObservedItem, nowMs int64) {
	k := keyReasoningCache(accountID, logicalThreadID)
	var cache ThreadReasoningCache
	if raw, ok := e.store.getFresh(ctx, k, TTLReasoningCache); ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &cache)
	} else if rawL1, okL1 := e.store.getL1(k); okL1 && len(rawL1) > 0 {
		_ = json.Unmarshal(rawL1, &cache)
	}
	encoded, changed := cache.MergeObserved(items, nowMs)
	if !changed {
		return
	}
	_ = e.store.writeNow(ctx, pluginsdk.KVItem{Key: k, Value: encoded, TTL: TTLReasoningCache})
	e.store.publishState(ctx, BroadcastEventThreadStateSync, k, encoded, TTLReasoningCache)
}

func (e *Engine) handleModelsETagChange(ctx context.Context, accountID int64, newETag string, nowMs int64) {
	kState := keyClientState(accountID)
	var st ClientState
	if raw, ok := e.store.getFresh(ctx, kState, TTLClientState); ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	} else if rawL1, okL1 := e.store.getL1(kState); okL1 && len(rawL1) > 0 {
		_ = json.Unmarshal(rawL1, &st)
	}
	if st.ModelsETag == newETag {
		return
	}
	st.ModelsETag = newETag
	if b, err := json.Marshal(st); err == nil {
		_ = e.store.writeNow(ctx, pluginsdk.KVItem{Key: kState, Value: b, TTL: TTLClientState})
		e.store.publishState(ctx, BroadcastEventModelsETag, kState, b, TTLClientState)
	}
	if auth, ok := e.ownerAuthSnapshot(accountID); ok && auth.AccessToken != "" {
		e.enqueueAsyncSend(func(sctx context.Context) {
			defer auth.zero()
			e.fetchModelsBackground(sctx, accountID, auth)
		})
	}
}

func (e *Engine) storeTurnRecord(rec *activeTurnRecord) {
	e.turnsMu.Lock()
	defer e.turnsMu.Unlock()
	if len(e.turns) >= 2048 {
		cutoff := rec.CreatedAtMs - 10*60*1000
		for k, v := range e.turns {
			if v.CreatedAtMs < cutoff {
				v.zeroAll()
				delete(e.turns, k)
			}
		}
	}
	metaThr := cmp.Or(rec.LogicalThreadID, rec.FinalThreadID)
	if rec.TurnID != "" {
		primaryKey := turnRecordKey(rec.AccountID, metaThr, rec.TurnID)
		if old := e.turns[primaryKey]; old != nil && old != rec {
			if rec.CreatedAtMs-old.CreatedAtMs < 60_000 {
				if old.prev != nil {
					old.prev.zeroAll()
					old.prev = nil
				}
				rec.prev = old
			} else {
				old.zeroAll()
			}
		}
		e.turns[primaryKey] = rec
		if rec.FinalThreadID != "" && rec.FinalThreadID != metaThr {
			e.turns[turnRecordKey(rec.AccountID, rec.FinalThreadID, rec.TurnID)] = rec
		}
	}
	e.turns[turnRecordKey(rec.AccountID, metaThr, "")] = rec
}

func (e *Engine) sweepExpiredTurns(nowMs int64) {
	e.turnsMu.Lock()
	defer e.turnsMu.Unlock()
	cutoff := nowMs - 10*60*1000
	for k, v := range e.turns {
		if v.CreatedAtMs < cutoff {
			v.zeroAll()
			delete(e.turns, k)
		}
	}
}

func (e *Engine) lookupTurnRecord(accountID int64, logicalThreadID, finalThreadID, turnID string, consume, preferPrev bool) *activeTurnRecord {
	e.turnsMu.Lock()
	defer e.turnsMu.Unlock()
	primaryThr := cmp.Or(logicalThreadID, finalThreadID)
	deleteRec := func(r *activeTurnRecord) {
		if r == nil {
			return
		}
		mThr := cmp.Or(r.LogicalThreadID, r.FinalThreadID)
		if r.TurnID != "" {
			delete(e.turns, turnRecordKey(accountID, mThr, r.TurnID))
			if r.FinalThreadID != "" {
				delete(e.turns, turnRecordKey(accountID, r.FinalThreadID, r.TurnID))
			}
		}
		if e.turns[turnRecordKey(accountID, mThr, "")] == r {
			delete(e.turns, turnRecordKey(accountID, mThr, ""))
		}
	}
	resolveHit := func(head *activeTurnRecord, allowDelete bool) *activeTurnRecord {
		if head == nil {
			return nil
		}
		if preferPrev && head.prev != nil {
			target := head.prev
			if consume {
				head.prev = nil
			}
			return target
		}
		if consume && allowDelete {
			if head.prev != nil {
				head.prev.zeroAll()
				head.prev = nil
			}
			deleteRec(head)
		}
		return head
	}
	if turnID != "" {
		for _, thr := range []string{primaryThr, finalThreadID} {
			if thr == "" {
				continue
			}
			if r, ok := e.turns[turnRecordKey(accountID, thr, turnID)]; ok {
				return resolveHit(r, true)
			}
		}
	}
	r := e.turns[turnRecordKey(accountID, primaryThr, "")]
	return resolveHit(r, turnID == "" || (r != nil && r.TurnID == turnID))
}

func turnRecordKey(accountID int64, threadID, turnID string) string {
	return strconv.FormatInt(accountID, 10) + "|" + threadID + "|" + turnID
}

func (e *Engine) resolveTurnTelemetryAuth(accountID int64, rec *activeTurnRecord) (accountAuthSnapshot, Persona, bool) {
	if rec != nil {
		if !rec.TelemetryEnabled {
			return accountAuthSnapshot{}, Persona{}, false
		}
		return rec.Auth, rec.Auth.Persona, true
	}
	if auth, ok := e.ownerAuthSnapshot(accountID); ok {
		return auth, auth.Persona, true
	}
	e.ownersMu.Lock()
	w := e.owners[accountID]
	e.ownersMu.Unlock()
	if w != nil {
		w.mu.Lock()
		p := w.persona
		stopped := w.stopped
		w.mu.Unlock()
		if !stopped {
			return accountAuthSnapshot{Persona: p}, p, true
		}
	}
	return accountAuthSnapshot{}, Persona{}, false
}

// ---------------------------------------------------------------- Local OTel Shard Accumulator

func (e *Engine) recordShardMutation(accountID int64, now time.Time, fn func(*OtelMinuteShard)) {
	if accountID <= 0 {
		return
	}
	minEpoch := now.Unix() / 60
	nowNano := now.UnixNano()

	e.shardsMu.Lock()
	defer e.shardsMu.Unlock()
	byMin := e.shards[accountID]
	if byMin == nil {
		byMin = make(map[int64]*OtelMinuteShard)
		e.shards[accountID] = byMin
	}
	// Prune stale local minute buckets older than 20m.
	for m := range byMin {
		if m < minEpoch-20 {
			delete(byMin, m)
		}
	}
	sh := byMin[minEpoch]
	if sh == nil {
		sh = newOtelMinuteShard(minEpoch, e.nodeID, nowNano)
		byMin[minEpoch] = sh
	}
	fn(sh)
	if !sh.IsEmpty() {
		dirtyByMin := e.dirtyShards[accountID]
		if dirtyByMin == nil {
			dirtyByMin = make(map[int64]bool)
			e.dirtyShards[accountID] = dirtyByMin
		}
		dirtyByMin[minEpoch] = true
	}
}

func (e *Engine) drainDirtyShards() (drained map[int64]map[int64]*OtelMinuteShard, nodeItems []pluginsdk.KVItem) {
	e.shardsMu.Lock()
	defer e.shardsMu.Unlock()
	if len(e.dirtyShards) == 0 {
		return nil, nil
	}
	if e.host == nil || e.host.KV() == nil {
		clear(e.dirtyShards)
		return nil, nil
	}
	drained = make(map[int64]map[int64]*OtelMinuteShard, len(e.dirtyShards))
	for acctID, mins := range e.dirtyShards {
		byMin := e.shards[acctID]
		for m := range mins {
			sh := byMin[m]
			delete(byMin, m)
			if sh == nil || sh.IsEmpty() {
				continue
			}
			if drained[acctID] == nil {
				drained[acctID] = make(map[int64]*OtelMinuteShard, len(mins))
			}
			drained[acctID][m] = sh
		}
		if len(byMin) == 0 {
			delete(e.shards, acctID)
		}
		if len(drained[acctID]) > 0 {
			nodeItems = append(nodeItems, pluginsdk.KVItem{
				Key:   keyOtelNode(acctID, e.nodeID),
				Value: []byte("1"),
				TTL:   TTLOtelNode,
			})
		}
	}
	clear(e.dirtyShards)
	return drained, nodeItems
}

var errShardCASExhausted = errors.New("telemetry: otel shard CAS retries exhausted")

func (e *Engine) restoreUnflushedShardDelta(acctID, minEpoch int64, delta *OtelMinuteShard) {
	if delta == nil || delta.IsEmpty() || minEpoch < e.now().Unix()/60-20 {
		return
	}
	e.shardsMu.Lock()
	defer e.shardsMu.Unlock()
	byMin := e.shards[acctID]
	if byMin == nil {
		byMin = make(map[int64]*OtelMinuteShard)
		e.shards[acctID] = byMin
	}
	if cur := byMin[minEpoch]; cur != nil {
		cur.Merge(delta)
	} else {
		byMin[minEpoch] = delta
	}
	if e.dirtyShards[acctID] == nil {
		e.dirtyShards[acctID] = make(map[int64]bool)
	}
	e.dirtyShards[acctID][minEpoch] = true
}

func (e *Engine) mergeShardDeltaToKV(ctx context.Context, acctID, minEpoch int64, delta *OtelMinuteShard) error {
	if delta == nil || delta.IsEmpty() || e.host == nil || e.host.KV() == nil {
		return nil
	}
	deltaBytes, err := json.Marshal(delta)
	if err != nil || len(deltaBytes) > maxSingleKVBytes {
		return nil
	}
	kv := e.host.KV()
	key := keyOtelShard(acctID, minEpoch, e.nodeID)

	res, err := pluginsdk.KVCompareAndSwap(ctx, kv, Namespace, key, pluginsdk.KVCASRequest{
		ExpectFound: false,
		Value:       deltaBytes,
		TTL:         TTLOtelShard,
	})
	if errors.Is(err, pluginsdk.ErrKVCASUnsupported) {
		return kv.Set(ctx, Namespace, key, deltaBytes, TTLOtelShard)
	}
	if err != nil {
		return err
	}
	if res.Swapped {
		return nil
	}

	for range 8 {
		if !res.Found || len(res.Current) == 0 {
			res, err = pluginsdk.KVCompareAndSwap(ctx, kv, Namespace, key, pluginsdk.KVCASRequest{
				ExpectFound: false,
				Value:       deltaBytes,
				TTL:         TTLOtelShard,
			})
		} else {
			var merged OtelMinuteShard
			if json.Unmarshal(res.Current, &merged) != nil {
				merged = *newOtelMinuteShard(minEpoch, e.nodeID, e.now().UnixNano())
			}
			merged.Merge(delta)
			mergedBytes, merr := json.Marshal(&merged)
			if merr != nil || len(mergedBytes) > maxSingleKVBytes {
				return nil
			}
			res, err = pluginsdk.KVCompareAndSwap(ctx, kv, Namespace, key, pluginsdk.KVCASRequest{
				ExpectFound: true,
				Expect:      res.Current,
				Value:       mergedBytes,
				TTL:         TTLOtelShard,
			})
		}
		if err != nil {
			return err
		}
		if res.Swapped {
			return nil
		}
	}
	return errShardCASExhausted
}

func (e *Engine) flushLocalShardsAndDirty(ctx context.Context) error {
	e.flushMu.Lock()
	defer e.flushMu.Unlock()

	drained, nodeItems := e.drainDirtyShards()
	dirtyErr := e.store.flushDirty(ctx, nodeItems...)
	if dirtyErr != nil {
		for _, it := range nodeItems {
			e.store.stageDirty(it.Key, it.Value, it.TTL)
		}
	}
	var firstShardErr error
	for acctID, byMin := range drained {
		for minEpoch, delta := range byMin {
			if err := e.mergeShardDeltaToKV(ctx, acctID, minEpoch, delta); err != nil {
				if firstShardErr == nil {
					firstShardErr = err
				}
				e.restoreUnflushedShardDelta(acctID, minEpoch, delta)
			}
		}
	}
	if firstShardErr != nil {
		return firstShardErr
	}
	return dirtyErr
}

// ---------------------------------------------------------------- Owner Duty Lifecycle (telemetry:owner:<acct_id>)

func (e *Engine) ownerAuthSnapshot(accountID int64) (accountAuthSnapshot, bool) {
	e.ownersMu.Lock()
	w := e.owners[accountID]
	e.ownersMu.Unlock()
	if w == nil {
		return accountAuthSnapshot{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.holdingOwner || w.stopped || w.auth.AccessToken == "" {
		return accountAuthSnapshot{}, false
	}
	return w.auth, true
}

func (e *Engine) wakeOrUpdateOwner(ctx context.Context, accountID int64, auth accountAuthSnapshot, cliState ClientState) {
	if e.shuttingDown.Load() {
		return
	}
	e.ownersMu.Lock()
	w := e.owners[accountID]
	var startedNew bool
	if w == nil || w.isStopped() {
		w = &accountWorker{
			accountID: accountID,
			persona:   auth.Persona,
			proxyFP:   auth.ProxyFP,
			installID: auth.InstallationID,
			wakeCh:    make(chan chan struct{}, 8),
			stopCh:    make(chan struct{}),
		}
		e.owners[accountID] = w
		startedNew = true
	}
	e.ownersMu.Unlock()

	var shouldBoot bool
	var bootAuth accountAuthSnapshot
	nowMs := e.nowMs()
	w.mu.Lock()
	if !w.holdingOwner || auth.AccessToken != "" {
		if auth.Persona.UserAgent != "" || auth.Persona.Originator != "" {
			w.persona = auth.Persona
		}
		if auth.ProxyFP != "" {
			w.proxyFP = auth.ProxyFP
		}
		if auth.InstallationID != "" {
			w.installID = auth.InstallationID
		}
	}
	w.lastWokenMs = max(w.lastWokenMs, cmp.Or(cliState.LastActiveMs, nowMs))
	if !w.holdingOwner {
		e.tryAcquireOwnerLocked(ctx, w, auth)
	} else if auth.AccessToken != "" {
		// Refresh in-memory token ONLY while actively holding the owner lease and given a non-retired token.
		w.auth = auth
	}
	if w.holdingOwner && !w.bootDispatched && w.auth.AccessToken != "" {
		w.bootDispatched = true
		shouldBoot = true
		bootAuth = w.auth
	}
	w.mu.Unlock()

	if startedNew {
		e.wg.Add(1)
		go e.runAccountOwnerLoop(w)
	}
	if shouldBoot {
		stCopy := cliState
		e.enqueueAsyncSend(func(sctx context.Context) {
			defer bootAuth.zero()
			e.runColdBootHandshakes(sctx, accountID, bootAuth, stCopy)
		})
	}
}

func (w *accountWorker) isStopped() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stopped
}

func (e *Engine) tryAcquireOwnerLocked(ctx context.Context, w *accountWorker, auth accountAuthSnapshot) bool {
	if e.shuttingDown.Load() || w.holdingOwner {
		return w.holdingOwner
	}
	release, sdkLock, ok := e.store.tryAcquireLock(ctx, lockNameOwner(w.accountID), e.ownerLockTTL)
	if !ok {
		// Strictly keep credentials zeroed on non-owner nodes!
		w.auth.zero()
		return false
	}
	w.holdingOwner = true
	w.ownerLock = sdkLock
	w.releaseOwner = release
	if sdkLock != nil {
		kctx, stop := sdkLock.Keep(e.bgCtx)
		w.keepCtx = kctx
		w.stopKeep = stop
	} else {
		w.keepCtx = e.bgCtx
		w.stopKeep = nil
	}
	if auth.AccessToken != "" {
		w.auth = auth
	}
	return true
}

func (e *Engine) releaseOwnerLocked(ctx context.Context, w *accountWorker) {
	if w.stopKeep != nil {
		w.stopKeep()
		w.stopKeep = nil
	}
	w.keepCtx = nil
	if w.releaseOwner != nil {
		w.releaseOwner(ctx)
		w.releaseOwner = nil
	}
	w.ownerLock = nil
	w.holdingOwner = false
	w.bootDispatched = false
	w.auth.zero()
}

func (e *Engine) runColdBootHandshakes(ctx context.Context, accountID int64, auth accountAuthSnapshot, st ClientState) {
	if ctx.Err() != nil || e.shuttingDown.Load() {
		return
	}
	if _, held := e.ownerAuthSnapshot(accountID); !held {
		return
	}
	nowMs := e.nowMs()
	kState := keyClientState(accountID)
	if raw, ok := e.store.getFresh(ctx, kState, TTLClientState); ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	}

	// Boot 2: POST /backend-api/wham/statsig/bootstrap (if not yet fetched recently)
	if st.LastStatsigMs == 0 || nowMs-st.LastStatsigMs >= e.statsigInterval.Milliseconds() {
		if !e.fetchStatsigBootstrapBackground(ctx, accountID, auth, "bootstrap", &st) {
			return
		}
	}

	// Boot 3: GET /backend-api/codex/models?client_version=0.179.0
	if st.LastModelsMs == 0 || nowMs-st.LastModelsMs >= e.modelsInterval.Milliseconds() {
		if !e.fetchModelsWithState(ctx, accountID, auth, &st) {
			return
		}
	}

	// Boot 4: GET /backend-api/wham/settings/user (once per client boot lifecycle!)
	if !st.SettingsFetched {
		if !e.fetchUserSettingsBackground(ctx, accountID, auth, &st) {
			return
		}
	}

	// Boot 5: GET /backend-api/wham/config/bundle (ONLY for the 13 managed business/edu/enterprise/sci plans!)
	if IsManagedConfigPlan(st.PlanType) && (st.LastBundleMs == 0 || nowMs-st.LastBundleMs >= e.bundleInterval.Milliseconds()) {
		_ = e.fetchConfigBundleBackground(ctx, accountID, auth, &st)
	}
}

func (w *accountWorker) ownerKeepDone(bgCtx context.Context) <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.holdingOwner && w.keepCtx != nil && w.keepCtx != bgCtx {
		return w.keepCtx.Done()
	}
	return nil
}

func (e *Engine) stillHoldingOwner(ctx context.Context, w *accountWorker) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || !w.holdingOwner {
		return false
	}
	if w.keepCtx != nil && w.keepCtx.Err() != nil {
		e.releaseOwnerLocked(ctx, w)
		return false
	}
	return true
}

func (e *Engine) runAccountOwnerLoop(w *accountWorker) {
	defer e.wg.Done()
	checkInterval := min(e.otlpInterval, max(e.ownerLockTTL/3, 5*time.Millisecond), 10*time.Second)
	if checkInterval < 5*time.Millisecond {
		checkInterval = 5 * time.Millisecond
	}
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()

	lastOTLPMs := e.nowMs()
	for {
		keepDone := w.ownerKeepDone(e.bgCtx)
		select {
		case <-e.bgCtx.Done():
			return
		case <-w.stopCh:
			return
		case <-keepDone:
			if e.stepAccountOwner(e.bgCtx, w, &lastOTLPMs, false) {
				return
			}
		case ack := <-w.wakeCh:
			stop := e.stepAccountOwner(e.bgCtx, w, &lastOTLPMs, true)
			if ack != nil {
				close(ack)
			}
			if stop {
				return
			}
		case <-ticker.C:
			if e.stepAccountOwner(e.bgCtx, w, &lastOTLPMs, false) {
				return
			}
		}
	}
}

func (e *Engine) stepAccountOwner(ctx context.Context, w *accountWorker, lastOTLPMs *int64, forceCheck bool) (stopWorker bool) {
	if ctx.Err() != nil || e.shuttingDown.Load() {
		return true
	}
	now := e.now()
	nowMs := now.UnixMilli()

	// Load latest ClientState from Redis / L1.
	kState := keyClientState(w.accountID)
	var st ClientState
	if raw, ok := e.store.getFresh(ctx, kState, TTLClientState); ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	} else if rawL1, okL1 := e.store.getL1(kState); okL1 && len(rawL1) > 0 {
		_ = json.Unmarshal(rawL1, &st)
	}

	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return true
	}
	lastActiveMs := cmp.Or(st.LastActiveMs, w.lastWokenMs)
	idle := lastActiveMs > 0 && nowMs-lastActiveMs >= e.idleTimeout.Milliseconds()

	// Check if our owner lock was lost via Lock.Keep cancellation.
	if w.holdingOwner && w.keepCtx != nil && w.keepCtx.Err() != nil {
		e.releaseOwnerLocked(ctx, w)
	}
	// Standby takeover attempt: if not currently holding owner lock and not shutting down,
	// try to acquire telemetry:owner:<acct_id> (e.g. after previous owner node shut down
	// so unauthenticated OTLP & /v1/rgstr shards are exported without loss).
	if !w.holdingOwner && !idle {
		e.tryAcquireOwnerLocked(ctx, w, accountAuthSnapshot{})
	}
	holding := w.holdingOwner
	persona := w.persona
	auth := w.auth
	if idle && !holding {
		w.stopped = true
		close(w.stopCh)
		w.auth.zero()
		w.mu.Unlock()
		e.removeOwnerWorker(w.accountID, w)
		return true
	}
	w.mu.Unlock()

	if !holding {
		return false
	}
	if auth.AccessToken == "" {
		auth, persona = e.refreshHeldOwnerAuth(ctx, w)
	}

	// 15m idle auto-shutdown on the active owner node:
	// harvest ALL remaining shards (including current minute!), flush OTLP & /v1/rgstr,
	// reset ClientState boot markers so the next session runs a fresh cold-boot,
	// delete cli:auth:<acct_id> from Redis & L1, zero credentials, release telemetry:owner:<acct_id>, and terminate worker!
	if idle {
		_ = e.flushLocalShardsAndDirty(ctx)
		e.harvestAndExportShards(ctx, w.accountID, persona, st.StatsigUser, now, true)

		// Re-check fresh ClientState in case a new request arrived concurrently during final harvest.
		if rawAfter, okAfter := e.store.getFresh(ctx, kState, TTLClientState); okAfter && len(rawAfter) > 0 {
			var afterSt ClientState
			if json.Unmarshal(rawAfter, &afterSt) == nil && afterSt.LastActiveMs > 0 &&
				e.nowMs()-afterSt.LastActiveMs < e.idleTimeout.Milliseconds() {
				return false
			}
			st = afterSt
		}

		e.deleteClientAuth(ctx, w.accountID)
		resetSt := ClientState{
			PlanType:           st.PlanType,
			ModelsETag:         st.ModelsETag,
			StatsigUser:        st.StatsigUser,
			LastTokenHash:      st.LastTokenHash,
			RetiredTokenHashes: st.RetiredTokenHashes,
		}
		if b, err := json.Marshal(resetSt); err == nil {
			_ = e.store.writeNow(ctx, pluginsdk.KVItem{Key: kState, Value: b, TTL: TTLClientState})
			e.store.publishState(ctx, BroadcastEventClientStateSync, kState, b, TTLClientState)
		}

		w.mu.Lock()
		e.releaseOwnerLocked(ctx, w)
		if !w.stopped {
			w.stopped = true
			close(w.stopCh)
		}
		w.mu.Unlock()
		e.removeOwnerWorker(w.accountID, w)
		return true
	}

	// 1. Every 60s (or when nudged across a sealed minute boundary): verify account is still
	// enabled, then harvest sealed historical minute buckets (<= current_min - 1).
	crossedMinute := forceCheck && (now.Unix()/60 > (*lastOTLPMs/1000)/60)
	if crossedMinute || nowMs-*lastOTLPMs >= e.otlpInterval.Milliseconds() {
		if !e.stillHoldingOwner(ctx, w) {
			return false
		}
		*lastOTLPMs = nowMs
		if !e.isAccountStillEnabled(ctx, w.accountID) {
			e.abortOwnerOnDisabledOrAuthError(ctx, w)
			return true
		}
		_ = e.flushLocalShardsAndDirty(ctx)
		e.harvestAndExportShards(ctx, w.accountID, persona, st.StatsigUser, now, false)
	}

	accountsCheckDue := st.AccountsCheckDueMs > 0 && nowMs >= st.AccountsCheckDueMs
	modelsDue := st.LastModelsMs > 0 && nowMs-st.LastModelsMs >= e.modelsInterval.Milliseconds()
	statsigDue := st.LastStatsigMs > 0 && nowMs-st.LastStatsigMs >= e.statsigInterval.Milliseconds()
	bundleDue := IsManagedConfigPlan(st.PlanType) && st.LastBundleMs > 0 && nowMs-st.LastBundleMs >= e.bundleInterval.Milliseconds()
	if accountsCheckDue || modelsDue || statsigDue || bundleDue {
		if !e.stillHoldingOwner(ctx, w) {
			return false
		}
		auth, _ = e.refreshHeldOwnerAuth(ctx, w)
	}

	// Authenticated heartbeats require live credentials on the owner node (or in Redis cli:auth:<acct_id>).
	if auth.AccessToken == "" {
		return false
	}

	// 1b. Every [30m, 60m] while continuously active: refresh GET /backend-api/wham/accounts/check in background.
	if accountsCheckDue {
		if !e.stillHoldingOwner(ctx, w) {
			return false
		}
		if !e.isAccountStillEnabled(ctx, w.accountID) {
			e.abortOwnerOnDisabledOrAuthError(ctx, w)
			return true
		}
		if !e.fetchAccountsCheckBackground(ctx, w.accountID, auth, &st) {
			return true
		}
	}

	// 2. Every 270s: verify account is still Enabled via zero-audit Host.ListAccounts, then refresh /codex/models.
	if modelsDue {
		if !e.stillHoldingOwner(ctx, w) {
			return false
		}
		if !e.isAccountStillEnabled(ctx, w.accountID) {
			e.abortOwnerOnDisabledOrAuthError(ctx, w)
			return true
		}
		if !e.fetchModelsWithState(ctx, w.accountID, auth, &st) {
			return true
		}
	}

	// 3. Every 10m: refresh POST /backend-api/wham/statsig/bootstrap and flush /v1/rgstr exposures if any.
	if statsigDue {
		if !e.stillHoldingOwner(ctx, w) {
			return false
		}
		if !e.isAccountStillEnabled(ctx, w.accountID) {
			e.abortOwnerOnDisabledOrAuthError(ctx, w)
			return true
		}
		if !e.fetchStatsigBootstrapBackground(ctx, w.accountID, auth, "refresh", &st) {
			return true
		}
	}

	// 4. Every 15m (strictly 13 managed plans only): refresh GET /backend-api/wham/config/bundle.
	if bundleDue {
		if !e.stillHoldingOwner(ctx, w) {
			return false
		}
		if !e.isAccountStillEnabled(ctx, w.accountID) {
			e.abortOwnerOnDisabledOrAuthError(ctx, w)
			return true
		}
		if !e.fetchConfigBundleBackground(ctx, w.accountID, auth, &st) {
			return true
		}
	}

	return false
}

func (e *Engine) removeOwnerWorker(accountID int64, w *accountWorker) {
	e.ownersMu.Lock()
	if e.owners[accountID] == w {
		delete(e.owners, accountID)
	}
	e.ownersMu.Unlock()
}

func (e *Engine) abortOwnerOnDisabledOrAuthError(ctx context.Context, w *accountWorker) {
	e.deleteClientAuth(ctx, w.accountID)
	w.mu.Lock()
	e.releaseOwnerLocked(ctx, w)
	if !w.stopped {
		w.stopped = true
		close(w.stopCh)
	}
	w.mu.Unlock()
	e.removeOwnerWorker(w.accountID, w)
}

func (e *Engine) abortOwnerAccountCluster(ctx context.Context, accountID int64) {
	if accountID <= 0 {
		return
	}
	e.deleteClientAuth(ctx, accountID)
	e.ownersMu.Lock()
	w := e.owners[accountID]
	e.ownersMu.Unlock()
	if w != nil {
		e.abortOwnerOnDisabledOrAuthError(ctx, w)
	}
	e.store.publishState(ctx, BroadcastEventOwnerAuthAbort, keyOwnerAbort(accountID), []byte("1"), 5*time.Second)
}

// StopAllOwners immediately stops all active/standby per-account telemetry workers,
// deletes shared cli:auth:<acct_id> entries, zeroes in-memory credentials, and releases
// held owner locks without shutting down the shared state/cookie/session-pool engine
// (used when telemetry_enabled is turned off).
func (e *Engine) StopAllOwners(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	e.clearAllAuthMemo()
	e.ownersMu.Lock()
	owners := make([]*accountWorker, 0, len(e.owners))
	for _, w := range e.owners {
		owners = append(owners, w)
	}
	clear(e.owners)
	e.ownersMu.Unlock()

	for _, w := range owners {
		e.deleteClientAuth(ctx, w.accountID)
		w.mu.Lock()
		e.releaseOwnerLocked(ctx, w)
		if !w.stopped {
			w.stopped = true
			close(w.stopCh)
		}
		w.mu.Unlock()
	}
}

func (e *Engine) isAccountStillEnabled(ctx context.Context, accountID int64) bool {
	if e.host == nil {
		return true
	}
	cursor := ""
	for {
		list, next, err := e.host.ListAccounts(ctx, pluginsdk.AccountQuery{
			Cursor:          cursor,
			Limit:           200,
			IncludeInactive: true,
		})
		if err != nil {
			if status.Code(err) == codes.Unimplemented {
				return true
			}
			// Transient host RPC failure: do not drop lease prematurely.
			return true
		}
		for _, a := range list {
			if a.ID == accountID {
				return a.Enabled && (a.Status == "" || a.Status == "active")
			}
		}
		if next == "" || next == cursor {
			// Account deleted or no longer belongs to this plugin.
			return false
		}
		cursor = next
	}
}

// harvestAndExportShards discovers active nodes via KV.List("otel:node:<acct_id>:"),
// batch-reads sealed minute shards via KVGetMany, deletes them via KVDeleteMany,
// and exports OTLP dual-POST metrics + Statsig /v1/rgstr exposures.
func (e *Engine) harvestAndExportShards(
	ctx context.Context,
	accountID int64,
	persona Persona,
	fallbackUser json.RawMessage,
	now time.Time,
	includeCurrentMinute bool,
) {
	if ctx.Err() != nil || e.shuttingDown.Load() {
		return
	}
	curMin := now.Unix() / 60
	maxMin := curMin - 1
	if includeCurrentMinute {
		maxMin = curMin
	}
	minStart := curMin - 16 // shards have 15m TTL

	merged := newOtelMinuteShard(maxMin, e.nodeID, now.UnixNano())

	if e.host == nil || e.host.KV() == nil {
		// Offline pure-memory fallback: drain local shards <= maxMin directly.
		e.shardsMu.Lock()
		if byMin := e.shards[accountID]; byMin != nil {
			for m, sh := range byMin {
				if m <= maxMin {
					merged.Merge(sh)
					delete(byMin, m)
				}
			}
		}
		e.shardsMu.Unlock()
		return
	}

	nodeIDs := e.discoverActiveOtelNodes(ctx, accountID)
	var candidateKeys []string
	for _, nid := range nodeIDs {
		for m := minStart; m <= maxMin; m++ {
			candidateKeys = append(candidateKeys, keyOtelShard(accountID, m, nid))
		}
	}
	if len(candidateKeys) == 0 {
		return
	}

	var harvestedKeys []string
	for chunk := range slices.Chunk(candidateKeys, protocol.KVBatchMaxKeys) {
		vals, err := pluginsdk.KVGetMany(ctx, e.host.KV(), Namespace, chunk)
		if err != nil || len(vals) != len(chunk) {
			continue
		}
		for i, kvVal := range vals {
			if !kvVal.Found || len(kvVal.Value) == 0 {
				continue
			}
			claimedRaw, claimed := e.claimAndDeleteShardKV(ctx, chunk[i], kvVal.Value)
			if !claimed || len(claimedRaw) == 0 {
				continue
			}
			var sh OtelMinuteShard
			if json.Unmarshal(claimedRaw, &sh) == nil {
				merged.Merge(&sh)
			}
			harvestedKeys = append(harvestedKeys, chunk[i])
		}
	}

	if len(harvestedKeys) == 0 {
		return
	}
	e.store.deleteL1(harvestedKeys...)

	if merged.HasMetrics() {
		payloads, err := BuildOTLPMetricPayloads(persona, merged, now.UnixNano())
		if err == nil {
			for _, body := range payloads {
				if e.shuttingDown.Load() {
					return
				}
				_, _ = e.postOTLPMetrics(ctx, accountID, body)
			}
		}
	}

	if len(merged.Exposures) > 0 && !e.shuttingDown.Load() {
		if body, err := BuildStatsigRgstrBody(merged.Exposures, fallbackUser); err == nil && len(body) > 0 {
			_, _ = e.postStatsigRgstr(ctx, accountID, body, now.UnixMilli())
		}
	}
}

func (e *Engine) discoverActiveOtelNodes(ctx context.Context, accountID int64) []string {
	seen := map[string]bool{safeKeySegment(e.nodeID, 96): true}
	prefix := keyOtelNodePrefix(accountID)
	cursor := ""
	for range 10 {
		keys, next, err := e.host.KV().List(ctx, Namespace, prefix, cursor, 100)
		if err != nil {
			break
		}
		for _, k := range keys {
			if nid := strings.TrimPrefix(k, prefix); nid != "" {
				seen[nid] = true
			}
		}
		if next == "" {
			break
		}
		cursor = next
	}
	out := make([]string, 0, len(seen))
	for nid := range seen {
		out = append(out, nid)
	}
	slices.Sort(out)
	return out
}

func (e *Engine) claimAndDeleteShardKV(ctx context.Context, key string, initial []byte) ([]byte, bool) {
	if e.host == nil || e.host.KV() == nil || len(initial) == 0 {
		return nil, false
	}
	kv := e.host.KV()
	cur := initial
	for range 8 {
		res, err := pluginsdk.KVCompareAndSwap(ctx, kv, Namespace, key, pluginsdk.KVCASRequest{
			ExpectFound: true,
			Expect:      cur,
			Delete:      true,
		})
		if errors.Is(err, pluginsdk.ErrKVCASUnsupported) {
			_ = kv.Delete(ctx, Namespace, key)
			return cur, true
		}
		if err != nil {
			return nil, false
		}
		if res.Swapped {
			return cur, true
		}
		if !res.Found || len(res.Current) == 0 {
			return nil, false
		}
		cur = res.Current
	}
	return nil, false
}

// ---------------------------------------------------------------- Companion Outbound HTTP Senders

func (e *Engine) sendBackgroundAccountRequest(ctx context.Context, req *pluginv1.SendAccountRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
	if e.host == nil {
		return nil, pluginsdk.ErrHostNotReady
	}
	e.sendMu.RLock()
	defer e.sendMu.RUnlock()
	if e.shuttingDown.Load() || e.bgCtx.Err() != nil {
		return nil, context.Canceled
	}
	req.Background = true
	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return pluginsdk.SendAccountRequest(rctx, e.host, req)
}

func (e *Engine) buildWhamHeaders(ctx context.Context, accountID int64, auth accountAuthSnapshot, targetURL, reqKind string, withOriginator bool) map[string]string {
	h := map[string]string{
		"user-agent":    auth.Persona.UserAgent,
		"authorization": "Bearer " + auth.AccessToken,
		"accept":        "*/*",
		ObsHeaderName:   (ObsContext{AccountID: accountID, ProxyFP: auth.ProxyFP, RequestKind: reqKind}).Encode(),
	}
	if withOriginator {
		h["originator"] = cmp.Or(auth.Persona.Originator, DefaultOriginator)
	}
	if auth.ChatGPTAccountID != "" {
		h["chatgpt-account-id"] = auth.ChatGPTAccountID
	}
	if auth.FedRAMP {
		h[fedRAMPHeaderName] = "true"
	}
	if IsChatGPTCookieTarget(targetURL, e.chatgptHost) {
		if c := e.loadCookieJar(ctx, accountID, auth.ProxyFP).HeaderValue(); c != "" {
			h["cookie"] = c
		}
	}
	return h
}

func isNonTurnObsRequestKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "test", "quota", "reset_list", "reset_consume",
		"accounts_check", "analytics_events", "models",
		"statsig_bootstrap", "settings_user", "config_bundle":
		return true
	default:
		return false
	}
}

func isAuthRejectedStatus(resp *pluginv1.ExecutionHTTPResponse) bool {
	if resp == nil {
		return false
	}
	st := resp.GetStatus()
	return st == http.StatusUnauthorized || st == http.StatusForbidden
}

func (e *Engine) checkTokenRejected(ctx context.Context, accountID int64, usedToken string) bool {
	if fresh, ok := e.loadFreshClientAuth(ctx, accountID); ok && fresh.AccessToken != "" && usedToken != "" && fresh.AccessToken != usedToken {
		e.updateHeldOwnerAuth(accountID, fresh)
		return false
	}
	e.abortOwnerAccountCluster(ctx, accountID)
	return true
}

func (e *Engine) checkAuthRejected(ctx context.Context, accountID int64, usedToken string, resp *pluginv1.ExecutionHTTPResponse) bool {
	if !isAuthRejectedStatus(resp) {
		return false
	}
	return e.checkTokenRejected(ctx, accountID, usedToken)
}

func (e *Engine) postAnalyticsEvents(ctx context.Context, accountID int64, auth accountAuthSnapshot, payload []byte) (*pluginv1.ExecutionHTTPResponse, error) {
	targetURL := e.chatgptURL("/backend-api/codex/analytics-events/events")
	h := e.buildWhamHeaders(ctx, accountID, auth, targetURL, "analytics_events", true)
	h["content-type"] = "application/json"
	resp, err := e.sendBackgroundAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId:  accountID,
		Method:     http.MethodPost,
		Url:        targetURL,
		Headers:    h,
		Body:       payload,
		Background: true,
	})
	if err == nil {
		e.checkAuthRejected(ctx, accountID, auth.AccessToken, resp)
	}
	return resp, err
}

func (e *Engine) fetchAccountsCheckBackground(ctx context.Context, accountID int64, auth accountAuthSnapshot, st *ClientState) bool {
	targetURL := e.chatgptURL("/backend-api/wham/accounts/check")
	h := e.buildWhamHeaders(ctx, accountID, auth, targetURL, "accounts_check", false)
	h["user-agent"] = auth.Persona.WhamUserAgent

	resp, err := e.sendBackgroundAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId:  accountID,
		Method:     http.MethodGet,
		Url:        targetURL,
		Headers:    h,
		Background: true,
	})
	nowMs := e.nowMs()
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return false
		}
		st.AccountsCheckDueMs = nowMs + randomJitterMs(30*time.Minute, 60*time.Minute)
		e.saveClientState(ctx, accountID, st)
		return true
	}
	if e.checkAuthRejected(ctx, accountID, auth.AccessToken, resp) {
		return false
	}
	if isAuthRejectedStatus(resp) {
		return true
	}
	st.AccountsCheckDueMs = nowMs + randomJitterMs(30*time.Minute, 60*time.Minute)
	if resp != nil && resp.GetStatus() >= 200 && resp.GetStatus() < 300 {
		if pt := ParseAccountsCheckPlanType(resp.GetBody(), auth.ChatGPTAccountID); pt != "" {
			st.PlanType = pt
		}
	}
	e.saveClientState(ctx, accountID, st)
	return true
}

func (e *Engine) fetchModelsBackground(ctx context.Context, accountID int64, auth accountAuthSnapshot) {
	if fresh, ok := e.loadFreshClientAuth(ctx, accountID); ok {
		e.updateHeldOwnerAuth(accountID, fresh)
		auth = fresh
	}
	var st ClientState
	kState := keyClientState(accountID)
	if raw, ok := e.store.getFresh(ctx, kState, TTLClientState); ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	}
	_ = e.fetchModelsWithState(ctx, accountID, auth, &st)
}

func (e *Engine) fetchModelsWithState(ctx context.Context, accountID int64, auth accountAuthSnapshot, st *ClientState) bool {
	rawVer := cmp.Or(auth.Persona.AppVersion, e.officialVersion)
	ver := url.QueryEscape(rawVer)
	targetURL := e.chatgptURL("/backend-api/codex/models?client_version=" + ver)
	// /codex/models carries version (from ModelProviderInfo::to_api_provider),
	// authorization, chatgpt-account-id, originator, user-agent, accept, cookie;
	// STRICTLY NO x-codex-beta-features or x-codex-installation-id.
	h := e.buildWhamHeaders(ctx, accountID, auth, targetURL, "models", true)
	h["version"] = rawVer

	start := e.now()
	resp, err := e.sendBackgroundAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId:  accountID,
		Method:     http.MethodGet,
		Url:        targetURL,
		Headers:    h,
		Background: true,
	})
	end := e.now()
	durMs := float64(max(end.Sub(start).Milliseconds(), 0))
	e.recordShardMutation(accountID, end, func(sh *OtelMinuteShard) {
		sh.AddDurationMs("codex.remote_models.fetch_update.duration_ms", durMs, map[string]string{"auth_mode": "chatgpt"}, end.UnixNano())
	})
	if err != nil {
		return !errors.Is(err, context.Canceled)
	}
	if e.checkAuthRejected(ctx, accountID, auth.AccessToken, resp) {
		return false
	}
	if isAuthRejectedStatus(resp) {
		return true
	}
	st.LastModelsMs = end.UnixMilli()
	e.saveClientState(ctx, accountID, st)
	return true
}

func (e *Engine) fetchStatsigBootstrapBackground(ctx context.Context, accountID int64, auth accountAuthSnapshot, op string, st *ClientState) bool {
	targetURL := e.chatgptURL("/backend-api/wham/statsig/bootstrap")
	// /wham/statsig/bootstrap carries NO originator and NO x-codex-*.
	h := e.buildWhamHeaders(ctx, accountID, auth, targetURL, "statsig_bootstrap", false)
	h["content-type"] = "application/json"

	body, err := BuildStatsigBootstrapBody(auth.Persona, cmp.Or(auth.InstallationID, AccountInstallationID(accountID)))
	if err != nil {
		return true
	}

	start := e.now()
	resp, sendErr := e.sendBackgroundAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId:  accountID,
		Method:     http.MethodPost,
		Url:        targetURL,
		Headers:    h,
		Body:       body,
		Background: true,
	})
	end := e.now()
	durMs := float64(max(end.Sub(start).Milliseconds(), 0))

	if sendErr != nil && errors.Is(sendErr, context.Canceled) {
		return false
	}
	if e.checkAuthRejected(ctx, accountID, auth.AccessToken, resp) {
		return false
	}
	if isAuthRejectedStatus(resp) {
		return true
	}

	statusCode := 0
	if resp != nil {
		statusCode = int(resp.GetStatus())
	}
	ok2xx := sendErr == nil && statusCode >= 200 && statusCode < 300
	var parsed StatsigBootstrapResult
	var parsedOK bool
	if ok2xx {
		parsed, parsedOK = ParseStatsigBootstrapResponse(resp.GetBody(), end.UnixMilli())
	}

	tags := map[string]string{
		"operation":        op,
		"result":           "success",
		"failure_category": "none",
	}
	if !ok2xx {
		tags["result"] = "error"
		if statusCode > 0 {
			tags["failure_category"] = "http"
			tags["http_status"] = strconv.Itoa(statusCode)
		} else {
			tags["failure_category"] = "network"
			tags["http_status"] = "none"
		}
	}

	e.recordShardMutation(accountID, end, func(sh *OtelMinuteShard) {
		sh.AddCounter("codex.statsig.update.count", 1, tags, end.UnixNano())
		sh.AddDurationMs("codex.statsig.update.duration", durMs, tags, end.UnixNano())
		if ok2xx && parsedOK {
			sh.AddHistogram("codex.statsig.snapshot.gates", float64(parsed.GateCount), tags, end.UnixNano())
			sh.AddHistogram("codex.statsig.snapshot.configs", float64(parsed.ConfigCount), tags, end.UnixNano())
		}
	})

	st.LastStatsigMs = end.UnixMilli()
	if len(parsed.UserJSON) > 0 {
		st.StatsigUser = parsed.UserJSON
	}
	e.saveClientState(ctx, accountID, st)

	if ok2xx && len(parsed.Exposures) > 0 && !e.shuttingDown.Load() {
		if rgstrBody, rerr := BuildStatsigRgstrBody(parsed.Exposures, st.StatsigUser); rerr == nil && len(rgstrBody) > 0 {
			_, _ = e.postStatsigRgstr(ctx, accountID, rgstrBody, end.UnixMilli())
		}
	}
	return true
}

func (e *Engine) fetchUserSettingsBackground(ctx context.Context, accountID int64, auth accountAuthSnapshot, st *ClientState) bool {
	targetURL := e.chatgptURL("/backend-api/wham/settings/user")
	h := e.buildWhamHeaders(ctx, accountID, auth, targetURL, "settings_user", false)
	h["cache-control"] = "no-cache, no-store"

	resp, err := e.sendBackgroundAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId:  accountID,
		Method:     http.MethodGet,
		Url:        targetURL,
		Headers:    h,
		Background: true,
	})
	if err != nil {
		return !errors.Is(err, context.Canceled)
	}
	if e.checkAuthRejected(ctx, accountID, auth.AccessToken, resp) {
		return false
	}
	if isAuthRejectedStatus(resp) {
		return true
	}
	st.SettingsFetched = true
	e.saveClientState(ctx, accountID, st)
	return true
}

func (e *Engine) fetchConfigBundleBackground(ctx context.Context, accountID int64, auth accountAuthSnapshot, st *ClientState) bool {
	if !IsManagedConfigPlan(st.PlanType) {
		return true
	}
	targetURL := e.chatgptURL("/backend-api/wham/config/bundle")
	h := e.buildWhamHeaders(ctx, accountID, auth, targetURL, "config_bundle", false)

	resp, err := e.sendBackgroundAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId:  accountID,
		Method:     http.MethodGet,
		Url:        targetURL,
		Headers:    h,
		Background: true,
	})
	if err != nil {
		return !errors.Is(err, context.Canceled)
	}
	if e.checkAuthRejected(ctx, accountID, auth.AccessToken, resp) {
		return false
	}
	if isAuthRejectedStatus(resp) {
		return true
	}
	st.LastBundleMs = e.nowMs()
	e.saveClientState(ctx, accountID, st)
	return true
}

func (e *Engine) postOTLPMetrics(ctx context.Context, accountID int64, body []byte) (*pluginv1.ExecutionHTTPResponse, error) {
	// Strictly NO OAuth Authorization, NO ChatGPT Cookie, NO originator, NO TUI User-Agent!
	headers := map[string]string{
		StatsigOTLPAPIKeyHeader: StatsigOTLPAPIKey,
		"content-type":          "application/json",
		"user-agent":            OtelExporterUA,
		"accept":                "*/*",
	}
	return e.sendBackgroundAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId:  accountID,
		Method:     http.MethodPost,
		Url:        e.statsigOTLP,
		Headers:    headers,
		Body:       body,
		Background: true,
	})
}

func (e *Engine) postStatsigRgstr(ctx context.Context, accountID int64, body []byte, nowMs int64) (*pluginv1.ExecutionHTTPResponse, error) {
	// Strictly Accept-Encoding: identity, NO OAuth Authorization, NO Cookie, NO originator, NO TUI User-Agent!
	headers := map[string]string{
		"accept-encoding":     "identity",
		"content-type":        "application/json",
		"accept":              "*/*",
		"statsig-api-key":     StatsigClientSDKKey,
		"statsig-client-time": strconv.FormatInt(nowMs, 10),
		"statsig-sdk-type":    StatsigSDKType,
		"statsig-sdk-version": StatsigSDKVersion,
	}
	return e.sendBackgroundAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId:  accountID,
		Method:     http.MethodPost,
		Url:        e.statsigRgstr,
		Headers:    headers,
		Body:       body,
		Background: true,
	})
}

func (e *Engine) saveClientState(ctx context.Context, accountID int64, st *ClientState) {
	k := keyClientState(accountID)
	if raw, ok := e.store.readBackendOnly(ctx, k); ok && len(raw) > 0 {
		var cur ClientState
		if json.Unmarshal(raw, &cur) == nil {
			mergeClientState(st, &cur)
		}
	}
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	_ = e.store.writeNow(ctx, pluginsdk.KVItem{
		Key:   k,
		Value: b,
		TTL:   TTLClientState,
	})
	e.store.publishState(ctx, BroadcastEventClientStateSync, k, b, TTLClientState)
}

func tokenShortHash(tok string) string {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:16])
}

func appendRetiredTokenHash(list []string, h string) []string {
	if h == "" {
		return list
	}
	if slices.Contains(list, h) {
		return list
	}
	list = append(list, h)
	if len(list) > maxRetiredTokenHashes {
		list = append([]string(nil), list[len(list)-maxRetiredTokenHashes:]...)
	}
	return list
}

func (e *Engine) shouldSaveClientAuth(accountID int64, auth accountAuthSnapshot, stateDirty bool, nowMs int64) bool {
	if accountID <= 0 || auth.AccessToken == "" {
		return false
	}
	if stateDirty {
		return true
	}
	b, err := json.Marshal(auth)
	if err != nil {
		return false
	}
	dig := sha256.Sum256(b)
	e.authMemoMu.Lock()
	memo, ok := e.authMemo[accountID]
	e.authMemoMu.Unlock()
	return !ok || memo.digest != dig || nowMs-memo.savedAtMs >= activeWriteStep
}

func (e *Engine) touchClientAuthTTL(ctx context.Context, accountID int64) {
	if accountID <= 0 {
		return
	}
	k := keyClientAuth(accountID)
	raw, ok := e.store.readBackendOnly(ctx, k)
	if !ok || len(raw) == 0 {
		return
	}
	_ = e.store.writeBackendOnly(ctx, pluginsdk.KVItem{
		Key:   k,
		Value: raw,
		TTL:   TTLClientAuth,
	})
}

func (e *Engine) saveClientAuth(ctx context.Context, accountID int64, auth accountAuthSnapshot, cliState *ClientState, nowMs int64) accountAuthSnapshot {
	if accountID <= 0 || auth.AccessToken == "" {
		return auth
	}
	curHash := tokenShortHash(auth.AccessToken)
	k := keyClientAuth(accountID)
	if existing, ok := e.loadFreshClientAuth(ctx, accountID); ok && existing.AccessToken != "" && existing.AccessToken != auth.AccessToken {
		var freshSt ClientState
		if rawSt, okSt := e.store.readBackendOnly(ctx, keyClientState(accountID)); okSt && len(rawSt) > 0 {
			_ = json.Unmarshal(rawSt, &freshSt)
		}
		if curHash != "" && (slices.Contains(freshSt.RetiredTokenHashes, curHash) || (cliState != nil && slices.Contains(cliState.RetiredTokenHashes, curHash))) {
			return existing
		}
		exHash := tokenShortHash(existing.AccessToken)
		if cliState != nil && exHash != "" && exHash != curHash {
			cliState.RetiredTokenHashes = appendRetiredTokenHash(cliState.RetiredTokenHashes, exHash)
			cliState.LastTokenHash = curHash
			e.saveClientState(ctx, accountID, cliState)
		}
	}
	b, err := json.Marshal(auth)
	if err != nil {
		return auth
	}
	dig := sha256.Sum256(b)
	_ = e.store.writeBackendOnly(ctx, pluginsdk.KVItem{
		Key:   k,
		Value: b,
		TTL:   TTLClientAuth,
	})
	e.authMemoMu.Lock()
	e.authMemo[accountID] = savedAuthDigest{digest: dig, savedAtMs: nowMs}
	e.authMemoMu.Unlock()
	// Publish empty payload so plaintext credentials never traverse Pub/Sub or peer L1 caches.
	e.store.publishState(ctx, BroadcastEventClientStateSync, k, nil, TTLClientAuth)
	return auth
}

func (e *Engine) loadFreshClientAuth(ctx context.Context, accountID int64) (accountAuthSnapshot, bool) {
	if accountID <= 0 {
		return accountAuthSnapshot{}, false
	}
	raw, ok := e.store.readBackendOnly(ctx, keyClientAuth(accountID))
	if !ok || len(raw) == 0 {
		return accountAuthSnapshot{}, false
	}
	var snap accountAuthSnapshot
	if json.Unmarshal(raw, &snap) != nil || snap.AccessToken == "" {
		return accountAuthSnapshot{}, false
	}
	return snap, true
}

func (e *Engine) refreshHeldOwnerAuth(ctx context.Context, w *accountWorker) (accountAuthSnapshot, Persona) {
	if fresh, ok := e.loadFreshClientAuth(ctx, w.accountID); ok {
		w.mu.Lock()
		if !w.stopped && w.holdingOwner {
			w.auth = fresh
			w.persona = fresh.Persona
			w.proxyFP = fresh.ProxyFP
			w.installID = fresh.InstallationID
		}
		auth := w.auth
		persona := w.persona
		w.mu.Unlock()
		return auth, persona
	}
	w.mu.Lock()
	if e.host != nil && e.host.KV() != nil {
		w.auth.zero()
	}
	auth := w.auth
	persona := w.persona
	w.mu.Unlock()
	return auth, persona
}

func (e *Engine) deleteClientAuth(ctx context.Context, accountID int64) {
	if accountID <= 0 {
		return
	}
	e.clearAuthMemo(accountID)
	k := keyClientAuth(accountID)
	_ = e.store.deleteNow(ctx, k)
	e.store.publishState(ctx, BroadcastEventClientStateSync, k, nil, TTLClientAuth)
}

func mergeClientState(dst *ClientState, src *ClientState) {
	if dst == nil || src == nil {
		return
	}
	if dst.PlanType == "" && src.PlanType != "" {
		dst.PlanType = src.PlanType
	}
	if dst.BootedAtMs == 0 || (src.BootedAtMs > 0 && src.BootedAtMs < dst.BootedAtMs) {
		dst.BootedAtMs = src.BootedAtMs
	}
	if src.LastActiveMs > dst.LastActiveMs {
		dst.LastActiveMs = src.LastActiveMs
	}
	if src.AccountsCheckDueMs > dst.AccountsCheckDueMs {
		dst.AccountsCheckDueMs = src.AccountsCheckDueMs
	}
	if src.LastModelsMs > dst.LastModelsMs {
		dst.LastModelsMs = src.LastModelsMs
	}
	if src.ModelsETag != "" {
		dst.ModelsETag = src.ModelsETag
	}
	if src.LastStatsigMs > dst.LastStatsigMs {
		dst.LastStatsigMs = src.LastStatsigMs
	}
	if len(dst.StatsigUser) == 0 && len(src.StatsigUser) > 0 {
		dst.StatsigUser = src.StatsigUser
	}
	if src.SettingsFetched {
		dst.SettingsFetched = true
	}
	if src.LastBundleMs > dst.LastBundleMs {
		dst.LastBundleMs = src.LastBundleMs
	}
	for _, h := range src.RetiredTokenHashes {
		dst.RetiredTokenHashes = appendRetiredTokenHash(dst.RetiredTokenHashes, h)
	}
	if dst.LastTokenHash == "" && src.LastTokenHash != "" && !slices.Contains(dst.RetiredTokenHashes, src.LastTokenHash) {
		dst.LastTokenHash = src.LastTokenHash
	} else if slices.Contains(dst.RetiredTokenHashes, dst.LastTokenHash) && src.LastTokenHash != "" && !slices.Contains(dst.RetiredTokenHashes, src.LastTokenHash) {
		dst.LastTokenHash = src.LastTokenHash
	}
}

// RecordStatsigExposure records a Statsig gate exposure into the account's current
// minute shard so the active owner node flushes it to POST /v1/rgstr?k=...
func (e *Engine) RecordStatsigExposure(accountID int64, gate string, value bool, ruleID string) {
	if accountID <= 0 || e.shuttingDown.Load() || strings.TrimSpace(gate) == "" {
		return
	}
	now := e.now()
	valStr := "false"
	if value {
		valStr = "true"
	}
	e.recordShardMutation(accountID, now, func(sh *OtelMinuteShard) {
		sh.AddExposure(StatsigExposureEvent{
			EventName: "statsig::gate_exposure",
			Time:      now.UnixMilli(),
			Metadata: map[string]string{
				"gate":      strings.TrimSpace(gate),
				"gateValue": valStr,
				"ruleID":    cmp.Or(strings.TrimSpace(ruleID), "default"),
				"reason":    "Bootstrap:Recognized",
			},
			SecondaryExposures: []any{},
		})
	})
}

// WaitAsync drains all queued wire observations and background HTTP tasks
// without forcing an early flush of local in-memory OTel minute shards.
func (e *Engine) WaitAsync(ctx context.Context) error {
	if e.shuttingDown.Load() {
		return nil
	}
	e.ensureWorkersStarted()
	obsAck := make(chan struct{})
	select {
	case e.obsCh <- obsAck:
		select {
		case <-obsAck:
		case <-ctx.Done():
			return ctx.Err()
		case <-e.bgCtx.Done():
			return e.bgCtx.Err()
		}
	case <-ctx.Done():
		return ctx.Err()
	case <-e.bgCtx.Done():
		return e.bgCtx.Err()
	}

	sendAck := make(chan struct{})
	select {
	case e.asyncSendCh <- func(context.Context) { close(sendAck) }:
		select {
		case <-sendAck:
		case <-ctx.Done():
			return ctx.Err()
		case <-e.bgCtx.Done():
			return e.bgCtx.Err()
		}
	case <-ctx.Done():
		return ctx.Err()
	case <-e.bgCtx.Done():
		return e.bgCtx.Err()
	}
	return nil
}

// Flush drains all queued wire observations, background tasks, and flushes any
// staged local KV/OTel shard writes to Host.KV.
func (e *Engine) Flush(ctx context.Context) error {
	if err := e.WaitAsync(ctx); err != nil {
		return err
	}
	return e.flushLocalShardsAndDirty(ctx)
}

// TriggerOwnerTick wakes all active/standby per-account owner loops to evaluate
// due timers against Clock() immediately and waits until the tick completes.
func (e *Engine) TriggerOwnerTick(ctx context.Context) {
	if e.shuttingDown.Load() {
		return
	}
	_ = e.Flush(ctx)
	e.ownersMu.Lock()
	workers := make([]*accountWorker, 0, len(e.owners))
	for _, w := range e.owners {
		workers = append(workers, w)
	}
	e.ownersMu.Unlock()

	for _, w := range workers {
		if w.isStopped() {
			continue
		}
		ack := make(chan struct{})
		select {
		case w.wakeCh <- ack:
			select {
			case <-ack:
			case <-ctx.Done():
				return
			case <-e.bgCtx.Done():
				return
			}
		case <-ctx.Done():
			return
		case <-e.bgCtx.Done():
			return
		}
	}
}

// Shutdown cancels all background goroutines, flushes un-flushed local KV entries and
// CAS-merges local OTel minute shards to Redis, releases all held locks, and zeroes all
// in-memory credentials within a bounded deadline that stays below the host's 3.0s killProc cap.
// It STRICTLY NEVER initiates any HTTP or SendAccountRequest calls.
func (e *Engine) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	budget := shutdownHardLimit
	if dl, ok := ctx.Deadline(); ok {
		rem := time.Until(dl) - 250*time.Millisecond
		budget = min(budget, max(rem, 350*time.Millisecond))
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), budget)
	defer cancel()

	// 1. Flip shuttingDown and cancel bgCtx FIRST, then take exclusive sendMu write lock
	// so any in-flight SendAccountRequest exits and ZERO new SendAccountRequest calls can ever start.
	e.shuttingDown.Store(true)
	e.bgCancel()
	e.sendMu.Lock()
	e.sendMu.Unlock()
	e.clearAllAuthMemo()

	// 2. Stop all account owner loops and wait for worker goroutines (bounded to 2/3 of sctx so flush & lock release always retain live budget).
	e.ownersMu.Lock()
	owners := make([]*accountWorker, 0, len(e.owners))
	for _, w := range e.owners {
		owners = append(owners, w)
	}
	clear(e.owners)
	e.ownersMu.Unlock()

	for _, w := range owners {
		w.mu.Lock()
		if !w.stopped {
			w.stopped = true
			close(w.stopCh)
		}
		if w.stopKeep != nil {
			w.stopKeep()
			w.stopKeep = nil
		}
		w.auth.zero()
		w.mu.Unlock()
	}

	waitCtx, waitCancel := context.WithTimeout(sctx, budget*2/3)
	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-waitCtx.Done():
	}
	waitCancel()

	// 3. Drain any remaining stdout observations in obsCh purely into local memory/dirty buffer
	// (ZERO HTTP calls because shuttingDown == true!) so no final turn shards are lost.
drainLoop:
	for {
		select {
		case item := <-e.obsCh:
			if obs, ok := item.(BridgeWireObservation); ok && obs.Kind == ObsKindTurnDone && obs.AccountID > 0 {
				rec := e.lookupTurnRecord(obs.AccountID, obs.LogicalThreadID, obs.ThreadID, obs.TurnID, true, obs.IsUpstreamFailure())
				_, persona, telemetryOn := e.resolveTurnTelemetryAuth(obs.AccountID, rec)
				if rec != nil {
					rec.zeroAll()
				}
				if telemetryOn {
					now := e.now()
					model := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Model }), "gpt-5")
					isPrewarm := (rec != nil && rec.IsPrewarm) || strings.EqualFold(obs.RequestKind, "prewarm")
					e.recordShardMutation(obs.AccountID, now, func(sh *OtelMinuteShard) {
						sh.RecordTurnMetrics(persona, model, isPrewarm, obs, now.UnixNano())
					})
				}
			} else if ack, ok := item.(chan struct{}); ok {
				close(ack)
			}
		default:
			break drainLoop
		}
	}

	// 4. Zero all in-memory turn auth records.
	e.turnsMu.Lock()
	for _, r := range e.turns {
		r.zeroAll()
	}
	clear(e.turns)
	e.turnsMu.Unlock()

	// 5. Flush all un-flushed local dirty KV entries + CAS-merge OTel minute shards.
	flushErr := e.flushLocalShardsAndDirty(sctx)

	// 6. Release all held telemetry:owner:<acct_id> locks so surviving nodes take over immediately.
	for _, w := range owners {
		w.mu.Lock()
		e.releaseOwnerLocked(sctx, w)
		w.mu.Unlock()
	}

	return flushErr
}

// ---------------------------------------------------------------- Small utilities

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func randomJitterMs(minDur, maxDur time.Duration) int64 {
	lo := minDur.Milliseconds()
	hi := maxDur.Milliseconds()
	if hi <= lo {
		return lo
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	n := int64(binary.LittleEndian.Uint64(b[:]) & 0x7fffffffffffffff)
	return lo + (n % (hi - lo + 1))
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
