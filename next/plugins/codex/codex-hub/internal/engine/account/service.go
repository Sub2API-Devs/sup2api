package account

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	defaultAutoResetDelay = 100 * time.Millisecond
	serviceShutdownBudget = 1500 * time.Millisecond
)

// AuxHeaderDecorator optionally injects Cookie and bridge observation headers
// onto auxiliary ChatGPT backend requests without coupling account to clientsim.
type AuxHeaderDecorator func(ctx context.Context, acc *pluginv1.Account, kind, targetURL string, h map[string]string)

// AuxResponseCookieRecorder optionally records Set-Cookie headers observed on
// synchronous auxiliary ChatGPT backend HTTP responses (wham/usage, rate-limit-reset-credits).
type AuxResponseCookieRecorder func(ctx context.Context, acc *pluginv1.Account, targetURL string, respHeaders map[string]string)

// AutoResetConsumeResult reports the outcome of a single-owner automatic reset-credit execution.
type AutoResetConsumeResult struct {
	Outcome      string
	WindowsReset int
	Busy         bool
}

// ServiceConfig configures an account Service for quota/reset caches, automation policies, and shields.
type ServiceConfig struct {
	Endpoints           Endpoints
	Host                func() pluginsdk.Host
	Settings            func() *persona.Settings
	Now                 func() time.Time
	Log                 func() *slog.Logger
	DecorateAux         AuxHeaderDecorator
	RecordAuxCookies    AuxResponseCookieRecorder
	OnSessionReset      func(ctx context.Context, accountID int64)
	ExecuteResetConsume func(ctx context.Context, accountID int64, redeemRequestID string) (AutoResetConsumeResult, error)
	AutoResetDelay      *time.Duration
}

// Service manages per-account quota/reset/subscription caches, automation policies,
// single-owner automatic reset-credit triggers, and rate-limit error classification.
type Service struct {
	ep                  Endpoints
	instanceID          string
	hostFn              func() pluginsdk.Host
	settingsFn          func() *persona.Settings
	nowFn               func() time.Time
	logFn               func() *slog.Logger
	decorateAux         AuxHeaderDecorator
	recordAuxCookies    atomic.Pointer[AuxResponseCookieRecorder]
	onSessionReset      func(ctx context.Context, accountID int64)
	executeResetConsume func(ctx context.Context, accountID int64, redeemRequestID string) (AutoResetConsumeResult, error)
	autoResetDelay      time.Duration

	subs    *accountCache[Subscription]
	resets  *accountCache[ResetCount]
	credits *accountCache[CreditsSnapshot]

	policyMu sync.RWMutex
	policies map[int64]AccountOverride

	obsMu           sync.RWMutex
	observedWindows map[int64]map[string]observedWindow
	creditsMemo     map[int64]creditsMemoEntry

	resetMu      sync.RWMutex
	resetSeq     uint64
	resetEpoch   uint64
	resetCache   map[int64]autoResetCacheEntry
	resetFlights map[int64]chan struct{}

	bgCtx        context.Context
	bgCancel     context.CancelFunc
	shuttingDown atomic.Bool
	wgMu         sync.RWMutex
	wg           sync.WaitGroup
}

