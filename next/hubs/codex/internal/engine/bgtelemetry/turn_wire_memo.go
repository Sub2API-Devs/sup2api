package bgtelemetry

import (
	"cmp"
	"maps"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

type activeTurnWireState struct {
	NumInputImages        int
	ApprovalPolicy        string
	SandboxMode           string
	SandboxNetworkAccess  bool
	AutoReviewEnabled     *bool
	FeatureFlags          map[string]bool
	HistoryInit           string
	ForkedFromThreadID    string
	BeforeFirstSamplingMs uint64
	LastRateLimits        *ObservedRateLimitsWire
	toolsRegRecorded      bool
}

func (w *activeTurnWireState) mergeFrom(src activeTurnWireState) {
	w.NumInputImages = max(w.NumInputImages, src.NumInputImages)
	w.ApprovalPolicy = cmp.Or(src.ApprovalPolicy, w.ApprovalPolicy)
	w.SandboxMode = cmp.Or(src.SandboxMode, w.SandboxMode)
	if src.SandboxNetworkAccess {
		w.SandboxNetworkAccess = true
	}
	if src.AutoReviewEnabled != nil {
		v := *src.AutoReviewEnabled
		w.AutoReviewEnabled = &v
	}
	if len(src.FeatureFlags) > 0 {
		if w.FeatureFlags == nil {
			w.FeatureFlags = make(map[string]bool, len(src.FeatureFlags))
		}
		maps.Copy(w.FeatureFlags, src.FeatureFlags)
	}
	w.HistoryInit = cmp.Or(src.HistoryInit, w.HistoryInit)
	w.ForkedFromThreadID = cmp.Or(src.ForkedFromThreadID, w.ForkedFromThreadID)
	if w.BeforeFirstSamplingMs == 0 && src.BeforeFirstSamplingMs > 0 {
		w.BeforeFirstSamplingMs = src.BeforeFirstSamplingMs
	}
	if src.LastRateLimits != nil {
		cp := *src.LastRateLimits
		w.LastRateLimits = &cp
	}
}

// snapshotLocked copies r without its history. The store mutex must be held.
func (r *activeTurnRecord) snapshotLocked() *activeTurnRecord {
	cp := *r
	cp.prev = nil
	cp.FeatureFlags = maps.Clone(r.FeatureFlags)
	return &cp
}

type turnWireMemo struct {
	activeTurnWireState
	UpdatedAtMs int64
}

type threadToolMemo struct {
	Exposures   map[string]int
	UpdatedAtMs int64
}

func hasNonZeroToolExposures(m map[string]int) bool {
	for _, v := range m {
		if v > 0 {
			return true
		}
	}
	return false
}

func (s *TurnRecordStore) cacheOrInheritThreadToolsLocked(
	accountID int64, metaThreadID, finalThreadID string, in map[string]int, isWSCont bool, nowMs int64,
) map[string]int {
	if hasNonZeroToolExposures(in) {
		cp := maps.Clone(in)
		for _, thr := range []string{finalThreadID, metaThreadID} {
			if thr != "" {
				s.threadTools[turnMemoKey(accountID, thr)] = threadToolMemo{Exposures: cp, UpdatedAtMs: nowMs}
			}
		}
		return in
	}
	if !isWSCont {
		return in
	}
	for _, thr := range []string{finalThreadID, metaThreadID} {
		if thr == "" {
			continue
		}
		if memo, ok := s.threadTools[turnMemoKey(accountID, thr)]; ok && len(memo.Exposures) > 0 {
			memo.UpdatedAtMs = max(memo.UpdatedAtMs, nowMs)
			s.threadTools[turnMemoKey(accountID, thr)] = memo
			return maps.Clone(memo.Exposures)
		}
	}
	return in
}

// SyncWireFields updates post-rewrite model, sandbox, approval, history, and tool registration facts.
func (s *TurnRecordStore) SyncWireFields(
	in SyncActiveTurnWireInput, metaThreadID, finalThreadID, finalTurnID string,
) (p persona.Persona, model, sessSrc string, exposures map[string]int, recordTools bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ws := activeTurnWireState{
		NumInputImages:       max(in.NumInputImages, 0),
		ApprovalPolicy:       strings.TrimSpace(in.ApprovalPolicy),
		SandboxMode:          strings.TrimSpace(in.SandboxMode),
		SandboxNetworkAccess: in.SandboxNetworkAccess,
		AutoReviewEnabled:    in.AutoReviewEnabled,
		FeatureFlags:         maps.Clone(in.FeatureFlags),
		HistoryInit:          strings.TrimSpace(in.HistoryInit),
		ForkedFromThreadID:   strings.TrimSpace(in.ForkedFromThreadID),
	}
	var rec *activeTurnRecord
	if finalTurnID != "" {
		rec = s.turns[turnRecordKey(in.AccountID, metaThreadID, finalTurnID)]
		if rec == nil && finalThreadID != "" && finalThreadID != metaThreadID {
			rec = s.turns[turnRecordKey(in.AccountID, finalThreadID, finalTurnID)]
		}
	}
	if rec == nil && (!in.AuxHelper || (finalThreadID != "" && metaThreadID == finalThreadID)) {
		rec = s.turns[turnRecordKey(in.AccountID, metaThreadID, "")]
	}
	var nowMs int64
	if rec != nil {
		nowMs = rec.CreatedAtMs
	}
	if !in.AuxHelper && finalTurnID != "" {
		s.upsertMemoLocked(in.AccountID, finalTurnID, nowMs, func(m *turnWireMemo) {
			m.activeTurnWireState.mergeFrom(ws)
		})
	}
	if rec == nil || (!in.AuxHelper && rec.AuxHelper) {
		return
	}
	if !in.AuxHelper && ((finalThreadID != "" && rec.FinalThreadID != finalThreadID) || (finalTurnID != "" && rec.TurnID != finalTurnID)) {
		s.reindexTurnRecordLocked(rec, metaThreadID, finalThreadID, finalTurnID)
	}
	if in.AuxHelper {
		rec.AuxHelper = true
	}
	if m := strings.TrimSpace(in.Model); m != "" {
		rec.Model = m
		if rec.MultiAgentVersion == "" {
			rec.MultiAgentVersion = simstate.MultiAgentVersionForModel(m)
		}
	}
	if st := strings.TrimSpace(in.ServiceTier); st != "" {
		rec.ServiceTier = st
	}
	rec.Effort = strings.TrimSpace(in.Effort)
	rec.Summary = strings.TrimSpace(in.Summary)
	if rk := strings.TrimSpace(in.RequestKind); rk != "" {
		rec.RequestKind = rk
		if simstate.IsAuxHelper(rk, rec.ThreadSource, false, false) {
			rec.AuxHelper = true
		}
	}
	rec.activeTurnWireState.mergeFrom(ws)
	isWSCont := in.HasPreviousResponse || rec.HasPreviousResponse
	if isWSCont {
		rec.HasPreviousResponse = true
	}
	effExposures := in.ToolExposures
	if !rec.AuxHelper {
		effExposures = s.cacheOrInheritThreadToolsLocked(in.AccountID, metaThreadID, cmp.Or(finalThreadID, rec.FinalThreadID), in.ToolExposures, isWSCont, nowMs)
	}
	if len(effExposures) > 0 && rec.TelemetryEnabled && !rec.IsPrewarm && !rec.AuxHelper && !rec.toolsRegRecorded {
		rec.toolsRegRecorded = true
		p = rec.Auth.Persona
		model = rec.Model
		sessSrc = persona.ResolveOTLPSessionSourceWithDepth(p, rec.ThreadSource, rec.Subagent, rec.ParentThreadID, rec.IsSubagent, max(rec.SubagentDepth, 1))
		exposures = effExposures
		recordTools = true
	}
	return
}

func (s *TurnRecordStore) reindexTurnRecordLocked(rec *activeTurnRecord, metaThreadID, finalThreadID, finalTurnID string) {
	s.deleteLocked(rec)
	if finalThreadID != "" {
		rec.FinalThreadID = finalThreadID
	}
	if finalTurnID != "" {
		rec.TurnID = finalTurnID
	}
	effMeta := cmp.Or(metaThreadID, rec.LogicalThreadID, rec.FinalThreadID)
	if rec.TurnID != "" {
		s.turns[turnRecordKey(rec.AccountID, effMeta, rec.TurnID)] = rec
		if rec.FinalThreadID != "" && rec.FinalThreadID != effMeta {
			s.turns[turnRecordKey(rec.AccountID, rec.FinalThreadID, rec.TurnID)] = rec
		}
	}
	s.turns[turnRecordKey(rec.AccountID, effMeta, "")] = rec
}

func (s *TurnRecordStore) upsertMemoLocked(accountID int64, turnID string, nowMs int64, fn func(*turnWireMemo)) {
	if accountID <= 0 || turnID == "" {
		return
	}
	mk := turnMemoKey(accountID, turnID)
	memo := s.memos[mk]
	if memo == nil {
		memo = &turnWireMemo{}
		s.memos[mk] = memo
	}
	fn(memo)
	memo.UpdatedAtMs = max(memo.UpdatedAtMs, nowMs)
}

// StashRateLimits saves observed rate limits for turnID when headers arrive ahead of turn_done.
func (s *TurnRecordStore) StashRateLimits(accountID int64, finalTurnID string, rec *activeTurnRecord, rl *ObservedRateLimitsWire, nowMs int64) {
	if rl == nil {
		return
	}
	cp := *rl
	s.mu.Lock()
	if rec != nil {
		if live := s.turns[turnRecordKey(accountID, cmp.Or(rec.LogicalThreadID, rec.FinalThreadID), rec.TurnID)]; live != nil {
			live.LastRateLimits = &cp
		}
		finalTurnID = cmp.Or(finalTurnID, rec.TurnID)
	}
	s.upsertMemoLocked(accountID, finalTurnID, nowMs, func(m *turnWireMemo) { m.LastRateLimits = &cp })
	s.mu.Unlock()
}

// SetBeforeFirstSamplingMs records Step 1's pre-sampling duration across multi-step tool turns.
func (s *TurnRecordStore) SetBeforeFirstSamplingMs(accountID int64, finalTurnID string, preMs uint64, nowMs int64) {
	if preMs == 0 || finalTurnID == "" {
		return
	}
	s.mu.Lock()
	s.upsertMemoLocked(accountID, finalTurnID, nowMs, func(m *turnWireMemo) {
		if m.BeforeFirstSamplingMs == 0 {
			m.BeforeFirstSamplingMs = preMs
		}
	})
	s.mu.Unlock()
}

// ResolveWireState merges wire state from rec and turnWireMemo, optionally deleting the memo on final completion.
func (s *TurnRecordStore) ResolveWireState(accountID int64, finalTurnID string, rec *activeTurnRecord, consumeMemo bool) activeTurnWireState {
	var out activeTurnWireState
	s.mu.Lock()
	if finalTurnID != "" {
		mk := turnMemoKey(accountID, finalTurnID)
		if memo := s.memos[mk]; memo != nil {
			out.mergeFrom(memo.activeTurnWireState)
			if consumeMemo {
				delete(s.memos, mk)
			}
		}
	}
	if rec != nil {
		out.mergeFrom(rec.activeTurnWireState)
	}
	s.mu.Unlock()
	return out
}

// LatestSessionContext resolves the most recent non-aux model and OTLP session_source for accountID.
func (s *TurnRecordStore) LatestSessionContext(accountID int64, fallbackPersona persona.Persona) (model, sessionSource string) {
	s.mu.Lock()
	var best *activeTurnRecord
	for _, r := range s.turns {
		if r.AccountID == accountID && !r.AuxHelper && (best == nil || r.CreatedAtMs > best.CreatedAtMs) {
			best = r
		}
	}
	if best != nil {
		p := best.Auth.Persona
		if p.UserAgent == "" {
			p = fallbackPersona
		}
		model = best.Model
		sessionSource = persona.ResolveOTLPSessionSourceWithDepth(p, best.ThreadSource, best.Subagent, best.ParentThreadID, best.IsSubagent, max(best.SubagentDepth, 1))
	}
	s.mu.Unlock()
	return
}

// PurgeMismatchedIdentity deletes turn records for accountID bound to an older ChatGPTAccountID.
func (s *TurnRecordStore) PurgeMismatchedIdentity(accountID int64, activeChatGPTAccountID string) {
	activeID := strings.TrimSpace(activeChatGPTAccountID)
	if accountID <= 0 || activeID == "" {
		return
	}
	s.mu.Lock()
	for k, r := range s.turns {
		if r == nil || r.AccountID != accountID {
			continue
		}
		recID := strings.TrimSpace(r.Auth.ChatGPTAccountID)
		if recID != "" && recID != activeID {
			r.zeroAll()
			delete(s.turns, k)
		}
	}
	s.mu.Unlock()
}

// DisableTelemetry clears TelemetryEnabled and zeroes Auth on all active turn records.
func (s *TurnRecordStore) DisableTelemetry() {
	s.mu.Lock()
	for _, r := range s.turns {
		for cur := r; cur != nil; cur = cur.prev {
			cur.TelemetryEnabled = false
			cur.Auth.zero()
		}
	}
	s.mu.Unlock()
}

// DisableMatchingTelemetry clears optional TelemetryEnabled on active turn records matching dropAcct
// while retaining Auth for mandatory background lifecycle handshakes.
func (s *TurnRecordStore) DisableMatchingTelemetry(dropAcct func(int64) bool) {
	if dropAcct == nil {
		return
	}
	s.mu.Lock()
	for _, r := range s.turns {
		if r == nil || !dropAcct(r.AccountID) {
			continue
		}
		for cur := r; cur != nil; cur = cur.prev {
			cur.TelemetryEnabled = false
		}
	}
	s.mu.Unlock()
}
