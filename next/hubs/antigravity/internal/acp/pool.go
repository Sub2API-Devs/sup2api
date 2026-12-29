package acp

import (
	"cmp"
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	DefaultIdleTimeout     = 15 * time.Minute
	DefaultRecycleTurns    = 250
	defaultReapTick        = 30 * time.Second
	defaultAutoCompact     = "96%"
	trailingToolCancelChar = 120
)

// PoolConfig configures the account-isolated `agy acp` process pool.
type PoolConfig struct {
	StateDir     string
	IdleTimeout  time.Duration
	MaxActive    int
	RecycleTurns int
	ReapInterval time.Duration
}

// TurnInput carries all parameters for one ACP model generation turn.
type TurnInput struct {
	AccountID int64
	AgyBin    string
	ProxyURL  string
	Timezone  string
	Model     string
	Request   map[string]any
	Tokens    TokenSync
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
	mu           sync.Mutex
	stateDir     string
	idleTimeout  time.Duration
	maxActive    int
	recycleTurns int
	workers      map[int64]*worker
	stopCh       chan struct{}
	closed       bool
}

// NewPool creates and starts an isolated `agy acp` worker pool.
func NewPool(cfg PoolConfig) *Pool {
	p := &Pool{
		stateDir:     cfg.StateDir,
		idleTimeout:  cmp.Or(cfg.IdleTimeout, DefaultIdleTimeout),
		maxActive:    max(cfg.MaxActive, 0),
		recycleTurns: cmp.Or(cfg.RecycleTurns, DefaultRecycleTurns),
		workers:      make(map[int64]*worker),
		stopCh:       make(chan struct{}),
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
			total += max(w.activeTurnCount(), 1)
		}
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
	w, err := p.acquireWorker(ctx, in)
	if err != nil {
		return nil, err
	}
	prepared := BuildPromptFromGeminiRequest(in.Request)
	logOffset := CurrentLogSize(w.home.HomeDir)

	sid, modelVer, sessErr := openConfiguredSession(ctx, w, in.Model, prepared.ExplicitEffort)
	if sessErr != nil {
		if sessErr.Status == 502 && sessErr.ProxyUnreachable {
			p.RemoveAccount(in.AccountID, false)
		}
		return nil, sessErr
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = w.call(closeCtx, "session/close", map[string]any{"sessionId": sid})
		cancel()
		RemoveSessionConversationFiles(w.home.HomeDir, sid)
		p.maybeRecycleWorker(in.AccountID, w)
	}()

	res, turnErr := runSessionPrompt(ctx, w, sid, modelVer, prepared, logOffset, onChunk)
	if turnErr != nil {
		if acpErr, ok := turnErr.(*ACPError); ok && acpErr.ProxyUnreachable {
			p.RemoveAccount(in.AccountID, false)
		}
		return nil, turnErr
	}
	baseline := cmp.Or(strings.TrimSpace(in.Tokens.RefreshToken), w.getBaselineRT())
	rotRT, discEmail := readOAuthTokenState(w.home.HomeDir, baseline)
	if rotRT != "" {
		w.setBaselineRT(rotRT)
	}
	res.RotatedRefresh = rotRT
	res.DiscoveredEmail = discEmail
	return res, nil
}

func (p *Pool) acquireWorker(ctx context.Context, in TurnInput) (*worker, error) {
	cleanProxy := upgradeSOCKS5(in.ProxyURL)
	cleanTZ := strings.TrimSpace(in.Timezone)
	inRT := strings.TrimSpace(in.Tokens.RefreshToken)

	p.mu.Lock()
	existing := p.workers[in.AccountID]
	maxAct := p.maxActive
	tokenOK := !in.Tokens.ForceWrite && (inRT == "" || (existing != nil && existing.getBaselineRT() == inRT))
	if existing != nil && existing.alive.Load() && existing.agyBin == in.AgyBin && existing.proxyURL == cleanProxy && existing.timezone == cleanTZ && tokenOK {
		existing.touch()
		p.mu.Unlock()
		return existing, nil
	}
	if existing != nil {
		delete(p.workers, in.AccountID)
	}
	p.mu.Unlock()

	if existing != nil {
		existing.stop()
	}
	if maxAct > 0 {
		p.evictIdleToLimit(maxAct-1, in.AccountID)
	}
	w, err := startWorker(ctx, in.AccountID, in.AgyBin, p.stateDir, cleanProxy, cleanTZ, defaultAutoCompact, in.Tokens)
	if err != nil {
		return nil, err
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		w.stop()
		return nil, &ACPError{Status: 503, Message: "ACP pool is shutting down"}
	}
	if race, ok := p.workers[in.AccountID]; ok && race.alive.Load() {
		p.mu.Unlock()
		w.stop()
		return race, nil
	}
	p.workers[in.AccountID] = w
	p.mu.Unlock()
	return w, nil
}

