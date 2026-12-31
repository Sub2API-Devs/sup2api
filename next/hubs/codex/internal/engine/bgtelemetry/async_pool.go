package bgtelemetry

import (
	"cmp"
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/kvstore"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// AsyncSender manages bounded background HTTP and control-plane worker pools
// plus the 3s node-local account-enabled singleflight cache.
type AsyncSender struct {
	host              pluginsdk.Host
	store             *kvstore.Store
	stateMgr          *simstate.Manager
	chatgptBase       string
	chatgptHost       string
	codexAPIPathStyle bool
	statsigOTLP       string
	statsigAPI        string

	bgCtx              context.Context
	shuttingDown       *atomic.Bool
	telemetryEnabled   *atomic.Bool
	disabledCutoffNano *atomic.Int64
	reporting          *reportingPolicy
	tryWGAdd           func(int) bool
	wgDone             func()
	ensureStarted      func()
	onAccountDisabled  func(context.Context, int64)

	sendMu          sync.RWMutex
	httpPool        *asyncHTTPPool
	globalHTTPSem   chan struct{}
	ctrlCh          chan func(context.Context)
	ctrlOverflowSem chan struct{}
	ctrlMu          sync.Mutex
	ctrlActive      int
	ctrlWaiters     []chan struct{}

	acctCacheMu       sync.Mutex
	acctEnabledMap    map[int64]bool
	acctCacheExpMs    int64
	acctCacheInFlight chan struct{}
	acctCacheUnimpl   bool
}

type asyncSenderConfig struct {
	host               pluginsdk.Host
	store              *kvstore.Store
	stateMgr           *simstate.Manager
	chatgptBase        string
	chatgptHost        string
	codexAPIPathStyle  bool
	statsigOTLP        string
	statsigAPI         string
	bgCtx              context.Context
	shuttingDown       *atomic.Bool
	telemetryEnabled   *atomic.Bool
	disabledCutoffNano *atomic.Int64
	reporting          *reportingPolicy
	tryWGAdd           func(int) bool
	wgDone             func()
	ensureStarted      func()
}

func newAsyncSender(cfg asyncSenderConfig) *AsyncSender {
	return &AsyncSender{
		host:               cfg.host,
		store:              cfg.store,
		stateMgr:           cfg.stateMgr,
		chatgptBase:        cfg.chatgptBase,
		chatgptHost:        cfg.chatgptHost,
		codexAPIPathStyle:  cfg.codexAPIPathStyle,
		statsigOTLP:        cfg.statsigOTLP,
		statsigAPI:         cmp.Or(cfg.statsigAPI, DefaultStatsigAPIBase),
		bgCtx:              cfg.bgCtx,
		shuttingDown:       cfg.shuttingDown,
		telemetryEnabled:   cfg.telemetryEnabled,
		disabledCutoffNano: cfg.disabledCutoffNano,
		reporting:          cfg.reporting,
		tryWGAdd:           cfg.tryWGAdd,
		wgDone:             cfg.wgDone,
		ensureStarted:      cfg.ensureStarted,
		httpPool:           newAsyncHTTPPool(),
		globalHTTPSem:      make(chan struct{}, maxGlobalBackgroundHTTP),
		ctrlCh:             make(chan func(context.Context), ctrlQueueCap),
		ctrlOverflowSem:    make(chan struct{}, ctrlOverflowWorkerCap),
	}
}

func (s *AsyncSender) SetOnAccountDisabled(fn func(context.Context, int64)) {
	s.onAccountDisabled = fn
}

func (s *AsyncSender) StartWorkers() {
	if !s.tryWGAdd(ctrlWorkerCount + asyncHTTPWorkerCount) {
		return
	}
	for range ctrlWorkerCount {
		go s.runControlWorker()
	}
	for range asyncHTTPWorkerCount {
		go s.runAsyncHTTPWorker()
	}
}

func (s *AsyncSender) runControlWorker() {
	defer s.wgDone()
	for {
		select {
		case <-s.bgCtx.Done():
			return
		case fn := <-s.ctrlCh:
			if fn != nil && !s.shuttingDown.Load() {
				safeCallCtx(fn, s.bgCtx)
			}
			s.finishControlTask()
		}
	}
}

func (s *AsyncSender) runAsyncHTTPWorker() {
	defer s.wgDone()
	for {
		select {
		case <-s.bgCtx.Done():
			s.httpPool.drainAndZero()
			return
		case acctID := <-s.httpPool.readyCh:
			job, ok := s.httpPool.popNext(acctID)
			if !ok {
				continue
			}
			canRun := !s.shuttingDown.Load() && s.IsTelemetryEnabled() && (!job.analytics || s.IsAccountReportingEnabled(acctID))
			if canRun && job.fn != nil {
				safeCallCtx(job.fn, s.bgCtx)
			} else if job.onDrop != nil {
				safeCallNoArg(job.onDrop)
			}
			s.httpPool.finishJob(acctID)
		}
	}
}

func (s *AsyncSender) EnqueueControl(fn func(context.Context)) {
	if fn == nil || s.shuttingDown.Load() {
		return
	}
	s.ensureStarted()
	s.ctrlMu.Lock()
	if s.shuttingDown.Load() {
		s.ctrlMu.Unlock()
		return
	}
	s.ctrlActive++
	s.ctrlMu.Unlock()

	select {
	case s.ctrlCh <- fn:
		return
	default:
	}
	select {
	case s.ctrlOverflowSem <- struct{}{}:
		if !s.tryWGAdd(1) {
			<-s.ctrlOverflowSem
			s.finishControlTask()
			return
		}
		go func() {
			defer s.wgDone()
			defer func() { <-s.ctrlOverflowSem }()
			defer s.finishControlTask()
			if !s.shuttingDown.Load() {
				safeCallCtx(fn, s.bgCtx)
			}
		}()
		return
	default:
	}
	timer := time.NewTimer(25 * time.Millisecond)
	defer timer.Stop()
	select {
	case s.ctrlCh <- fn:
	case <-timer.C:
		s.finishControlTask()
	case <-s.bgCtx.Done():
		s.finishControlTask()
	}
}

func (s *AsyncSender) finishControlTask() {
	s.ctrlMu.Lock()
	s.ctrlActive--
	var waiters []chan struct{}
	if s.ctrlActive <= 0 {
		s.ctrlActive = 0
		waiters, s.ctrlWaiters = s.ctrlWaiters, nil
	}
	s.ctrlMu.Unlock()
	for _, ch := range waiters {
		close(ch)
	}
}

func (s *AsyncSender) EnqueueHTTP(accountID int64, onDrop func(), fn func(context.Context)) {
	s.enqueueHTTPWithTag(accountID, false, onDrop, fn)
}

func (s *AsyncSender) EnqueueAnalyticsHTTP(accountID int64, onDrop func(), fn func(context.Context)) {
	s.enqueueHTTPWithTag(accountID, true, onDrop, fn)
}

func (s *AsyncSender) enqueueHTTPWithTag(accountID int64, analytics bool, onDrop func(), fn func(context.Context)) {
	allowed := func() bool {
		return !s.shuttingDown.Load() && s.IsTelemetryEnabled() && (!analytics || s.IsAccountReportingEnabled(accountID))
	}
	if fn == nil || !allowed() {
		if onDrop != nil {
			safeCallNoArg(onDrop)
		}
		return
	}
	s.ensureStarted()
	if !allowed() {
		if onDrop != nil {
			safeCallNoArg(onDrop)
		}
		return
	}
	s.httpPool.enqueueWithTag(accountID, analytics, onDrop, fn)
	if s.shuttingDown.Load() || !s.IsTelemetryEnabled() {
		s.httpPool.drainAndZero()
	} else if analytics && !s.IsAccountReportingEnabled(accountID) {
		s.httpPool.drainAnalyticsMatchingAndZero(func(id int64) bool { return id == accountID })
	}
}

func (s *AsyncSender) IsTelemetryEnabled() bool {
	return s != nil && (s.telemetryEnabled == nil || s.telemetryEnabled.Load())
}

func (s *AsyncSender) IsAccountReportingEnabled(accountID int64) bool {
	if !s.IsTelemetryEnabled() {
		return false
	}
	return s.reporting == nil || s.reporting.IsAccountEnabled(accountID)
}

func (s *AsyncSender) TelemetryDisabledCutoffNano() int64 {
	if s == nil || s.disabledCutoffNano == nil {
		return 0
	}
	return max(s.disabledCutoffNano.Load(), 0)
}

func (s *AsyncSender) TelemetryDisabledCutoffMs() int64 {
	if ns := s.TelemetryDisabledCutoffNano(); ns > 0 {
		return ns / 1_000_000
	}
	return 0
}

func (s *AsyncSender) AccountTelemetryCutoffNano(accountID int64) int64 {
	if s == nil {
		return 0
	}
	if s.reporting != nil {
		return s.reporting.EffectiveCutoffNano(accountID)
	}
	return s.TelemetryDisabledCutoffNano()
}

func (s *AsyncSender) AccountTelemetryCutoffMs(accountID int64) int64 {
	if ns := s.AccountTelemetryCutoffNano(accountID); ns > 0 {
		return ns / 1_000_000
	}
	return 0
}

func (s *AsyncSender) DrainAccountAndZero(accountID int64) { s.httpPool.drainAccountAndZero(accountID) }
func (s *AsyncSender) DrainAndZero()                       { s.httpPool.drainAndZero() }
func (s *AsyncSender) DrainAllAndZero() {
	if s != nil && s.httpPool != nil {
		s.httpPool.drainAndZero()
	}
}

func (s *AsyncSender) DrainAnalyticsMatchingAndZero(dropAcct func(int64) bool) {
	if s != nil && s.httpPool != nil {
		s.httpPool.drainAnalyticsMatchingAndZero(dropAcct)
	}
}
func (s *AsyncSender) WaitSendersDone() { s.sendMu.Lock(); s.sendMu.Unlock() }

func safeCallCtx(fn func(context.Context), ctx context.Context) {
	defer func() { _ = recover() }()
	fn(ctx)
}

func safeCallNoArg(fn func()) {
	defer func() { _ = recover() }()
	fn()
}
