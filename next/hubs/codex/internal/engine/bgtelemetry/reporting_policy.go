package bgtelemetry

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	telemetryModeInherit = "inherit"
	telemetryModeOn      = "on"
	telemetryModeOff     = "off"
)

func normalizeTelemetryMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case telemetryModeOn:
		return telemetryModeOn
	case telemetryModeOff:
		return telemetryModeOff
	default:
		return telemetryModeInherit
	}
}

// reportingPolicy governs optional activity reporting (Analytics + Statsig OTLP)
// with a global default and per-account telemetry_mode overrides, independently
// of mandatory client lifecycle handshakes.
type reportingPolicy struct {
	serviceEnabled *atomic.Bool
	serviceCutoff  *atomic.Int64
	globalEnabled  atomic.Bool
	inheritCutoff  atomic.Int64

	mu            sync.RWMutex
	accountModes  map[int64]string
	accountCutoff map[int64]int64
}

func newReportingPolicy(serviceEnabled *atomic.Bool, serviceCutoff *atomic.Int64) *reportingPolicy {
	return &reportingPolicy{
		serviceEnabled: serviceEnabled,
		serviceCutoff:  serviceCutoff,
		accountModes:   make(map[int64]string),
		accountCutoff:  make(map[int64]int64),
	}
}

func advanceAtomicMax(target *atomic.Int64, v int64) int64 {
	for {
		cur := target.Load()
		if v <= cur {
			return cur
		}
		if target.CompareAndSwap(cur, v) {
			return v
		}
	}
}

func (p *reportingPolicy) IsGlobalEnabled() bool {
	return p != nil && p.globalEnabled.Load()
}

func (p *reportingPolicy) effectiveLocked(accountID int64) bool {
	if p.serviceEnabled != nil && !p.serviceEnabled.Load() {
		return false
	}
	if accountID <= 0 {
		return p.globalEnabled.Load()
	}
	switch p.accountModes[accountID] {
	case telemetryModeOn:
		return true
	case telemetryModeOff:
		return false
	default:
		return p.globalEnabled.Load()
	}
}

func (p *reportingPolicy) IsAccountEnabled(accountID int64) bool {
	if p == nil {
		return false
	}
	if p.serviceEnabled != nil && !p.serviceEnabled.Load() {
		return false
	}
	if accountID <= 0 {
		return p.globalEnabled.Load()
	}
	p.mu.RLock()
	on := p.effectiveLocked(accountID)
	p.mu.RUnlock()
	return on
}

func (p *reportingPolicy) EffectiveCutoffNano(accountID int64) int64 {
	if p == nil {
		return 0
	}
	var cut int64
	if p.serviceCutoff != nil {
		cut = max(cut, p.serviceCutoff.Load())
	}
	if accountID <= 0 {
		return max(cut, p.inheritCutoff.Load(), 0)
	}
	p.mu.RLock()
	cut = max(cut, p.accountCutoff[accountID])
	if p.accountModes[accountID] != telemetryModeOn {
		cut = max(cut, p.inheritCutoff.Load())
	}
	p.mu.RUnlock()
	return max(cut, 0)
}

func (p *reportingPolicy) SetGlobalEnabled(on bool, nowNano int64) (cutoffNano int64, disabledNow bool) {
	if p == nil {
		return 0, false
	}
	wasOn := p.globalEnabled.Swap(on)
	if !on && wasOn {
		cut := advanceAtomicMax(&p.inheritCutoff, max(nowNano, 1))
		return cut, true
	}
	return 0, false
}

func (p *reportingPolicy) AdvanceInheritCutoff(cutoffNano int64) bool {
	if p == nil || cutoffNano <= 0 {
		return false
	}
	prev := p.inheritCutoff.Load()
	return advanceAtomicMax(&p.inheritCutoff, cutoffNano) > prev
}

func (p *reportingPolicy) AdvanceAccountCutoff(accountID, cutoffNano int64) bool {
	if p == nil || accountID <= 0 || cutoffNano <= 0 {
		return false
	}
	p.mu.Lock()
	prev := p.accountCutoff[accountID]
	advanced := cutoffNano > prev
	if advanced {
		p.accountCutoff[accountID] = cutoffNano
	}
	p.mu.Unlock()
	return advanced
}