func (p *Pool) maybeRecycleWorker(accountID int64, w *worker) {
	served := w.turnsServed.Add(1)
	p.mu.Lock()
	limit := p.recycleTurns
	shouldStop := limit > 0 && int(served) >= limit && w.activeTurnCount() == 0 && p.workers[accountID] == w
	if shouldStop {
		delete(p.workers, accountID)
	}
	p.mu.Unlock()
	if shouldStop {
		w.stop()
	}
}

// EvictIdle stops and removes idle workers with zero active turns whose lastActive is older than maxIdle.
func (p *Pool) EvictIdle(maxIdle time.Duration, now time.Time) int {
	if maxIdle <= 0 {
		return 0
	}
	var victims []*worker
	p.mu.Lock()
	for id, w := range p.workers {
		if !w.alive.Load() && w.activeTurnCount() == 0 {
			delete(p.workers, id)
			continue
		}
		last := time.Unix(0, w.lastActive.Load())
		if w.activeTurnCount() == 0 && now.Sub(last) >= maxIdle {
			victims = append(victims, w)
			delete(p.workers, id)
		}
	}
	p.mu.Unlock()
	for _, w := range victims {
		w.stop()
	}
	return len(victims)
}

func (p *Pool) evictIdleToLimit(maxAllowed int, keepAccountID int64) int {
	if maxAllowed < 0 {
		maxAllowed = 0
	}
	type candidate struct {
		id         int64
		w          *worker
		lastActive int64
	}
	var victims []*worker
	p.mu.Lock()
	var idle []candidate
	aliveCount := 0
	for id, w := range p.workers {
		if !w.alive.Load() && w.activeTurnCount() == 0 {
			delete(p.workers, id)
			continue
		}
		aliveCount++
		if id != keepAccountID && w.activeTurnCount() == 0 {
			idle = append(idle, candidate{id: id, w: w, lastActive: w.lastActive.Load()})
		}
	}
	excess := aliveCount - maxAllowed
	if excess > 0 && len(idle) > 0 {
		slices.SortFunc(idle, func(a, b candidate) int {
			return cmp.Compare(a.lastActive, b.lastActive)
		})
		for i := 0; i < excess && i < len(idle); i++ {
			delete(p.workers, idle[i].id)
			victims = append(victims, idle[i].w)
		}
	}
	p.mu.Unlock()

	for _, w := range victims {
		w.stop()
	}
	return len(victims)
}

// RemoveAccount stops any active ACP worker for accountID and optionally deletes its isolated directory.
func (p *Pool) RemoveAccount(accountID int64, deleteDir bool) {
	p.mu.Lock()
	w := p.workers[accountID]
	delete(p.workers, accountID)
	dir := AccountDir(p.stateDir, accountID)
	p.mu.Unlock()

	if w != nil {
		w.stop()
	}
	if deleteDir && dir != "" {
		_ = os.RemoveAll(dir)
	}
}

// Close gracefully terminates all active `agy acp` subprocesses.
func (p *Pool) Close(_ context.Context) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	close(p.stopCh)
	all := make([]*worker, 0, len(p.workers))
	for id, w := range p.workers {
		all = append(all, w)
		delete(p.workers, id)
	}
	p.mu.Unlock()

	var wg sync.WaitGroup
	for _, w := range all {
		wg.Add(1)
		go func(wk *worker) {
			defer wg.Done()
			wk.stop()
		}(w)
	}
	wg.Wait()
	return nil
}
