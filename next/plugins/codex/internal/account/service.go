package account

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	lockReleaseTimeout        = 5 * time.Second
	defaultShieldRefreshDelay = 3 * time.Second
	serviceShutdownBudget     = 1500 * time.Millisecond
	l1CacheTTL                = 5 * time.Second
	SubscriptionCacheTTL      = 15 * time.Minute
	autoResetRefreshDebounce  = 15 // seconds
)

type policyEntry struct {
	override  AccountOverride
	expiresAt time.Time
}

// ServiceConfig configures an account Service for Codex Hub OAuth/device/key routes,
// quota parsing, rate-limit reset credits, and automation policies/shields.
type ServiceConfig struct {
	Host               func() pluginsdk.Host
	Settings           func() *persona.Settings
	Now                func() time.Time
	Log                func() *slog.Logger
	QuotaHeaders       []manifest.QuotaHeader // of the account usage windows
	UsageRetryDelays   []time.Duration
	ShieldRefreshDelay *time.Duration
}

// hubClient is what the plugin shares with those of the other hubs.
type hubClient struct {
	bindings     *subhubclient.BindingStore
	syncer       *subhubclient.Syncer
	authSessions *subhubclient.AuthSessionStore
	gate         *subhubclient.ModelGate
	issues       *subhubclient.AccountIssueStore
	classifier   *subhubclient.Classifier
	remote       *subhubclient.RemoteSettingsCache[*persona.Settings]
}

// Service handles Codex Hub authorization proxy routes, quota/reset-credit operations,
// and per-account automation policies and shields.
type Service struct {
	hostFn             func() pluginsdk.Host
	settingsFn         func() *persona.Settings
	nowFn              func() time.Time
	logFn              func() *slog.Logger
	UsageRetryDelays   []time.Duration
	shieldRefreshDelay time.Duration

	hubClient
	quotaHeaders []manifest.QuotaHeader

	subs    atomic.Pointer[subhubclient.AccountCache[Subscription]]
	resets  *subhubclient.AccountCache[ResetCount]
	credits *subhubclient.AccountCache[CreditsSnapshot]

	policyMu            sync.RWMutex
	policies            map[int64]policyEntry
	policiesSyncedUntil time.Time

	lastRemote        atomic.Pointer[persona.Settings] // the last known, also while remote reads anew
	pendingRemotePush atomic.Pointer[pendingSettingsPush]

	obsMu           sync.RWMutex
	observedWindows map[int64]map[string]observedWindow
	shieldLogged    map[int64]shieldLogMemo

	shieldMu              sync.Mutex
	shieldRefreshInflight map[int64]bool
	autoResetRefreshAt    map[int64]int64

	bgCtx        context.Context
	bgCancel     context.CancelFunc
	shuttingDown atomic.Bool
	wgMu         sync.RWMutex
	wg           sync.WaitGroup
}

// NewService creates a decoupled account route and host-interaction Service.
func NewService(cfg ServiceConfig) *Service {
	delays := cfg.UsageRetryDelays
	if delays == nil {
		delays = []time.Duration{1500 * time.Millisecond, 3 * time.Second}
	}
	shieldDelay := defaultShieldRefreshDelay
	if cfg.ShieldRefreshDelay != nil {
		shieldDelay = max(*cfg.ShieldRefreshDelay, 0)
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	s := &Service{
		hostFn:                cfg.Host,
		settingsFn:            cfg.Settings,
		nowFn:                 cfg.Now,
		logFn:                 cfg.Log,
		quotaHeaders:          cfg.QuotaHeaders,
		UsageRetryDelays:      delays,
		shieldRefreshDelay:    shieldDelay,
		policies:              make(map[int64]policyEntry),
		observedWindows:       make(map[int64]map[string]observedWindow),
		shieldLogged:          make(map[int64]shieldLogMemo),
		shieldRefreshInflight: make(map[int64]bool),
		autoResetRefreshAt:    make(map[int64]int64),
		bgCtx:                 bgCtx,
		bgCancel:              bgCancel,
	}
	s.wireHubClient()
	return s
}

// wireHubClient builds what is shared with the other hub plugins.
func (s *Service) wireHubClient() {
	s.bindings = subhubclient.NewBindingStore(s.host)
	s.authSessions = subhubclient.NewAuthSessionStore(s.host)
	s.gate = subhubclient.NewModelGate(s.host, "")
	s.issues = subhubclient.NewAccountIssueStore(s.host, "")
	s.syncer = &subhubclient.Syncer{
		Identity:   persona.HubIdentity,
		Host:       s.host,
		Bindings:   s.bindings,
		Connection: s.connection,
		AfterEvent: s.afterAccountEvent,
	}
	s.classifier = &subhubclient.Classifier{
		Identity:         persona.HubIdentity,
		ModelGate:        s.gate,
		Issues:           s.issues,
		CustomClassifier: s.classifyCodexError,
	}
	s.remote = subhubclient.NewRemoteSettingsCache(s.pullRemoteSettings)
	s.subs.Store(s.newSubscriptionCache())
	s.resets = subhubclient.NewAccountCache(subhubclient.AccountCacheConfig[ResetCount]{Host: s.host, Namespace: KVResetCountNamespace})
	s.credits = subhubclient.NewAccountCache(subhubclient.AccountCacheConfig[CreditsSnapshot]{Host: s.host, Namespace: KVCreditsNamespace})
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

func (s *Service) releaseLock(ctx context.Context, l *pluginsdk.Lock) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockReleaseTimeout)
	defer cancel()
	if err := l.Release(rctx); err != nil {
		s.log().Warn("codex: release a lock", "lock", l.Name(), "error", err.Error())
	}
}

func decodeOptionalJSON(req *pluginv1.HTTPRequest, v any) error {
	if len(bytes.TrimSpace(req.GetBody())) == 0 {
		return nil
	}
	return json.Unmarshal(req.GetBody(), v)
}

func errInvalidJSON() *pluginv1.HTTPResponse {
	return pluginsdk.BadRequest("body", "invalid_json", "the request body is not valid JSON / 请求体不是合法 JSON")
}

func errNoSession() *pluginv1.HTTPResponse {
	return pluginsdk.BadRequest("session_id", "required", "session_id is required / 缺少 session_id")
}

func errNotReady() *pluginv1.HTTPResponse {
	return pluginsdk.Unavailable("the plugin is not ready / 插件尚未就绪: " + pluginsdk.ErrHostNotReady.Error())
}

func flowError(code, msg string) *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(http.StatusBadRequest, code, msg)
}

func upstreamError(code, msg string) *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(http.StatusBadGateway, code, msg)
}

func sleepWithCtx(ctx context.Context, d time.Duration) bool {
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
