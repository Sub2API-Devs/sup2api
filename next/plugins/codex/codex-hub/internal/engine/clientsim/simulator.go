// Package clientsim provides the single-pass client simulation facade composing
// stateless wire disguise (wiredisguise), distributed session/cookie/turn state
// (simstate), and asynchronous background OTLP + analytics telemetry (bgtelemetry).
package clientsim

import (
	"cmp"
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	initProbeNamespace = "codex_init_probe"
	initProbeKey       = "cas_perm_check"
)

// Config configures a client simulation Simulator.
type Config struct {
	Endpoints             account.Endpoints
	OfficialVersion       string
	Clock                 func() time.Time
	Settings              func() *persona.Settings
	OnAccountPlanVerified func(ctx context.Context, accountID int64, planType string)
	OnRateLimitsObserved  func(accountID int64, obs account.ObservedRateLimits)
}

// Simulator coordinates single-pass /responses request shaping, distributed
// session/turn/cookie state, and background client telemetry across cluster nodes.
type Simulator struct {
	ep              account.Endpoints
	officialVersion string
	clockFn         func() time.Time
	settingsFn      func() *persona.Settings
	onPlanVerified  func(ctx context.Context, accountID int64, planType string)
	onRateLimits    func(accountID int64, obs account.ObservedRateLimits)

	mu   sync.RWMutex
	host pluginsdk.Host
	svc  atomic.Pointer[bgtelemetry.Service]
}

// New constructs a Simulator ready for offline wire shaping before Init and
// full distributed state + background telemetry after Init.
func New(cfg Config) *Simulator {
	return &Simulator{
		ep:              cfg.Endpoints.Normalized(),
		officialVersion: cmp.Or(strings.TrimSpace(cfg.OfficialVersion), persona.OfficialVersion),
		clockFn:         cfg.Clock,
		settingsFn:      cfg.Settings,
		onPlanVerified:  cfg.OnAccountPlanVerified,
		onRateLimits:    cfg.OnRateLimitsObserved,
	}
}

// Init probes host KV CAS permissions and attaches the multi-node bgtelemetry Service.
func (s *Simulator) Init(ctx context.Context, host pluginsdk.Host) error {
	if host != nil && host.KV() != nil {
		_, err := pluginsdk.KVCompareAndSwap(ctx, host.KV(), initProbeNamespace, initProbeKey, pluginsdk.KVCASRequest{
			ExpectFound: true,
			Expect:      []byte("1"),
			Delete:      true,
		})
		if status.Code(err) == codes.PermissionDenied {
			return status.Errorf(codes.PermissionDenied, "codex: host permission \"kv\" is required for cluster state and client simulation: %v", err)
		}
	}

	s.mu.Lock()
	s.host = host
	s.mu.Unlock()

	svc := bgtelemetry.New(bgtelemetry.Config{
		Host:                  host,
		Endpoints:             telemetryEndpointsFor(s.ep),
		OfficialVersion:       s.officialVersion,
		Clock:                 s.now,
		OnAccountPlanVerified: s.onPlanVerified,
	})
	defAgent := (account.Credentials{}).ResolveAgent(s.settings())
	svc.SetTelemetryEnabled(s.settings().EffectiveTelemetryEnabled())
	svc.OnPluginIdentityConfigured(defAgent.UserAgent, defAgent.Originator)
	if prev := s.svc.Swap(svc); prev != nil {
		_ = prev.Shutdown(ctx)
	}
	return nil
}

// Configure updates the effective plugin client identity and stops active owners
// immediately when telemetry_enabled is switched off.
func (s *Simulator) Configure(ctx context.Context, settings *persona.Settings) {
	svc := s.svc.Load()
	if svc == nil {
		return
	}
	if settings == nil {
		settings = s.settings()
	}
	defAgent := (account.Credentials{}).ResolveAgent(settings)
	telemetryOn := settings.EffectiveTelemetryEnabled()
	svc.SetTelemetryEnabled(telemetryOn)
	svc.OnPluginIdentityConfigured(defAgent.UserAgent, defAgent.Originator)
	if !telemetryOn {
		svc.StopAllOwners(ctx)
	}
}

// StopBackground aborts in-flight background telemetry HTTP requests immediately
// prior to closing the local CLI transport bridge.
func (s *Simulator) StopBackground() {
	if svc := s.svc.Load(); svc != nil {
		svc.StopBackground()
	}
}

// Shutdown drains pending observations, flushes dirty OTLP shards, and releases
// held cluster owner and WebSocket leases.
func (s *Simulator) Shutdown(ctx context.Context) error {
	if svc := s.svc.Swap(nil); svc != nil {
		return svc.Shutdown(ctx)
	}
	return nil
}

