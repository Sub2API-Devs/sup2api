package acp

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

const (
	DefaultIdleTimeout       = 15 * time.Minute
	DefaultRecycleTurns      = 250
	DefaultStreamIdleTimeout = 240 * time.Second
	defaultReapTick          = 30 * time.Second
	defaultAutoCompact       = "96%"
)

// PoolConfig configures the account-isolated `agy acp` process pool.
type PoolConfig struct {
	StateDir     string
	IdleTimeout  time.Duration
	MaxActive    int
	RecycleTurns int
	ReapInterval time.Duration
	// StreamIdleTimeout ends a turn whose subprocess reports nothing for this long; <= 0 means the default.
	StreamIdleTimeout time.Duration
}

// TurnInput carries all parameters for one ACP model generation turn.
type TurnInput struct {
	AccountID    int64
	AgyBin       string
	ProxyURL     string
	RequireProxy bool // refuse the turn when ProxyURL is empty
	Timezone     string
	Model        string
	Request      map[string]any
	Tokens       TokenSync
	CredVersion  uint64 // generation of Tokens in the account store; 0 when the caller does not track it
}

// TurnChunk represents one incremental thought, text, or tool-call part emitted during an ACP turn.
type TurnChunk struct {
	Thought          bool
	Text             string
	ToolCalls        []ToolCall
	ThoughtSignature string
}

// UsageStats carries normalized token counters returned at the end of an ACP turn.
type UsageStats struct {
	PromptTokens     int
	CandidatesTokens int
	ThoughtsTokens   int
	CachedTokens     int
}

// TurnResult summarizes a completed ACP turn along with any rotated credentials discovered in `.gemini`.
type TurnResult struct {
	ResponseID       string
	ModelVersion     string
	FinishReason     string
	ThoughtSignature string
	Usage            UsageStats
	RotatedRefresh   string
	DiscoveredEmail  string
}

// Pool manages per-account `agy acp` workers with LRU capacity eviction, 15m idle reaping, and turn recycling.
type Pool struct {
	stateDir   string
	streamIdle time.Duration
	stopCh     chan struct{}
	stopping   sync.WaitGroup // background stops of retired workers

	mu           sync.Mutex
	idleTimeout  time.Duration
	maxActive    int
	recycleTurns int
	workers      map[int64]*worker
	draining     map[*worker]func() // replaced workers that still run turns, with what to do once they stopped
	slots        map[int64]*accountSlot
	closed       bool
}

// NewPool creates and starts an isolated `agy acp` worker pool.
func NewPool(cfg PoolConfig) *Pool {
	p := &Pool{
		stateDir:     cfg.StateDir,
		streamIdle:   DefaultStreamIdleTimeout,
		idleTimeout:  cmp.Or(cfg.IdleTimeout, DefaultIdleTimeout),
		maxActive:    max(cfg.MaxActive, 0),
		recycleTurns: cmp.Or(cfg.RecycleTurns, DefaultRecycleTurns),
		workers:      make(map[int64]*worker),
		draining:     make(map[*worker]func()),
		slots:        make(map[int64]*accountSlot),
		stopCh:       make(chan struct{}),
	}
	if cfg.StreamIdleTimeout > 0 {
		p.streamIdle = cfg.StreamIdleTimeout
	}
	go p.reapLoop(cmp.Or(cfg.ReapInterval, defaultReapTick))
	return p
}

func (p *Pool) reapLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case now := <-ticker.C:
			p.mu.Lock()
			ttl := p.idleTimeout
			p.mu.Unlock()
			p.EvictIdle(ttl, now)
			p.PruneStateDirs(now, DefaultConversationRetention, DefaultMaxLogBytes)
		case <-p.stopCh:
			return
		}
	}
}

// Configure dynamically updates pool limits from HubSettings (0 disables idle reaping, capacity cap, or turn recycling).
func (p *Pool) Configure(idleTimeout time.Duration, maxActive, recycleTurns int) {
	p.mu.Lock()
	p.idleTimeout = max(idleTimeout, 0)
	p.maxActive = max(maxActive, 0)
	p.recycleTurns = max(recycleTurns, 0)
	limit := p.maxActive
	p.mu.Unlock()

	if limit > 0 {
		p.evictIdleToLimit(limit, 0)
	}
}