// NewService creates a decoupled account automation and quota-cache Service.
func NewService(cfg ServiceConfig) *Service {
	resetDelay := defaultAutoResetDelay
	if cfg.AutoResetDelay != nil {
		resetDelay = max(*cfg.AutoResetDelay, 0)
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	s := &Service{
		ep:                  cfg.Endpoints.Normalized(),
		instanceID:          codexprim.NewUUIDv4()[:8],
		hostFn:              cfg.Host,
		settingsFn:          cfg.Settings,
		nowFn:               cfg.Now,
		logFn:               cfg.Log,
		decorateAux:         cfg.DecorateAux,
		onSessionReset:      cfg.OnSessionReset,
		executeResetConsume: cfg.ExecuteResetConsume,
		autoResetDelay:      resetDelay,
		policies:            make(map[int64]AccountOverride),
		observedWindows:     make(map[int64]map[string]observedWindow),
		creditsMemo:         make(map[int64]creditsMemoEntry),
		resetCache:          make(map[int64]autoResetCacheEntry),
		resetFlights:        make(map[int64]chan struct{}),
		bgCtx:               bgCtx,
		bgCancel:            bgCancel,
	}
	s.subs = newAccountCache(s, KVSubscriptionNamespace, s.readSubscription)
	s.resets = newAccountCache[ResetCount](s, KVResetCountNamespace, nil)
	s.credits = newAccountCache[CreditsSnapshot](s, KVCreditsNamespace, nil)
	if cfg.RecordAuxCookies != nil {
		s.SetAuxResponseCookieRecorder(cfg.RecordAuxCookies)
	}
	return s
}

// SetAuxResponseCookieRecorder installs or replaces the optional synchronous Set-Cookie callback.
func (s *Service) SetAuxResponseCookieRecorder(fn AuxResponseCookieRecorder) {
	if s == nil {
		return
	}
	if fn == nil {
		s.recordAuxCookies.Store(nil)
		return
	}
	cp := fn
	s.recordAuxCookies.Store(&cp)
}

func (s *Service) recordAuxResponseCookies(ctx context.Context, acc *pluginv1.Account, targetURL string, respHeaders map[string]string) {
	if s == nil || acc == nil || len(respHeaders) == 0 {
		return
	}
	ptr := s.recordAuxCookies.Load()
	if ptr == nil || *ptr == nil || codexprim.LookupHeaderCI(respHeaders, "set-cookie") == "" {
		return
	}
	(*ptr)(ctx, acc, targetURL, respHeaders)
}

func (s *Service) goBackground(fn func(ctx context.Context)) bool {
	if s == nil {
		return false
	}
	s.wgMu.RLock()
	if s.shuttingDown.Load() {
		s.wgMu.RUnlock()
		return false
	}
	s.wg.Add(1)
	s.wgMu.RUnlock()
	go func() {
		defer s.wg.Done()
		fn(s.bgCtx)
	}()
	return true
}

// WaitAsync blocks until all in-flight background automation tasks complete or ctx expires.
func (s *Service) WaitAsync(ctx context.Context) error {
	if s == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Shutdown cancels and drains all background automation workers cleanly.
func (s *Service) Shutdown(ctx context.Context) {
	if s == nil {
		return
	}
	s.wgMu.Lock()
	s.shuttingDown.Store(true)
	s.wgMu.Unlock()
	if s.bgCancel != nil {
		s.bgCancel()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	wctx, cancel := context.WithTimeout(ctx, serviceShutdownBudget)
	defer cancel()
	_ = s.WaitAsync(wctx)
}

func (s *Service) host() pluginsdk.Host {
	if s == nil || s.hostFn == nil {
		return nil
	}
	return s.hostFn()
}

func (s *Service) settings() *persona.Settings {
	if s != nil && s.settingsFn != nil {
		if st := s.settingsFn(); st != nil {
			return st
		}
	}
	return persona.DefaultSettings()
}

func (s *Service) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s != nil && s.logFn != nil {
		if l := s.logFn(); l != nil {
			return l
		}
	}
	return slog.New(slog.DiscardHandler)
}

func (s *Service) kv() (pluginsdk.KV, error) {
	h := s.host()
	if h == nil {
		return nil, pluginsdk.ErrHostNotReady
	}
	return h.KV(), nil
}

func (s *Service) deleteEntry(ctx context.Context, ns, id string) {
	kv, err := s.kv()
	if err == nil {
		err = kv.Delete(ctx, ns, id)
	}
	if err != nil {
		s.log().Warn("codex: delete a KV entry", "namespace", ns, "error", err.Error())
	}
}