// Service returns the active bgtelemetry.Service, or nil before Init / after Shutdown.
func (s *Simulator) Service() *bgtelemetry.Service {
	return s.svc.Load()
}

// Host returns the bound pluginsdk.Host, or nil before Init.
func (s *Simulator) Host() pluginsdk.Host {
	s.mu.RLock()
	h := s.host
	s.mu.RUnlock()
	return h
}

// Flush drains async workers and flushes local OTLP shards and dirty KV items.
func (s *Simulator) Flush(ctx context.Context) error {
	if svc := s.svc.Load(); svc != nil {
		return svc.Flush(ctx)
	}
	return nil
}

// WaitAsync waits for observation ingest, owner wakeups, and async senders to go idle.
func (s *Simulator) WaitAsync(ctx context.Context) error {
	if svc := s.svc.Load(); svc != nil {
		return svc.WaitAsync(ctx)
	}
	return nil
}

// TriggerOwnerTick flushes local shards and triggers an immediate owner duty cycle in tests.
func (s *Simulator) TriggerOwnerTick(ctx context.Context) {
	if svc := s.svc.Load(); svc != nil {
		svc.TriggerOwnerTick(ctx)
	}
}

// RotateSessionSlots rotates pooled SessionSlots for accountID after an official reset.
func (s *Simulator) RotateSessionSlots(ctx context.Context, accountID int64) {
	if svc := s.svc.Load(); svc != nil {
		svc.RotateSessionSlots(ctx, accountID)
	}
}

// ReleasePendingWSBudget releases a reserved WebSocket handshake pending slot immediately.
func (s *Simulator) ReleasePendingWSBudget(ctx context.Context, accountID int64, pendingKey string) {
	if svc := s.svc.Load(); svc != nil {
		svc.ReleasePendingWSBudget(ctx, accountID, pendingKey)
	}
}

// DiscardAbortedTurn zeroes and removes an aborted in-flight activeTurnRecord when upstream dispatch never succeeded.
func (s *Simulator) DiscardAbortedTurn(accountID int64, logicalThreadID, finalThreadID, turnID string) {
	if svc := s.svc.Load(); svc != nil {
		svc.DiscardAbortedTurn(accountID, logicalThreadID, finalThreadID, turnID)
	}
}

// DiscardRefusedTurn discards a turn refused after its handshake succeeded, with the turn state it returned.
func (s *Simulator) DiscardRefusedTurn(ctx context.Context, accountID int64, logicalThreadID, finalThreadID, turnID string) {
	if svc := s.svc.Load(); svc != nil {
		svc.DiscardRefusedTurn(ctx, accountID, logicalThreadID, finalThreadID, turnID)
	}
}

// AccountLiveStatus reports whether accountID has an active background telemetry owner and live session slots.
func (s *Simulator) AccountLiveStatus(ctx context.Context, accountID int64) (telemetryActive bool, activeSessions int) {
	if svc := s.svc.Load(); svc != nil {
		return svc.AccountLiveStatus(ctx, accountID)
	}
	return false, 0
}

// ActiveTurnRecordCount returns the number of distinct in-flight activeTurnRecord entries.
func (s *Simulator) ActiveTurnRecordCount() int {
	if svc := s.svc.Load(); svc != nil {
		return svc.ActiveTurnRecordCount()
	}
	return 0
}

func (s *Simulator) now() time.Time {
	if s != nil && s.clockFn != nil {
		return s.clockFn()
	}
	return time.Now()
}

func (s *Simulator) settings() *persona.Settings {
	if s != nil && s.settingsFn != nil {
		if st := s.settingsFn(); st != nil {
			return st
		}
	}
	return persona.DefaultSettings()
}

func (s *Simulator) responsesURL() string {
	return s.ep.ChatGPT + "/backend-api/codex/responses"
}

func telemetryEndpointsFor(ep account.Endpoints) bgtelemetry.Endpoints {
	norm := ep.Normalized()
	if strings.EqualFold(norm.ChatGPT, account.DefaultChatGPTBase) {
		return bgtelemetry.Endpoints{ChatGPT: account.DefaultChatGPTBase}
	}
	return bgtelemetry.Endpoints{
		ChatGPT:     norm.ChatGPT,
		StatsigOTLP: norm.ChatGPT + "/otlp/v1/metrics",
	}
}

// FormatAccountProxyURL formats an account's configured proxy into a canonical URL.
func FormatAccountProxyURL(acc *pluginv1.Account) string {
	prx := pluginsdk.AccountProxyOf(acc)
	if prx == nil {
		return ""
	}
	return codexprim.FormatProxyURL(prx.Protocol, prx.Host, int32(prx.Port), prx.Username, prx.Password)
}