// ActiveSessionsCount returns the total number of live ACP sessions / active workers.
func (p *Pool) ActiveSessionsCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	total := 0
	for _, w := range p.workers {
		if w.alive.Load() {
			total += max(int(w.inFlight.Load()), 1)
		}
	}
	for w := range p.draining {
		total += int(w.inFlight.Load())
	}
	return total
}

// HasActiveWorker reports whether accountID currently has a running `agy acp` subprocess.
func (p *Pool) HasActiveWorker(accountID int64) bool {
	p.mu.Lock()
	w := p.workers[accountID]
	p.mu.Unlock()
	return w != nil && w.alive.Load()
}

// ExecuteTurn runs one Gemini generation request over the account's isolated `agy acp` worker.
func (p *Pool) ExecuteTurn(ctx context.Context, in TurnInput, onChunk func(TurnChunk) error) (*TurnResult, error) {
	if err := checkRequiredProxy(in.RequireProxy, in.ProxyURL); err != nil {
		return nil, err
	}
	if mime, bad := InspectUnsupportedACPMedia(in.Request); bad {
		return nil, &ACPError{Status: 400, Message: "ACP engine does not support binary/URI media attachment (" + mime + ")"}
	}
	prepared := BuildPromptFromGeminiRequest(in.Request)
	if err := checkContextBudget(prepared.Blocks); err != nil {
		return nil, err
	}
	w, err := p.acquireWorker(ctx, in)
	if err != nil {
		return nil, asTurnError(ctx, err)
	}
	defer p.releaseWorker(w)

	res, err := p.runTurn(ctx, w, in.Model, prepared, onChunk)
	if err != nil {
		return nil, p.finishFailedTurn(ctx, w, in, err)
	}
	res.RotatedRefresh, res.DiscoveredEmail = w.rotatedCredentials(in.Tokens.RefreshToken)
	return res, nil
}

func (p *Pool) runTurn(ctx context.Context, w *worker, model string, prepared PreparedPrompt, onChunk func(TurnChunk) error) (*TurnResult, error) {
	sess, err := p.openSession(ctx, w, model, prepared.ExplicitEffort)
	if err != nil {
		return nil, err
	}
	defer w.closeSession(sess.id)
	run := newTurnRun(w, sess, prepared, p.streamIdle, onChunk)
	return run.execute(ctx)
}

// finishFailedTurn retires a worker whose proxy is dead and reports a token the subprocess rotated before the failure:
// the caller would otherwise keep the dead one.
func (p *Pool) finishFailedTurn(ctx context.Context, w *worker, in TurnInput, err error) error {
	failure := asTurnError(ctx, err)
	if failure.ProxyUnreachable {
		p.retireWorker(w)
	}
	if !failure.AuthRevoked {
		failure.RotatedRefresh, failure.DiscoveredEmail = w.rotatedCredentials(in.Tokens.RefreshToken)
	}
	return failure
}

func checkRequiredProxy(required bool, proxyURL string) error {
	if !required || strings.TrimSpace(proxyURL) != "" {
		return nil
	}
	return &ACPError{
		Status:           502,
		ReasonCode:       "PROXY_UNREACHABLE",
		ProxyUnreachable: true,
		RetryAfterSec:    120,
		Message:          "account proxy is required by hub policy / 防封策略要求账号配置独立代理",
	}
}

// asTurnError turns any failure of a turn into an ACPError that still matches the original error with errors.Is.
func asTurnError(ctx context.Context, err error) *ACPError {
	var typed *ACPError
	if errors.As(err, &typed) {
		return typed
	}
	if cause := ctx.Err(); cause != nil {
		status, msg := 499, "ACP turn canceled by the client"
		if errors.Is(cause, context.DeadlineExceeded) {
			status, msg = 504, "ACP turn exceeded its deadline"
		}
		return &ACPError{Status: status, Message: msg, cause: cause}
	}
	return &ACPError{Status: 502, Message: clipText(err.Error(), 360), cause: err}
}