func (p *reportingPolicy) InitAccountMode(accountID int64, rawMode string) {
	if p == nil || accountID <= 0 {
		return
	}
	norm := normalizeTelemetryMode(rawMode)
	p.mu.Lock()
	if norm == telemetryModeInherit {
		delete(p.accountModes, accountID)
	} else {
		p.accountModes[accountID] = norm
	}
	p.mu.Unlock()
}

func (p *reportingPolicy) SetAccountMode(accountID int64, rawMode string, nowNano int64) (effectiveOn, disabledNow bool, cutoffNano int64) {
	if p == nil || accountID <= 0 {
		return p.IsGlobalEnabled(), false, 0
	}
	norm := normalizeTelemetryMode(rawMode)
	p.mu.Lock()
	wasOn := p.effectiveLocked(accountID)
	prevCut := p.accountCutoff[accountID]
	if norm == telemetryModeOn && !wasOn {
		p.accountCutoff[accountID] = max(prevCut, p.inheritCutoff.Load())
	}
	if norm == telemetryModeInherit {
		delete(p.accountModes, accountID)
	} else {
		p.accountModes[accountID] = norm
	}
	effectiveOn = p.effectiveLocked(accountID)
	if !effectiveOn {
		p.accountCutoff[accountID] = max(p.accountCutoff[accountID], max(nowNano, 1))
	}
	if curCut := p.accountCutoff[accountID]; curCut > prevCut {
		cutoffNano = curCut
	}
	p.mu.Unlock()
	return effectiveOn, !effectiveOn, cutoffNano
}

func (p *reportingPolicy) ObserveAccountMode(accountID int64, rawMode string, nowNano int64) (disabledNow bool, cutoffNano int64) {
	if p == nil || accountID <= 0 || strings.TrimSpace(rawMode) == "" {
		return false, 0
	}
	norm := normalizeTelemetryMode(rawMode)
	p.mu.RLock()
	cur := p.accountModes[accountID]
	if cur == "" {
		cur = telemetryModeInherit
	}
	same := cur == norm
	p.mu.RUnlock()
	if same {
		return false, 0
	}
	_, disabled, cut := p.SetAccountMode(accountID, norm, nowNano)
	return disabled, cut
}

func (p *reportingPolicy) ForgetAccount(accountID int64) {
	if p == nil || accountID <= 0 {
		return
	}
	p.mu.Lock()
	delete(p.accountModes, accountID)
	delete(p.accountCutoff, accountID)
	p.mu.Unlock()
}

func parsePersistedCutoffNano(raw []byte) (int64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	parsed, err := strconv.ParseInt(strings.Trim(strings.TrimSpace(string(raw)), `"`), 10, 64)
	return parsed, err == nil && parsed > 0
}

func (s *Service) loadPersistedReportingCutoffs(ctx context.Context) {
	if s == nil || s.store == nil || s.reporting == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if raw, ok := s.store.GetFresh(ctx, KeyAnalyticsInheritCutoff, TTLTelemetryDisabledCutoff); ok {
		if parsed, okP := parsePersistedCutoffNano(raw); okP {
			s.reporting.AdvanceInheritCutoff(parsed)
		}
	}
	keys, err := s.store.ListKeysAll(ctx, PrefixAccountTelemetryCutoff, 0)
	if err != nil {
		return
	}
	for _, k := range keys {
		acctID, ok := simstate.ParseAccountKeyWithPrefix(k, PrefixAccountTelemetryCutoff)
		if !ok {
			continue
		}
		if raw, found := s.store.GetFresh(ctx, k, TTLTelemetryDisabledCutoff); found {
			if parsed, okP := parsePersistedCutoffNano(raw); okP {
				s.reporting.AdvanceAccountCutoff(acctID, parsed)
			}
		}
	}
}

func (s *Service) persistAnalyticsCutoff(accountID int64, key string, cutoffNano int64) {
	if s == nil || s.store == nil || cutoffNano <= 0 || key == "" {
		return
	}
	raw := []byte(strconv.FormatInt(cutoffNano, 10))
	_ = s.store.WriteNow(context.Background(), pluginsdk.KVItem{
		Key:   key,
		Value: raw,
		TTL:   TTLTelemetryDisabledCutoff,
	})
	s.store.PublishState(context.Background(), BroadcastEventAnalyticsCutoff, accountID, key, raw, TTLTelemetryDisabledCutoff, uint64(cutoffNano))
}

// SetAnalyticsReporting updates the global optional reporting default (Analytics + Statsig OTLP)
// without stopping OwnerSupervisor mandatory client lifecycle handshakes.
func (s *Service) SetAnalyticsReporting(globalOn bool) {
	if s == nil || s.reporting == nil {
		return
	}
	if cutoffNano, disabled := s.reporting.SetGlobalEnabled(globalOn, s.store.Now().UnixNano()); disabled {
		s.persistAnalyticsCutoff(0, KeyAnalyticsInheritCutoff, cutoffNano)
		s.purgeDisabledOptionalTelemetry(func(acctID int64) bool {
			return !s.IsAccountReportingEnabled(acctID)
		})
	}
}

// IsAnalyticsReportingEnabled reports the global optional analytics/OTLP default.
func (s *Service) IsAnalyticsReportingEnabled() bool {
	return s != nil && s.IsTelemetryEnabled() && s.reporting.IsGlobalEnabled()
}

// InitAccountTelemetryMode hydrates an account's saved telemetry_mode at process startup
// without treating initial database loading as a live mode transition.
func (s *Service) InitAccountTelemetryMode(accountID int64, mode string) {
	if s == nil || s.reporting == nil || accountID <= 0 {
		return
	}
	s.reporting.InitAccountMode(accountID, mode)
}

// SetAccountTelemetryMode updates an account's per-account telemetry_mode ("inherit" | "on" | "off"),
// draining buffered optional telemetry for that account when effective reporting turns off.
func (s *Service) SetAccountTelemetryMode(accountID int64, mode string) {
	if s == nil || s.reporting == nil || accountID <= 0 {
		return
	}
	_, disabled, cutoffNano := s.reporting.SetAccountMode(accountID, mode, s.store.Now().UnixNano())
	if cutoffNano > 0 {
		s.persistAnalyticsCutoff(accountID, KeyAccountTelemetryCutoff(accountID), cutoffNano)
	}
	if disabled {
		s.purgeDisabledOptionalTelemetry(func(acctID int64) bool { return acctID == accountID })
	}
}

// ObserveAccountTelemetryMode syncs an account's per-account telemetry_mode observed on a request.
func (s *Service) ObserveAccountTelemetryMode(accountID int64, rawMode string) {
	if s == nil || s.reporting == nil || accountID <= 0 || strings.TrimSpace(rawMode) == "" {
		return
	}
	disabled, cutoffNano := s.reporting.ObserveAccountMode(accountID, rawMode, s.store.Now().UnixNano())
	if cutoffNano > 0 {
		s.persistAnalyticsCutoff(accountID, KeyAccountTelemetryCutoff(accountID), cutoffNano)
	}
	if disabled {
		s.purgeDisabledOptionalTelemetry(func(acctID int64) bool { return acctID == accountID })
	}
}

// ForgetAccountTelemetryMode removes cached per-account telemetry_mode state on account deletion.
func (s *Service) ForgetAccountTelemetryMode(accountID int64) {
	if s == nil || s.reporting == nil || accountID <= 0 {
		return
	}
	s.reporting.ForgetAccount(accountID)
	if s.store != nil {
		k := KeyAccountTelemetryCutoff(accountID)
		_ = s.store.DeleteNow(context.Background(), k)
		s.store.PublishState(context.Background(), BroadcastEventAnalyticsCutoff, accountID, k, nil, 0, 0)
	}
}

// IsAccountReportingEnabled reports whether optional Analytics + OTLP reporting is active for accountID.
func (s *Service) IsAccountReportingEnabled(accountID int64) bool {
	if s == nil || !s.IsTelemetryEnabled() {
		return false
	}
	return s.reporting.IsAccountEnabled(accountID)
}

func (s *Service) purgeDisabledOptionalTelemetry(dropAcct func(int64) bool) {
	s.shards.ClearMatchingAccounts(dropAcct)
	s.turns.DisableMatchingTelemetry(dropAcct)
	s.sender.DrainAnalyticsMatchingAndZero(dropAcct)
}
