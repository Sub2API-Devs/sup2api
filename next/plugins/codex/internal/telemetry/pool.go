package telemetry

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultSessionPoolSize   = 4
	MaxSessionPoolSize       = 64
	DefaultSessionTTLMinutes = 240
	MinSessionTTLMinutes     = 5
	MaxSessionTTLMinutes     = 1440

	DefaultTurnPoolSize   = 5
	DefaultTurnTTLMinutes = 10
	MinTurnTTLMinutes     = 1

	maxPoolRoutesPerMap   = 128
	maxTurnIDMapEntries   = 256
	maxPoolStateBytes     = 48 * 1024 // < 48 KiB hard cap for cli:pool:<acct_id>
	minPlausibleUUIDv7Ms  = 946_684_800_000
	maxFutureUUIDv7SkewMs = 5 * 60 * 1000 // 5m clock-skew ceiling for client UUIDv7 timestamps
)

// PoolConfig holds normalized per-request pool limits.
// Size == 0 disables convergence for that pool.
type PoolConfig struct {
	SessionPoolSize int
	SessionTTL      time.Duration
	TurnPoolSize    int
	TurnTTL         time.Duration
}

// NormalizePoolConfig resolves negative (unset) pool sizes to official defaults,
// keeps explicit 0 (disabled), and clamps sizes and TTLs to safe bounds.
func NormalizePoolConfig(sessionSize, sessionTTLMin, turnSize, turnTTLMin int) PoolConfig {
	sSize := sessionSize
	if sSize < 0 {
		sSize = DefaultSessionPoolSize
	}
	sSize = min(sSize, MaxSessionPoolSize)

	sMin := sessionTTLMin
	if sMin <= 0 {
		sMin = DefaultSessionTTLMinutes
	}
	sMin = min(max(sMin, MinSessionTTLMinutes), MaxSessionTTLMinutes)

	tSize := turnSize
	if tSize < 0 {
		tSize = DefaultTurnPoolSize
	}
	tSize = min(tSize, MaxSessionPoolSize)

	tMin := turnTTLMin
	if tMin <= 0 {
		tMin = DefaultTurnTTLMinutes
	}
	tMin = min(max(tMin, MinTurnTTLMinutes), MaxSessionTTLMinutes)

	return PoolConfig{
		SessionPoolSize: sSize,
		SessionTTL:      time.Duration(sMin) * time.Minute,
		TurnPoolSize:    tSize,
		TurnTTL:         time.Duration(tMin) * time.Minute,
	}
}

// PoolDecision contains the outbound session, thread, and turn identifiers
// selected by the multi-node deterministic SessionSlotPool & RootTurnPool.
type PoolDecision struct {
	SessionPooled    bool              `json:"session_pooled"`
	TurnPooled       bool              `json:"turn_pooled"`
	SessionReused    bool              `json:"session_reused"`
	SessionSlotNew   bool              `json:"session_slot_new"`
	TurnSlotNew      bool              `json:"turn_slot_new"`
	TurnBorrowed     bool              `json:"turn_borrowed"`
	ThreadID         string            `json:"thread_id"`
	SessionID        string            `json:"session_id"`
	ParentThreadID   string            `json:"parent_thread_id,omitempty"`
	TurnID           string            `json:"turn_id"`
	RootTurnID       string            `json:"root_turn_id,omitempty"`
	ParentTurnID     string            `json:"parent_turn_id,omitempty"`
	BorrowedSubagent string            `json:"borrowed_subagent,omitempty"`
	TurnIDMap        map[string]string `json:"turn_id_map,omitempty"`
}

// LookupTurnID resolves a historical or parent client turn_id through the
// pool's active turn_id_map so multi-level subagent parent_turn_id and
// historical input[] passthrough turn_ids remain consistent.
func (d PoolDecision) LookupTurnID(rawTurnID string) (string, bool) {
	if len(d.TurnIDMap) == 0 {
		return "", false
	}
	k := strings.ToLower(strings.TrimSpace(rawTurnID))
	if k == "" {
		return "", false
	}
	v, ok := d.TurnIDMap[k]
	return v, ok
}

// SessionSlot represents one active session/thread slot in SessionSlotPool.
type SessionSlot struct {
	ID             string `json:"id"`
	BoundLogical   string `json:"bound_logical"`
	CreatedAtMs    int64  `json:"created_at_ms"`
	IdleDeadlineMs int64  `json:"idle_deadline_ms"`
	HardDeadlineMs int64  `json:"hard_deadline_ms"`
	LastUsedSeq    uint64 `json:"last_used_seq"`
}

// SessionRoute maps a logical conversation ID to a session slot (or a synthetic
// distinct child thread route with SlotIdx == -1 when SessionPoolSize <= 1).
type SessionRoute struct {
	SlotIdx     int    `json:"slot_idx"`
	ID          string `json:"id"`
	SeenAtMs    int64  `json:"seen_at_ms"`
	ExpiresAtMs int64  `json:"expires_at_ms,omitempty"`
}

// RootTurnSlot represents one fixed-window root_turn_id quota slot.
type RootTurnSlot struct {
	ID           string `json:"id"`
	OwnerSession string `json:"owner_session"`
	LastTurnID   string `json:"last_turn_id,omitempty"`
	CreatedAtMs  int64  `json:"created_at_ms"`
	ExpiresAtMs  int64  `json:"expires_at_ms"` // strict fixed window: CreatedAtMs + TurnTTL, NEVER extended
	LastUsedSeq  uint64 `json:"last_used_seq"`
}

// RootTurnRoute maps an active logical turn key to its resolved root_turn_id and turn_id.
type RootTurnRoute struct {
	SlotIdx          int    `json:"slot_idx"`
	RootTurnID       string `json:"root_turn_id"`
	TurnID           string `json:"turn_id"`
	ParentTurnID     string `json:"parent_turn_id,omitempty"`
	ParentThreadID   string `json:"parent_thread_id,omitempty"`
	BorrowedSubagent string `json:"borrowed_subagent,omitempty"`
	ExpiresAtMs      int64  `json:"expires_at_ms"`
	SeenAtMs         int64  `json:"seen_at_ms"`
}

// RootLineageEntry remembers which root_turn_id slot owns a subagent tree.
type RootLineageEntry struct {
	SlotIdx     int    `json:"slot_idx"`
	RootTurnID  string `json:"root_turn_id"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
	SeenAtMs    int64  `json:"seen_at_ms"`
}

// MappedTurnEntry records non-identity orig_turn_id -> effective_turn_id rewrites
// for explicit client turn_ids (e.g. >5-turn overflow, timestamp clamping, or failover).
type MappedTurnEntry struct {
	TurnID      string `json:"turn_id"`
	RootTurnID  string `json:"root_turn_id,omitempty"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
	SeenAtMs    int64  `json:"seen_at_ms"`
}

// AccountPoolState is the JSON document persisted at cli:pool:<acct_id> (TTL 12h).
type AccountPoolState struct {
	SessionSeq    uint64                  `json:"s_seq"`
	SessionLastTs int64                   `json:"s_last_ts"`
	SessionSlots  []*SessionSlot          `json:"s_slots"`
	SessionRoutes map[string]SessionRoute `json:"s_routes,omitempty"`

	TurnSeq     uint64                      `json:"t_seq"`
	TurnLastTs  int64                       `json:"t_last_ts"`
	TurnSlots   []*RootTurnSlot             `json:"t_slots"`
	TurnRoutes  map[string]RootTurnRoute    `json:"t_routes,omitempty"`
	RootLineage map[string]RootLineageEntry `json:"t_lineage,omitempty"`
	TurnIDMap   map[string]MappedTurnEntry  `json:"t_map,omitempty"`
}

// Clone returns a deep copy of AccountPoolState.
func (s AccountPoolState) Clone() AccountPoolState {
	out := AccountPoolState{
		SessionSeq:    s.SessionSeq,
		SessionLastTs: s.SessionLastTs,
		TurnSeq:       s.TurnSeq,
		TurnLastTs:    s.TurnLastTs,
	}
	if len(s.SessionSlots) > 0 {
		out.SessionSlots = make([]*SessionSlot, len(s.SessionSlots))
		for i, sl := range s.SessionSlots {
			if sl != nil {
				cp := *sl
				out.SessionSlots[i] = &cp
			}
		}
	}
	if len(s.SessionRoutes) > 0 {
		out.SessionRoutes = maps.Clone(s.SessionRoutes)
	}
	if len(s.TurnSlots) > 0 {
		out.TurnSlots = make([]*RootTurnSlot, len(s.TurnSlots))
		for i, sl := range s.TurnSlots {
			if sl != nil {
				cp := *sl
				out.TurnSlots[i] = &cp
			}
		}
	}
	if len(s.TurnRoutes) > 0 {
		out.TurnRoutes = maps.Clone(s.TurnRoutes)
	}
	if len(s.RootLineage) > 0 {
		out.RootLineage = maps.Clone(s.RootLineage)
	}
	if len(s.TurnIDMap) > 0 {
		out.TurnIDMap = maps.Clone(s.TurnIDMap)
	}
	return out
}

type poolResolveParams struct {
	Cfg                   PoolConfig
	NowMs                 int64
	CrossAccountFailover  bool
	SynthesizedThreadUUID bool
	SynthesizedTurnUUID   bool
	PreferBorrow          bool
	ThreadOnlyPrev        bool
	LogicalThreadID       string
	LogicalSessionID      string
	RawClientThreadUUID   string
	RawClientTurnID       string
	ParentThreadID        string
	TurnID                string
	RootTurnID            string
	ParentTurnID          string
	ActiveTurnAnchor      string
	IsToolContinuation    bool
	IsSubagent            bool
	IsPrewarm             bool
	RequestKind           string
	ThreadSource          string
	PrevLineage           *ResponseLineage
}

func (s *AccountPoolState) continuesPrevLineage(p poolResolveParams) bool {
	if p.PrevLineage == nil || p.PrevLineage.ThreadID == "" {
		return false
	}
	if p.IsPrewarm {
		return true
	}
	if p.PrevLineage.IsPrewarm || strings.TrimSpace(p.PrevLineage.TurnID) == "" {
		return false
	}
	if p.ThreadOnlyPrev {
		return false
	}
	if !p.IsToolContinuation {
		if raw := strings.ToLower(strings.TrimSpace(p.RawClientTurnID)); raw != "" {
			mapped := raw
			if len(s.TurnIDMap) > 0 {
				if m, ok := s.TurnIDMap[raw]; ok && p.NowMs < m.ExpiresAtMs && strings.TrimSpace(m.TurnID) != "" {
					mapped = strings.TrimSpace(m.TurnID)
				}
			}
			if !strings.EqualFold(mapped, p.PrevLineage.TurnID) {
				return false
			}
		}
	}
	return true
}

// CanSatisfyFromL1 reports whether the current pool state already holds live routes
// for this request's session and turn without allocating or borrowing any slot.
func (s *AccountPoolState) CanSatisfyFromL1(p poolResolveParams) bool {
	if p.PrevLineage != nil && p.PrevLineage.ThreadID != "" {
		if s.continuesPrevLineage(p) {
			return true
		}
		if p.Cfg.TurnPoolSize > 0 && !p.isTurnPoolExempt() {
			turnKey := p.effectiveTurnRouteKey()
			if turnKey == "" {
				return false
			}
			r, ok := s.TurnRoutes[turnKey]
			if !ok || p.NowMs >= r.ExpiresAtMs {
				return false
			}
		}
		return true
	}
	if !p.IsSubagent && p.PreferBorrow && p.Cfg.TurnPoolSize > 0 &&
		!strings.EqualFold(strings.TrimSpace(p.ThreadSource), "thread_title") {
		if !s.hasLiveTurnSlotAt(p.NowMs) {
			return false
		}
		turnKey := p.effectiveTurnRouteKey()
		if turnKey == "" {
			return false
		}
		r, ok := s.TurnRoutes[turnKey]
		if !ok || p.NowMs >= r.ExpiresAtMs || !s.isTurnRouteBackingSlotLive(r, p.NowMs) {
			return false
		}
		if p.Cfg.SessionPoolSize > 0 {
			borrowOwner := cmp.Or(r.ParentThreadID, s.findBorrowTurnOwnerAt(cmp.Or(p.LogicalThreadID, p.RawClientThreadUUID), p.Cfg.SessionPoolSize, p.NowMs))
			auxKey := "aux_thr:" + cmp.Or(p.LogicalThreadID, p.RawClientThreadUUID)
			if !s.hasLiveSessionRoute(auxKey, borrowOwner, p.Cfg.SessionPoolSize, p.NowMs) {
				return false
			}
		} else if r.ParentThreadID != "" && strings.EqualFold(cmp.Or(p.LogicalThreadID, p.RawClientThreadUUID), r.ParentThreadID) {
			auxKey := "aux_thr:" + cmp.Or(p.LogicalThreadID, p.RawClientThreadUUID)
			if !s.hasLiveSessionRoute(auxKey, r.ParentThreadID, 0, p.NowMs) {
				return false
			}
		}
		return true
	}
	if p.Cfg.SessionPoolSize > 0 {
		if p.ParentThreadID != "" && !s.hasLiveSessionRoute(p.ParentThreadID, "", p.Cfg.SessionPoolSize, p.NowMs) {
			return false
		}
		avoid := ""
		if p.ParentThreadID != "" {
			if r, ok := s.SessionRoutes[p.ParentThreadID]; ok {
				avoid = r.ID
			}
		}
		thrKey := cmp.Or(p.LogicalThreadID, p.RawClientThreadUUID)
		if thrKey == "" {
			return false
		}
		if !s.hasLiveSessionRoute(thrKey, avoid, p.Cfg.SessionPoolSize, p.NowMs) &&
			!(avoid != "" && s.hasLiveSessionRoute("sub_thr:"+thrKey, avoid, p.Cfg.SessionPoolSize, p.NowMs)) {
			return false
		}
	} else if p.ParentThreadID != "" {
		thrKey := cmp.Or(p.LogicalThreadID, p.RawClientThreadUUID)
		if thrKey == "" || (strings.EqualFold(thrKey, p.ParentThreadID) && !s.hasLiveSessionRoute("sub_thr:"+thrKey, p.ParentThreadID, 0, p.NowMs)) {
			return false
		}
	}
	if p.Cfg.TurnPoolSize > 0 && !p.isTurnPoolExempt() {
		turnKey := p.effectiveTurnRouteKey()
		if turnKey == "" {
			return false
		}
		r, ok := s.TurnRoutes[turnKey]
		if !ok || p.NowMs >= r.ExpiresAtMs {
			return false
		}
	}
	return true
}

func (s *AccountPoolState) hasLiveSessionRoute(logicalID, avoidID string, poolSize int, nowMs int64) bool {
	if logicalID == "" || len(s.SessionRoutes) == 0 {
		return false
	}
	r, ok := s.SessionRoutes[logicalID]
	if !ok {
		return false
	}
	if r.SlotIdx == -1 {
		return r.ID != "" && (avoidID == "" || !strings.EqualFold(r.ID, avoidID)) && nowMs < r.ExpiresAtMs
	}
	if r.SlotIdx < 0 || r.SlotIdx >= min(poolSize, len(s.SessionSlots)) {
		return false
	}
	sl := s.SessionSlots[r.SlotIdx]
	if sl == nil || sl.ID != r.ID || (avoidID != "" && strings.EqualFold(sl.ID, avoidID)) {
		return false
	}
	return nowMs < sl.IdleDeadlineMs && nowMs < sl.HardDeadlineMs
}

func (p poolResolveParams) isTurnPoolExempt() bool {
	if p.IsPrewarm || strings.EqualFold(p.RequestKind, "prewarm") {
		return true
	}
	if strings.EqualFold(p.RequestKind, "memory") && p.RootTurnID == "" && p.ParentTurnID == "" {
		return true
	}
	return false
}

func (p poolResolveParams) effectiveTurnRouteKey() string {
	thr := cmp.Or(p.LogicalThreadID, p.RawClientThreadUUID)
	pfx := ""
	if p.PreferBorrow {
		pfx = "aux:"
	}
	if p.IsSubagent {
		logicalRoot := cmp.Or(p.RootTurnID, p.ParentTurnID, p.ParentThreadID, p.TurnID, thr)
		if p.TurnID != "" {
			return pfx + "sub:" + strings.ToLower(logicalRoot) + ":" + strings.ToLower(p.TurnID)
		}
		if p.ActiveTurnAnchor != "" {
			return pfx + "sub:" + strings.ToLower(logicalRoot) + ":anchor:" + thr + ":" + p.ActiveTurnAnchor
		}
		return ""
	}
	if p.TurnID != "" {
		return pfx + "turn:" + strings.ToLower(p.TurnID)
	}
	if p.ActiveTurnAnchor != "" {
		return pfx + "anchor:" + thr + ":" + p.ActiveTurnAnchor
	}
	if thr != "" {
		return pfx + "thr:" + thr
	}
	return ""
}

// Resolve mutates AccountPoolState deterministically to assign session and turn slots,
// returning the PoolDecision and whether any state or new slot changed.
func (s *AccountPoolState) Resolve(p poolResolveParams) (decision PoolDecision, dirty bool) {
	// Fast continuation via WebSocket previous_response_id lineage:
	// - when s.continuesPrevLineage(p) (same-turn tool-call continuation), reuses exact thread + turn IDs with 0 new slots;
	// - otherwise (continuing a prewarm response, or starting a new user turn on an existing WS session),
	//   inherits exact thread_id/session_id while still resolving a proper new root_turn_id / turn_id below.
	if s.continuesPrevLineage(p) {
		d := PoolDecision{
			SessionPooled: p.Cfg.SessionPoolSize > 0,
			TurnPooled:    p.Cfg.TurnPoolSize > 0 && !p.isTurnPoolExempt(),
			SessionReused: true,
			ThreadID:      p.PrevLineage.ThreadID,
			SessionID:     cmp.Or(p.PrevLineage.SessionID, p.PrevLineage.ThreadID),
			TurnID:        p.PrevLineage.TurnID,
			RootTurnID:    p.PrevLineage.RootTurnID,
			ParentTurnID:  p.PrevLineage.ParentTurnID,
			TurnIDMap:     s.snapshotTurnIDMap(p.NowMs),
		}
		if p.IsPrewarm {
			d.TurnID = ""
			d.RootTurnID = ""
		}
		return d, false
	}

	allowPassthrough := !p.CrossAccountFailover
	allowThreadUUID := allowPassthrough && !p.SynthesizedThreadUUID
	thrLogical := cmp.Or(p.LogicalThreadID, p.RawClientThreadUUID)

	var pooledParent string
	var sessionSlotNew, sessionReused bool
	var borrowParentOwner string
	if p.PrevLineage == nil && !p.IsSubagent && p.PreferBorrow && p.Cfg.TurnPoolSize > 0 &&
		!strings.EqualFold(strings.TrimSpace(p.ThreadSource), "thread_title") {
		if turnKey := p.effectiveTurnRouteKey(); turnKey != "" && len(s.TurnRoutes) > 0 {
			if r, ok := s.TurnRoutes[turnKey]; ok {
				if p.NowMs < r.ExpiresAtMs && s.isTurnRouteBackingSlotLive(r, p.NowMs) {
					borrowParentOwner = strings.TrimSpace(r.ParentThreadID)
				} else {
					delete(s.TurnRoutes, turnKey)
					dirty = true
				}
			}
		}
		if borrowParentOwner == "" {
			borrowParentOwner = s.findBorrowTurnOwnerAt(thrLogical, p.Cfg.SessionPoolSize, p.NowMs)
		}
	}
	if p.PrevLineage != nil && p.PrevLineage.ThreadID != "" {
		decision.SessionPooled = p.Cfg.SessionPoolSize > 0
		decision.ThreadID = p.PrevLineage.ThreadID
		decision.SessionID = cmp.Or(p.PrevLineage.SessionID, p.PrevLineage.ThreadID)
		sessionReused = true
	} else if borrowParentOwner != "" {
		pooledParent = borrowParentOwner
		decision.ParentThreadID = borrowParentOwner
		decision.SessionID = borrowParentOwner
		auxLogical := "aux_thr:" + thrLogical
		if p.Cfg.SessionPoolSize > 0 {
			decision.SessionPooled = true
			var tNew, tReused, tChanged bool
			decision.ThreadID, tNew, tReused, tChanged = s.resolveSessionSlot(
				auxLogical,
				"",
				false,
				borrowParentOwner,
				p.Cfg.SessionPoolSize,
				p.Cfg.SessionTTL.Milliseconds(),
				p.NowMs,
			)
			if strings.EqualFold(decision.ThreadID, borrowParentOwner) {
				var cChanged bool
				decision.ThreadID, cChanged = s.ensureDistinctChildThread(auxLogical, borrowParentOwner, p.Cfg.SessionTTL.Milliseconds(), p.NowMs)
				tChanged = tChanged || cChanged
			}
			sessionSlotNew = sessionSlotNew || tNew
			sessionReused = tReused
			dirty = dirty || tChanged
		} else if thrLogical == "" || strings.EqualFold(thrLogical, borrowParentOwner) {
			var cChanged bool
			decision.ThreadID, cChanged = s.ensureDistinctChildThread(auxLogical, borrowParentOwner, p.Cfg.SessionTTL.Milliseconds(), p.NowMs)
			dirty = dirty || cChanged
		} else {
			decision.ThreadID = thrLogical
		}
	} else if p.Cfg.SessionPoolSize > 0 {
		decision.SessionPooled = true
		if p.ParentThreadID != "" {
			var pNew, pChanged bool
			pooledParent, pNew, _, pChanged = s.resolveSessionSlot(
				p.ParentThreadID,
				p.ParentThreadID,
				allowThreadUUID,
				"",
				p.Cfg.SessionPoolSize,
				p.Cfg.SessionTTL.Milliseconds(),
				p.NowMs,
			)
			sessionSlotNew = sessionSlotNew || pNew
			dirty = dirty || pChanged
		}
		avoidForThread := ""
		if p.ParentThreadID != "" && pooledParent != "" && !strings.EqualFold(p.ParentThreadID, thrLogical) {
			avoidForThread = pooledParent
		}
		candThreadUUID := cmp.Or(p.RawClientThreadUUID, p.LogicalThreadID)
		var tNew, tReused, tChanged bool
		decision.ThreadID, tNew, tReused, tChanged = s.resolveSessionSlot(
			thrLogical,
			candThreadUUID,
			allowThreadUUID,
			avoidForThread,
			p.Cfg.SessionPoolSize,
			p.Cfg.SessionTTL.Milliseconds(),
			p.NowMs,
		)
		sessionSlotNew = sessionSlotNew || tNew
		sessionReused = tReused
		dirty = dirty || tChanged
		decision.ParentThreadID = pooledParent
		decision.SessionID = s.resolveSessionIDField(
			p.LogicalSessionID,
			thrLogical,
			decision.ThreadID,
			p.ParentThreadID,
			pooledParent,
			allowThreadUUID,
			p.Cfg.SessionPoolSize,
			p.Cfg.SessionTTL.Milliseconds(),
			p.NowMs,
			&dirty,
			&sessionSlotNew,
		)
	} else {
		decision.ThreadID = thrLogical
		decision.ParentThreadID = p.ParentThreadID
		decision.SessionID = cmp.Or(p.LogicalSessionID, thrLogical)
	}
	if decision.ParentThreadID != "" && (decision.ThreadID == "" || strings.EqualFold(decision.ThreadID, decision.ParentThreadID)) {
		var cChanged bool
		decision.ThreadID, cChanged = s.ensureDistinctChildThread("sub_thr:"+thrLogical, decision.ParentThreadID, p.Cfg.SessionTTL.Milliseconds(), p.NowMs)
		dirty = dirty || cChanged
	}
	decision.SessionSlotNew = sessionSlotNew
	decision.SessionReused = sessionReused

	if p.IsPrewarm || strings.EqualFold(p.RequestKind, "prewarm") {
		decision.TurnID = ""
		decision.RootTurnID = ""
		decision.ParentTurnID = ""
		decision.TurnIDMap = s.snapshotTurnIDMap(p.NowMs)
		return decision, dirty
	}

	if p.Cfg.TurnPoolSize == 0 || p.isTurnPoolExempt() {
		decision.TurnID = p.TurnID
		decision.RootTurnID = p.RootTurnID
		decision.ParentTurnID = p.ParentTurnID
		decision.TurnIDMap = s.snapshotTurnIDMap(p.NowMs)
		return decision, dirty
	}

	decision.TurnPooled = true
	ownerSession := cmp.Or(pooledParent, decision.ThreadID)
	threadTs := plausibleUUIDv7TsAt(decision.ThreadID, p.NowMs)
	parentThreadTs := plausibleUUIDv7TsAt(pooledParent, p.NowMs)
	ownerTs := plausibleUUIDv7TsAt(ownerSession, p.NowMs)
	floorTs := max(ownerTs, threadTs)

	tRes, tChanged := s.resolveRootTurn(
		p,
		allowPassthrough && !p.SynthesizedTurnUUID,
		ownerSession,
		floorTs,
		parentThreadTs,
	)
	dirty = dirty || tChanged
	decision.TurnID = tRes.turnID
	decision.RootTurnID = tRes.rootTurnID
	decision.ParentTurnID = tRes.parentTurnID
	if tRes.parentThreadID != "" && decision.ParentThreadID == "" {
		decision.ParentThreadID = tRes.parentThreadID
	}
	if decision.ParentThreadID != "" && (decision.ThreadID == "" || strings.EqualFold(decision.ThreadID, decision.ParentThreadID)) {
		var cChanged bool
		decision.ThreadID, cChanged = s.ensureDistinctChildThread("sub_thr:"+thrLogical, decision.ParentThreadID, p.Cfg.SessionTTL.Milliseconds(), p.NowMs)
		dirty = dirty || cChanged
	}
	decision.BorrowedSubagent = tRes.borrowedSubagent
	decision.TurnSlotNew = tRes.slotNew
	decision.TurnBorrowed = tRes.borrowed
	decision.TurnIDMap = s.snapshotTurnIDMap(p.NowMs)
	return decision, dirty
}

func (s *AccountPoolState) resolveSessionIDField(
	rawSession, origThread, pooledThread, origParent, pooledParent string,
	allowPassthrough bool,
	poolSize int,
	ttlMs, nowMs int64,
	dirty, slotNew *bool,
) string {
	rawSession = strings.TrimSpace(rawSession)
	if rawSession == "" || strings.EqualFold(rawSession, origThread) {
		return pooledThread
	}
	if origParent != "" && strings.EqualFold(rawSession, origParent) {
		return pooledParent
	}
	if pfx, rhs, ok := splitPrefixedSession(rawSession); ok {
		if strings.EqualFold(rhs, origThread) {
			return pfx + ":" + pooledThread
		}
		if origParent != "" && strings.EqualFold(rhs, origParent) {
			return pfx + ":" + pooledParent
		}
		id, isNew, _, ch := s.resolveSessionSlot(rhs, rhs, allowPassthrough, "", poolSize, ttlMs, nowMs)
		*dirty = *dirty || ch
		*slotNew = *slotNew || isNew
		return pfx + ":" + id
	}
	id, isNew, _, ch := s.resolveSessionSlot(rawSession, rawSession, allowPassthrough, "", poolSize, ttlMs, nowMs)
	*dirty = *dirty || ch
	*slotNew = *slotNew || isNew
	return id
}

func (s *AccountPoolState) ensureSessionSlotsSize(poolSize int) {
	if len(s.SessionSlots) < poolSize {
		grown := make([]*SessionSlot, poolSize)
		copy(grown, s.SessionSlots)
		s.SessionSlots = grown
	} else if len(s.SessionSlots) > poolSize {
		s.SessionSlots = s.SessionSlots[:poolSize]
	}
}

func (s *AccountPoolState) resolveSessionSlot(
	logicalID, rawCandidate string,
	allowPassthrough bool,
	avoidID string,
	poolSize int,
	ttlMs, nowMs int64,
) (resolved string, slotNew, reused, changed bool) {
	if poolSize <= 0 {
		return logicalID, false, false, false
	}
	s.ensureSessionSlotsSize(poolSize)
	if s.SessionRoutes == nil {
		s.SessionRoutes = make(map[string]SessionRoute)
	}
	s.SessionSeq++
	curSeq := s.SessionSeq

	for i, sl := range s.SessionSlots {
		if sl != nil && (nowMs >= sl.IdleDeadlineMs || nowMs >= sl.HardDeadlineMs) {
			s.SessionSlots[i] = nil
			changed = true
		}
	}

	if logicalID != "" {
		if route, ok := s.SessionRoutes[logicalID]; ok {
			if route.SlotIdx == -1 {
				if route.ID != "" && (avoidID == "" || !strings.EqualFold(route.ID, avoidID)) && nowMs < route.ExpiresAtMs {
					return route.ID, false, true, false
				}
			} else if route.SlotIdx >= 0 && route.SlotIdx < len(s.SessionSlots) {
				if sl := s.SessionSlots[route.SlotIdx]; sl != nil && sl.ID == route.ID &&
					(avoidID == "" || !strings.EqualFold(sl.ID, avoidID)) {
					sl.LastUsedSeq = curSeq
					prevIdle := sl.IdleDeadlineMs
					if sl.BoundLogical != "" && sl.BoundLogical == logicalID {
						sl.IdleDeadlineMs = min(nowMs+ttlMs, sl.HardDeadlineMs)
					}
					route.SeenAtMs = nowMs
					s.SessionRoutes[logicalID] = route
					// Throttle Redis write on pure L1 hit unless idle deadline advanced by >= 30s.
					if sl.IdleDeadlineMs-prevIdle >= 30_000 {
						changed = true
					}
					return sl.ID, false, true, changed
				}
			}
			delete(s.SessionRoutes, logicalID)
			changed = true
		}
	}

	s.pruneSessionRoutes()

	// Free slot available: admit directly!
	for idx := range poolSize {
		if s.SessionSlots[idx] != nil {
			continue
		}
		var newID string
		if allowPassthrough && IsPlausibleUUIDv7At(rawCandidate, nowMs) &&
			(avoidID == "" || !strings.EqualFold(rawCandidate, avoidID)) &&
			!s.sessionSlotUsesID(rawCandidate) {
			newID = strings.ToLower(strings.TrimSpace(rawCandidate))
		} else {
			minTs := max(nowMs, s.SessionLastTs+1)
			newID = MintDistinctUUIDv7(avoidID, minTs)
		}
		if ts := UUIDv7TimestampMs(newID); ts > s.SessionLastTs {
			s.SessionLastTs = ts
		}
		s.SessionSlots[idx] = &SessionSlot{
			ID:             newID,
			BoundLogical:   logicalID,
			CreatedAtMs:    nowMs,
			IdleDeadlineMs: nowMs + ttlMs,
			HardDeadlineMs: nowMs + ttlMs*3,
			LastUsedSeq:    curSeq,
		}
		if logicalID != "" {
			s.SessionRoutes[logicalID] = SessionRoute{
				SlotIdx:  idx,
				ID:       newID,
				SeenAtMs: nowMs,
			}
		}
		return newID, true, false, true
	}

	// Overflow: borrow LRU live slot without modifying BoundLogical or IdleDeadlineMs.
	bestIdx := -1
	var bestSeq uint64
	fallbackIdx := 0
	var fallbackSeq uint64
	hasFallback := false
	for idx, sl := range s.SessionSlots {
		if sl == nil {
			continue
		}
		if !hasFallback || sl.LastUsedSeq < fallbackSeq {
			fallbackIdx, fallbackSeq, hasFallback = idx, sl.LastUsedSeq, true
		}
		if avoidID != "" && strings.EqualFold(sl.ID, avoidID) && poolSize > 1 {
			continue
		}
		if bestIdx < 0 || sl.LastUsedSeq < bestSeq {
			bestIdx, bestSeq = idx, sl.LastUsedSeq
		}
	}
	targetIdx := bestIdx
	if targetIdx < 0 {
		targetIdx = fallbackIdx
	}
	sl := s.SessionSlots[targetIdx]
	sl.LastUsedSeq = curSeq
	if logicalID != "" {
		s.SessionRoutes[logicalID] = SessionRoute{
			SlotIdx:  targetIdx,
			ID:       sl.ID,
			SeenAtMs: nowMs,
		}
	}
	return sl.ID, false, false, true
}

func (s *AccountPoolState) ensureDistinctChildThread(routeKey, parentThreadID string, ttlMs, nowMs int64) (string, bool) {
	if s.SessionRoutes == nil {
		s.SessionRoutes = make(map[string]SessionRoute)
	}
	if routeKey != "" {
		if r, ok := s.SessionRoutes[routeKey]; ok && r.SlotIdx == -1 && r.ID != "" &&
			!strings.EqualFold(r.ID, parentThreadID) && nowMs < r.ExpiresAtMs {
			return r.ID, false
		}
	}
	s.pruneSessionRoutesAt(nowMs)
	minTs := max(nowMs, max(s.SessionLastTs+1, plausibleUUIDv7TsAt(parentThreadID, nowMs)+1))
	newID := MintDistinctUUIDv7(parentThreadID, minTs)
	if ts := UUIDv7TimestampMs(newID); ts > s.SessionLastTs {
		s.SessionLastTs = ts
	}
	effTTL := max(ttlMs, int64(30*60_000))
	if routeKey != "" {
		s.SessionRoutes[routeKey] = SessionRoute{
			SlotIdx:     -1,
			ID:          newID,
			SeenAtMs:    nowMs,
			ExpiresAtMs: nowMs + effTTL,
		}
	}
	return newID, true
}

func (s *AccountPoolState) sessionSlotUsesID(candidate string) bool {
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, candidate) {
			return true
		}
	}
	return false
}

func (s *AccountPoolState) pruneSessionRoutes() {
	s.pruneSessionRoutesAt(0)
}

func (s *AccountPoolState) pruneSessionRoutesAt(nowMs int64) {
	if len(s.SessionRoutes) < maxPoolRoutesPerMap {
		return
	}
	for k, r := range s.SessionRoutes {
		if r.SlotIdx == -1 {
			if r.ID == "" || (nowMs > 0 && nowMs >= r.ExpiresAtMs) {
				delete(s.SessionRoutes, k)
			}
			continue
		}
		if r.SlotIdx < 0 || r.SlotIdx >= len(s.SessionSlots) ||
			s.SessionSlots[r.SlotIdx] == nil || s.SessionSlots[r.SlotIdx].ID != r.ID {
			delete(s.SessionRoutes, k)
		}
	}
	for len(s.SessionRoutes) >= maxPoolRoutesPerMap {
		var oldestKey string
		var oldestTs int64
		first := true
		for k, r := range s.SessionRoutes {
			if first || r.SeenAtMs < oldestTs {
				oldestKey, oldestTs, first = k, r.SeenAtMs, false
			}
		}
		if first {
			break
		}
		delete(s.SessionRoutes, oldestKey)
	}
}

type turnResolution struct {
	rootTurnID       string
	parentTurnID     string
	parentThreadID   string
	borrowedSubagent string
	turnID           string
	slotNew          bool
	borrowed         bool
}

func (s *AccountPoolState) ensureTurnSlotsSize(poolSize int) {
	if len(s.TurnSlots) < poolSize {
		grown := make([]*RootTurnSlot, poolSize)
		copy(grown, s.TurnSlots)
		s.TurnSlots = grown
	} else if len(s.TurnSlots) > poolSize {
		s.TurnSlots = s.TurnSlots[:poolSize]
	}
}

func (s *AccountPoolState) resolveRootTurn(
	p poolResolveParams,
	allowPassthrough bool,
	ownerSession string,
	minTsMs, parentThreadTsMs int64,
) (res turnResolution, changed bool) {
	poolSize := p.Cfg.TurnPoolSize
	ttlMs := p.Cfg.TurnTTL.Milliseconds()
	nowMs := p.NowMs
	s.ensureTurnSlotsSize(poolSize)
	if s.TurnRoutes == nil {
		s.TurnRoutes = make(map[string]RootTurnRoute)
	}
	if s.RootLineage == nil {
		s.RootLineage = make(map[string]RootLineageEntry)
	}
	if s.TurnIDMap == nil {
		s.TurnIDMap = make(map[string]MappedTurnEntry)
	}

	s.TurnSeq++
	curSeq := s.TurnSeq
	routeTTL := max(ttlMs*2, p.Cfg.SessionTTL.Milliseconds())
	if routeTTL < (4 * time.Hour).Milliseconds() {
		routeTTL = (4 * time.Hour).Milliseconds()
	}
	contExp := nowMs + routeTTL

	for i, sl := range s.TurnSlots {
		if sl != nil && nowMs >= sl.ExpiresAtMs {
			s.TurnSlots[i] = nil
			changed = true
		}
	}
	s.pruneTurnMaps(nowMs)

	thr := cmp.Or(p.LogicalThreadID, p.RawClientThreadUUID)
	logicalRoot := strings.ToLower(strings.TrimSpace(cmp.Or(
		p.RootTurnID,
		p.ParentTurnID,
		p.ParentThreadID,
		p.TurnID,
		thr,
	)))
	turnKey := p.effectiveTurnRouteKey()

	if !p.IsSubagent {
		if turnKey != "" {
			if route, ok := s.TurnRoutes[turnKey]; ok {
				if nowMs < route.ExpiresAtMs && (!p.PreferBorrow || s.isTurnRouteBackingSlotLive(route, nowMs)) {
					if route.SlotIdx >= 0 && route.SlotIdx < len(s.TurnSlots) {
						if sl := s.TurnSlots[route.SlotIdx]; sl != nil && sl.ID == route.RootTurnID {
							sl.LastUsedSeq = curSeq
						}
					}
					route.SeenAtMs = nowMs
					s.TurnRoutes[turnKey] = route
					if lin, lok := s.RootLineage[logicalRoot]; lok {
						lin.SeenAtMs = nowMs
						s.RootLineage[logicalRoot] = lin
					}
					if p.TurnID != "" {
						lk := strings.ToLower(strings.TrimSpace(p.TurnID))
						if m, mok := s.TurnIDMap[lk]; mok {
							m.SeenAtMs = nowMs
							s.TurnIDMap[lk] = m
						}
					}
					return turnResolution{
						rootTurnID:       route.RootTurnID,
						parentTurnID:     route.ParentTurnID,
						parentThreadID:   route.ParentThreadID,
						borrowedSubagent: route.BorrowedSubagent,
						turnID:           route.TurnID,
						borrowed:         !strings.EqualFold(route.RootTurnID, route.TurnID),
					}, changed
				}
				delete(s.TurnRoutes, turnKey)
				changed = true
			}
		}

		// Free root-turn slot available (unless PreferBorrow asks an auxiliary/classifier call
		// to borrow an already-live slot instead of burning the 5-slot user-turn quota):
		skipFreeForBorrow := p.PreferBorrow && hasLiveTurnSlot(s.TurnSlots)
		if !skipFreeForBorrow {
			for idx := range poolSize {
				if s.TurnSlots[idx] != nil {
					continue
				}
				var rootID string
				if allowPassthrough && IsPlausibleUUIDv7At(p.TurnID, nowMs) &&
					UUIDv7TimestampMs(p.TurnID) >= minTsMs && !s.turnSlotUsesID(p.TurnID) {
					rootID = strings.ToLower(strings.TrimSpace(p.TurnID))
				} else {
					floor := max(nowMs, max(minTsMs, s.TurnLastTs+1))
					rootID = MintUUIDv7WithMinTs(floor)
				}
				if ts := UUIDv7TimestampMs(rootID); ts > s.TurnLastTs {
					s.TurnLastTs = ts
				}
				s.TurnSlots[idx] = &RootTurnSlot{
					ID:           rootID,
					OwnerSession: ownerSession,
					LastTurnID:   rootID,
					CreatedAtMs:  nowMs,
					ExpiresAtMs:  nowMs + ttlMs,
					LastUsedSeq:  curSeq,
				}
				if turnKey != "" {
					s.TurnRoutes[turnKey] = RootTurnRoute{
						SlotIdx:     idx,
						RootTurnID:  rootID,
						TurnID:      rootID,
						ExpiresAtMs: contExp,
						SeenAtMs:    nowMs,
					}
				}
				for _, rootKey := range []string{
					logicalRoot,
					strings.ToLower(strings.TrimSpace(p.TurnID)),
					strings.ToLower(strings.TrimSpace(p.RawClientTurnID)),
					strings.ToLower(strings.TrimSpace(thr)),
				} {
					if rootKey != "" {
						s.RootLineage[rootKey] = RootLineageEntry{
							SlotIdx:     idx,
							RootTurnID:  rootID,
							ExpiresAtMs: contExp,
							SeenAtMs:    nowMs,
						}
					}
				}
				s.recordTurnIDRewrite(p, p.TurnID, rootID, rootID, contExp, nowMs)
				return turnResolution{
					rootTurnID: rootID,
					turnID:     rootID,
					slotNew:    true,
				}, true
			}
		}

		// Overflow beyond TurnPoolSize within fixed 10m window (or PreferBorrow): borrow active slot
		// (prefer same ownerSession) WITHOUT extending slot.ExpiresAtMs, and emit turn_id != root_turn_id
		// with causal parent_turn_id (and collab_spawn lineage when borrowing across threads).
		targetIdx := pickBorrowTurnSlot(s.TurnSlots, ownerSession)
		sl := s.TurnSlots[targetIdx]
		sl.LastUsedSeq = curSeq
		borrowedRoot := sl.ID

		rTs := UUIDv7TimestampMs(borrowedRoot)
		lastTurnTs := UUIDv7TimestampMs(sl.LastTurnID)
		tMin := max(minTsMs, max(rTs+1, max(lastTurnTs+1, s.TurnLastTs+1)))
		var turnID string
		if allowPassthrough && IsPlausibleUUIDv7At(p.TurnID, nowMs) {
			aligned := AlignUUIDv7MinTs(strings.ToLower(strings.TrimSpace(p.TurnID)), tMin)
			if !strings.EqualFold(aligned, borrowedRoot) {
				turnID = aligned
			} else {
				turnID = MintDistinctUUIDv7(borrowedRoot, max(nowMs, tMin))
			}
		} else {
			turnID = MintDistinctUUIDv7(borrowedRoot, max(nowMs, tMin))
		}
		if ts := UUIDv7TimestampMs(turnID); ts > s.TurnLastTs {
			s.TurnLastTs = ts
		}

		parentTurnID := cmp.Or(sl.LastTurnID, borrowedRoot)
		var parentThreadID, borrowedSubagent string
		if p.PreferBorrow {
			if !strings.EqualFold(strings.TrimSpace(p.ThreadSource), "thread_title") && sl.OwnerSession != "" {
				parentThreadID = sl.OwnerSession
				borrowedSubagent = "collab_spawn"
			}
		} else if sl.OwnerSession != "" && ownerSession != "" && !strings.EqualFold(sl.OwnerSession, ownerSession) {
			parentThreadID = sl.OwnerSession
			borrowedSubagent = "collab_spawn"
		} else {
			sl.LastTurnID = turnID
		}

		if turnKey != "" {
			s.TurnRoutes[turnKey] = RootTurnRoute{
				SlotIdx:          targetIdx,
				RootTurnID:       borrowedRoot,
				TurnID:           turnID,
				ParentTurnID:     parentTurnID,
				ParentThreadID:   parentThreadID,
				BorrowedSubagent: borrowedSubagent,
				ExpiresAtMs:      contExp,
				SeenAtMs:         nowMs,
			}
		}
		if !p.PreferBorrow {
			for _, rootKey := range []string{
				logicalRoot,
				strings.ToLower(strings.TrimSpace(p.TurnID)),
				strings.ToLower(strings.TrimSpace(p.RawClientTurnID)),
				strings.ToLower(strings.TrimSpace(thr)),
			} {
				if rootKey != "" {
					s.RootLineage[rootKey] = RootLineageEntry{
						SlotIdx:     targetIdx,
						RootTurnID:  borrowedRoot,
						ExpiresAtMs: contExp,
						SeenAtMs:    nowMs,
					}
				}
			}
			s.recordTurnIDRewrite(p, p.TurnID, turnID, borrowedRoot, contExp, nowMs)
		}
		return turnResolution{
			rootTurnID:       borrowedRoot,
			parentTurnID:     parentTurnID,
			parentThreadID:   parentThreadID,
			borrowedSubagent: borrowedSubagent,
			turnID:           turnID,
			borrowed:         true,
		}, true
	}

	// Subagent turn resolution (Root -> Child -> Grandchild):
	var rootSlotIdx int
	var effectiveRootTurn string
	slotNew := false
	foundLineage := false
	for _, candKey := range []string{
		logicalRoot,
		strings.ToLower(strings.TrimSpace(p.ParentTurnID)),
		strings.ToLower(strings.TrimSpace(p.ParentThreadID)),
	} {
		if candKey == "" {
			continue
		}
		if lin, ok := s.RootLineage[candKey]; ok && nowMs < lin.ExpiresAtMs {
			if lin.SlotIdx >= 0 && lin.SlotIdx < len(s.TurnSlots) {
				if sl := s.TurnSlots[lin.SlotIdx]; sl != nil && sl.ID == lin.RootTurnID {
					sl.LastUsedSeq = curSeq
				}
			}
			lin.SeenAtMs = nowMs
			s.RootLineage[candKey] = lin
			rootSlotIdx, effectiveRootTurn, foundLineage = lin.SlotIdx, lin.RootTurnID, true
			break
		}
	}
	if !foundLineage && strings.TrimSpace(p.ParentTurnID) != "" {
		if mapped, ok := s.TurnIDMap[strings.ToLower(strings.TrimSpace(p.ParentTurnID))]; ok && nowMs < mapped.ExpiresAtMs && mapped.RootTurnID != "" {
			effectiveRootTurn = mapped.RootTurnID
			rootSlotIdx = -1
			for idx, sl := range s.TurnSlots {
				if sl != nil && strings.EqualFold(sl.ID, effectiveRootTurn) {
					sl.LastUsedSeq = curSeq
					rootSlotIdx = idx
					break
				}
			}
			foundLineage = true
		}
	}
	if !foundLineage {
		freeIdx := -1
		for idx := range poolSize {
			if s.TurnSlots[idx] == nil {
				freeIdx = idx
				break
			}
		}
		if freeIdx >= 0 {
			var rootID string
			if allowPassthrough && IsPlausibleUUIDv7At(p.RootTurnID, nowMs) &&
				UUIDv7TimestampMs(p.RootTurnID) >= minTsMs && !s.turnSlotUsesID(p.RootTurnID) {
				rootID = strings.ToLower(strings.TrimSpace(p.RootTurnID))
			} else {
				floor := max(nowMs, max(minTsMs, s.TurnLastTs+1))
				rootID = MintUUIDv7WithMinTs(floor)
			}
			if ts := UUIDv7TimestampMs(rootID); ts > s.TurnLastTs {
				s.TurnLastTs = ts
			}
			s.TurnSlots[freeIdx] = &RootTurnSlot{
				ID:           rootID,
				OwnerSession: ownerSession,
				LastTurnID:   rootID,
				CreatedAtMs:  nowMs,
				ExpiresAtMs:  nowMs + ttlMs,
				LastUsedSeq:  curSeq,
			}
			if logicalRoot != "" {
				s.RootLineage[logicalRoot] = RootLineageEntry{
					SlotIdx:     freeIdx,
					RootTurnID:  rootID,
					ExpiresAtMs: contExp,
					SeenAtMs:    nowMs,
				}
			}
			rootSlotIdx, effectiveRootTurn, slotNew, changed = freeIdx, rootID, true, true
		} else {
			targetIdx := pickBorrowTurnSlot(s.TurnSlots, ownerSession)
			sl := s.TurnSlots[targetIdx]
			sl.LastUsedSeq = curSeq
			borrowedRoot := sl.ID
			if logicalRoot != "" {
				s.RootLineage[logicalRoot] = RootLineageEntry{
					SlotIdx:     targetIdx,
					RootTurnID:  borrowedRoot,
					ExpiresAtMs: contExp,
					SeenAtMs:    nowMs,
				}
			}
			rootSlotIdx, effectiveRootTurn, changed = targetIdx, borrowedRoot, true
		}
	}

	rootTs := UUIDv7TimestampMs(effectiveRootTurn)
	var effectiveParentTurn string
	if origPT := strings.TrimSpace(p.ParentTurnID); origPT != "" {
		lk := strings.ToLower(origPT)
		if mapped, ok := s.TurnIDMap[lk]; ok && nowMs < mapped.ExpiresAtMs {
			mapped.SeenAtMs = nowMs
			s.TurnIDMap[lk] = mapped
			effectiveParentTurn = mapped.TurnID
		} else if strings.EqualFold(origPT, effectiveRootTurn) {
			effectiveParentTurn = effectiveRootTurn
		} else if allowPassthrough && IsPlausibleUUIDv7At(origPT, nowMs) {
			effectiveParentTurn = AlignUUIDv7MinTs(lk, rootTs)
			if !strings.EqualFold(lk, effectiveParentTurn) && (!p.SynthesizedTurnUUID || strings.TrimSpace(p.RawClientTurnID) != "") {
				s.TurnIDMap[lk] = MappedTurnEntry{
					TurnID:      effectiveParentTurn,
					RootTurnID:  effectiveRootTurn,
					ExpiresAtMs: contExp,
					SeenAtMs:    nowMs,
				}
				changed = true
			}
		} else {
			pMin := max(nowMs, max(rootTs, parentThreadTsMs)+1)
			effectiveParentTurn = MintDistinctUUIDv7(effectiveRootTurn, pMin)
			if !strings.EqualFold(lk, effectiveParentTurn) && (!p.SynthesizedTurnUUID || strings.TrimSpace(p.RawClientTurnID) != "") {
				s.TurnIDMap[lk] = MappedTurnEntry{
					TurnID:      effectiveParentTurn,
					RootTurnID:  effectiveRootTurn,
					ExpiresAtMs: contExp,
					SeenAtMs:    nowMs,
				}
			}
			changed = true
		}
	}

	if turnKey != "" {
		if route, ok := s.TurnRoutes[turnKey]; ok && nowMs < route.ExpiresAtMs {
			route.SeenAtMs = nowMs
			s.TurnRoutes[turnKey] = route
			return turnResolution{
				rootTurnID:   effectiveRootTurn,
				parentTurnID: effectiveParentTurn,
				turnID:       route.TurnID,
				slotNew:      slotNew,
				borrowed:     true,
			}, changed
		}
	}

	parentTurnTs := UUIDv7TimestampMs(effectiveParentTurn)
	tMin := max(minTsMs, max(rootTs+1, max(parentTurnTs+1, s.TurnLastTs+1)))
	var subTurnID string
	if allowPassthrough && IsPlausibleUUIDv7At(p.TurnID, nowMs) {
		cand := strings.ToLower(strings.TrimSpace(p.TurnID))
		// Keep client canonical UUIDv7 untouched unless it collides with root/parent or precedes them.
		aligned := AlignUUIDv7MinTs(cand, max(rootTs+1, parentTurnTs+1))
		if !strings.EqualFold(aligned, effectiveRootTurn) &&
			(effectiveParentTurn == "" || !strings.EqualFold(aligned, effectiveParentTurn)) {
			subTurnID = aligned
		}
	}
	if subTurnID == "" {
		subTurnID = MintDistinctUUIDv7(effectiveRootTurn, max(nowMs, tMin))
		for effectiveParentTurn != "" && strings.EqualFold(subTurnID, effectiveParentTurn) {
			subTurnID = MintDistinctUUIDv7(effectiveRootTurn, max(nowMs, tMin+1))
		}
	}
	if ts := UUIDv7TimestampMs(subTurnID); ts > s.TurnLastTs {
		s.TurnLastTs = ts
	}
	if turnKey != "" {
		s.TurnRoutes[turnKey] = RootTurnRoute{
			SlotIdx:     rootSlotIdx,
			RootTurnID:  effectiveRootTurn,
			TurnID:      subTurnID,
			ExpiresAtMs: contExp,
			SeenAtMs:    nowMs,
		}
	}
	for _, subKey := range []string{
		strings.ToLower(strings.TrimSpace(p.TurnID)),
		strings.ToLower(strings.TrimSpace(p.RawClientTurnID)),
		strings.ToLower(subTurnID),
		strings.ToLower(strings.TrimSpace(thr)),
	} {
		if subKey != "" {
			s.RootLineage[subKey] = RootLineageEntry{
				SlotIdx:     rootSlotIdx,
				RootTurnID:  effectiveRootTurn,
				ExpiresAtMs: contExp,
				SeenAtMs:    nowMs,
			}
		}
	}
	s.recordTurnIDRewrite(p, p.TurnID, subTurnID, effectiveRootTurn, contExp, nowMs)
	return turnResolution{
		rootTurnID:   effectiveRootTurn,
		parentTurnID: effectiveParentTurn,
		turnID:       subTurnID,
		slotNew:      slotNew,
		borrowed:     true,
	}, true
}

func (s *AccountPoolState) recordTurnIDRewrite(p poolResolveParams, origTurn, finalTurn, rootTurn string, contExp, nowMs int64) {
	if finalTurn == "" {
		return
	}
	rawClientTurn := strings.ToLower(strings.TrimSpace(p.RawClientTurnID))
	// Stateless synthesized turn_id requests carry no explicit client turn_id: write 0 TurnIDMap entries.
	if p.SynthesizedTurnUUID && rawClientTurn == "" {
		return
	}
	origKey := strings.ToLower(strings.TrimSpace(origTurn))
	if origKey != "" && !strings.EqualFold(origKey, finalTurn) {
		s.TurnIDMap[origKey] = MappedTurnEntry{
			TurnID:      finalTurn,
			RootTurnID:  rootTurn,
			ExpiresAtMs: contExp,
			SeenAtMs:    nowMs,
		}
	}
	if rawClientTurn != "" && !strings.EqualFold(rawClientTurn, origKey) && !strings.EqualFold(rawClientTurn, finalTurn) {
		s.TurnIDMap[rawClientTurn] = MappedTurnEntry{
			TurnID:      finalTurn,
			RootTurnID:  rootTurn,
			ExpiresAtMs: contExp,
			SeenAtMs:    nowMs,
		}
	}
}

func (s *AccountPoolState) isTurnRouteBackingSlotLive(r RootTurnRoute, nowMs int64) bool {
	if r.SlotIdx < 0 || r.SlotIdx >= len(s.TurnSlots) {
		return false
	}
	sl := s.TurnSlots[r.SlotIdx]
	return sl != nil && sl.ID == r.RootTurnID && nowMs < sl.ExpiresAtMs
}

func (s *AccountPoolState) hasLiveTurnSlotAt(nowMs int64) bool {
	for _, sl := range s.TurnSlots {
		if sl != nil && nowMs < sl.ExpiresAtMs {
			return true
		}
	}
	return false
}

func (s *AccountPoolState) findBorrowTurnOwnerAt(thrLogical string, sessionPoolSize int, nowMs int64) string {
	var live []*RootTurnSlot
	for _, sl := range s.TurnSlots {
		if sl != nil && nowMs < sl.ExpiresAtMs {
			live = append(live, sl)
		}
	}
	if len(live) == 0 {
		return ""
	}
	preferredOwner := ""
	if thrLogical != "" && len(s.SessionRoutes) > 0 {
		if r, ok := s.SessionRoutes[thrLogical]; ok {
			if sessionPoolSize <= 0 || s.hasLiveSessionRoute(thrLogical, "", sessionPoolSize, nowMs) {
				preferredOwner = r.ID
			}
		}
	}
	idx := pickBorrowTurnSlot(live, preferredOwner)
	if idx < 0 || idx >= len(live) {
		return ""
	}
	return strings.TrimSpace(live[idx].OwnerSession)
}

func (s *AccountPoolState) turnSlotUsesID(candidate string) bool {
	for _, sl := range s.TurnSlots {
		if sl != nil && strings.EqualFold(sl.ID, candidate) {
			return true
		}
	}
	return false
}

func hasLiveTurnSlot(slots []*RootTurnSlot) bool {
	for _, sl := range slots {
		if sl != nil {
			return true
		}
	}
	return false
}

func pickBorrowTurnSlot(slots []*RootTurnSlot, ownerSession string) int {
	bestOwnerIdx := -1
	var bestOwnerSeq uint64
	bestGlobalIdx := 0
	var bestGlobalSeq uint64
	hasGlobal := false
	for idx, sl := range slots {
		if sl == nil {
			continue
		}
		if ownerSession != "" && sl.OwnerSession == ownerSession {
			if bestOwnerIdx < 0 || sl.LastUsedSeq < bestOwnerSeq {
				bestOwnerIdx, bestOwnerSeq = idx, sl.LastUsedSeq
			}
		}
		if !hasGlobal || sl.LastUsedSeq < bestGlobalSeq {
			bestGlobalIdx, bestGlobalSeq, hasGlobal = idx, sl.LastUsedSeq, true
		}
	}
	if bestOwnerIdx >= 0 {
		return bestOwnerIdx
	}
	return bestGlobalIdx
}

func (s *AccountPoolState) pruneTurnMaps(nowMs int64) {
	if len(s.TurnRoutes) >= maxPoolRoutesPerMap {
		for k, v := range s.TurnRoutes {
			if nowMs >= v.ExpiresAtMs {
				delete(s.TurnRoutes, k)
			}
		}
		for len(s.TurnRoutes) >= maxPoolRoutesPerMap {
			var oldest string
			var oldestTs int64
			first := true
			for k, v := range s.TurnRoutes {
				if first || v.SeenAtMs < oldestTs {
					oldest, oldestTs, first = k, v.SeenAtMs, false
				}
			}
			if first {
				break
			}
			delete(s.TurnRoutes, oldest)
		}
	}
	if len(s.RootLineage) >= maxPoolRoutesPerMap {
		for k, v := range s.RootLineage {
			if nowMs >= v.ExpiresAtMs {
				delete(s.RootLineage, k)
			}
		}
		for len(s.RootLineage) >= maxPoolRoutesPerMap {
			var oldest string
			var oldestTs int64
			first := true
			for k, v := range s.RootLineage {
				if first || v.SeenAtMs < oldestTs {
					oldest, oldestTs, first = k, v.SeenAtMs, false
				}
			}
			if first {
				break
			}
			delete(s.RootLineage, oldest)
		}
	}
	if len(s.TurnIDMap) >= maxPoolRoutesPerMap {
		for k, v := range s.TurnIDMap {
			if nowMs >= v.ExpiresAtMs {
				delete(s.TurnIDMap, k)
			}
		}
		for len(s.TurnIDMap) >= maxTurnIDMapEntries {
			var oldest string
			var oldestTs int64
			first := true
			for k, v := range s.TurnIDMap {
				if first || v.SeenAtMs < oldestTs {
					oldest, oldestTs, first = k, v.SeenAtMs, false
				}
			}
			if first {
				break
			}
			delete(s.TurnIDMap, oldest)
		}
	}
}

func (s *AccountPoolState) snapshotTurnIDMap(nowMs int64) map[string]string {
	if len(s.TurnIDMap) == 0 {
		return nil
	}
	out := make(map[string]string, len(s.TurnIDMap))
	for k, v := range s.TurnIDMap {
		if nowMs < v.ExpiresAtMs {
			out[k] = v.TurnID
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// MarshalBounded serializes AccountPoolState to JSON guaranteed <= 48 KiB.
func (s *AccountPoolState) MarshalBounded() []byte {
	for {
		b, err := json.Marshal(s)
		if err != nil {
			return []byte(`{}`)
		}
		if len(b) <= maxPoolStateBytes {
			return b
		}
		if !s.dropOneOldestRoute() {
			return b
		}
	}
}

func (s *AccountPoolState) dropOneOldestRoute() bool {
	if len(s.TurnRoutes) > 0 {
		var oldest string
		var ts int64
		first := true
		for k, v := range s.TurnRoutes {
			if first || v.SeenAtMs < ts {
				oldest, ts, first = k, v.SeenAtMs, false
			}
		}
		delete(s.TurnRoutes, oldest)
		return true
	}
	if len(s.RootLineage) > 0 {
		var oldest string
		var ts int64
		first := true
		for k, v := range s.RootLineage {
			if first || v.SeenAtMs < ts {
				oldest, ts, first = k, v.SeenAtMs, false
			}
		}
		delete(s.RootLineage, oldest)
		return true
	}
	if len(s.TurnIDMap) > 0 {
		var oldest string
		var ts int64
		first := true
		for k, v := range s.TurnIDMap {
			if first || v.SeenAtMs < ts {
				oldest, ts, first = k, v.SeenAtMs, false
			}
		}
		delete(s.TurnIDMap, oldest)
		return true
	}
	if len(s.SessionRoutes) > 0 {
		var oldest string
		var ts int64
		first := true
		for k, v := range s.SessionRoutes {
			if first || v.SeenAtMs < ts {
				oldest, ts, first = k, v.SeenAtMs, false
			}
		}
		delete(s.SessionRoutes, oldest)
		return true
	}
	return false
}

// ---------------------------------------------------------------- UUID helpers

// ParseCanonicalUUID strictly validates a 36-byte canonical RFC 9562 hyphenated UUID
// (without trimming leading/trailing spaces when strict36 == true).
func ParseCanonicalUUID(raw string) (out [16]byte, version byte, ok bool) {
	if len(raw) != 36 || raw[8] != '-' || raw[13] != '-' || raw[18] != '-' || raw[23] != '-' {
		return out, 0, false
	}
	var hexBuf [32]byte
	copy(hexBuf[0:8], raw[0:8])
	copy(hexBuf[8:12], raw[9:13])
	copy(hexBuf[12:16], raw[14:18])
	copy(hexBuf[16:20], raw[19:23])
	copy(hexBuf[20:32], raw[24:36])
	if _, err := hex.Decode(out[:], hexBuf[:]); err != nil {
		return [16]byte{}, 0, false
	}
	if (out[8] & 0xc0) != 0x80 {
		return [16]byte{}, 0, false
	}
	return out, out[6] >> 4, true
}

// IsCanonicalUUID reports whether raw is an exact 36-byte canonical RFC 9562 UUID.
func IsCanonicalUUID(raw string) bool {
	_, _, ok := ParseCanonicalUUID(raw)
	return ok
}

// IsPlausibleUUIDv7 reports whether raw (after trimming) is a canonical RFC 9562 UUIDv7
// with a plausible timestamp (>= 2000-01-01T00:00:00Z).
func IsPlausibleUUIDv7(raw string) bool {
	return IsPlausibleUUIDv7At(raw, 0)
}

// IsPlausibleUUIDv7At reports whether raw (after trimming) is a canonical RFC 9562 UUIDv7
// with timestamp >= 2000-01-01T00:00:00Z and (when nowMs >= minPlausibleUUIDv7Ms)
// not more than 5 minutes in the future.
func IsPlausibleUUIDv7At(raw string, nowMs int64) bool {
	b, ver, ok := ParseCanonicalUUID(strings.TrimSpace(raw))
	if !ok || ver != 7 {
		return false
	}
	ts := extractUUIDv7Ts(b)
	if ts < minPlausibleUUIDv7Ms {
		return false
	}
	if nowMs >= minPlausibleUUIDv7Ms && ts > nowMs+maxFutureUUIDv7SkewMs {
		return false
	}
	return true
}

// UUIDv7TimestampMs extracts the 48-bit Unix millisecond timestamp from a UUIDv7 string,
// or returns 0 when raw is not a valid UUIDv7.
func UUIDv7TimestampMs(raw string) int64 {
	b, ver, ok := ParseCanonicalUUID(strings.TrimSpace(raw))
	if !ok || ver != 7 {
		return 0
	}
	return extractUUIDv7Ts(b)
}

func plausibleUUIDv7TsAt(raw string, nowMs int64) int64 {
	if !IsPlausibleUUIDv7At(raw, nowMs) {
		return 0
	}
	return UUIDv7TimestampMs(raw)
}

func extractUUIDv7Ts(b [16]byte) int64 {
	return int64(b[0])<<40 | int64(b[1])<<32 | int64(b[2])<<24 |
		int64(b[3])<<16 | int64(b[4])<<8 | int64(b[5])
}

func putUUIDv7Ts(b *[16]byte, tsMs int64) {
	b[0] = byte(tsMs >> 40)
	b[1] = byte(tsMs >> 32)
	b[2] = byte(tsMs >> 24)
	b[3] = byte(tsMs >> 16)
	b[4] = byte(tsMs >> 8)
	b[5] = byte(tsMs)
}

func formatUUIDBytes(b [16]byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		uint32(b[0])<<24|uint32(b[1])<<16|uint32(b[2])<<8|uint32(b[3]),
		uint16(b[4])<<8|uint16(b[5]),
		uint16(b[6])<<8|uint16(b[7]),
		uint16(b[8])<<8|uint16(b[9]),
		uint64(b[10])<<40|uint64(b[11])<<32|uint64(b[12])<<24|uint64(b[13])<<16|uint64(b[14])<<8|uint64(b[15]),
	)
}

// MintUUIDv7WithMinTs generates a fresh random RFC 9562 UUIDv7 with timestamp >= minTsMs.
func MintUUIDv7WithMinTs(minTsMs int64) string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	putUUIDv7Ts(&b, max(minTsMs, minPlausibleUUIDv7Ms))
	b[6] = (b[6] & 0x0f) | 0x70
	b[8] = (b[8] & 0x3f) | 0x80
	return formatUUIDBytes(b)
}

// MintDistinctUUIDv7 mints a UUIDv7 distinct from avoidID.
func MintDistinctUUIDv7(avoidID string, minTsMs int64) string {
	for {
		id := MintUUIDv7WithMinTs(minTsMs)
		if avoidID == "" || !strings.EqualFold(id, avoidID) {
			return id
		}
	}
}

// AlignUUIDv7MinTs ensures a canonical UUIDv7 has timestamp >= minTsMs while preserving
// its deterministic lower 80 bits.
func AlignUUIDv7MinTs(raw string, minTsMs int64) string {
	if minTsMs <= 0 {
		return raw
	}
	b, ver, ok := ParseCanonicalUUID(strings.TrimSpace(raw))
	if !ok || ver != 7 {
		return raw
	}
	if extractUUIDv7Ts(b) >= minTsMs {
		return strings.ToLower(strings.TrimSpace(raw))
	}
	putUUIDv7Ts(&b, minTsMs)
	return formatUUIDBytes(b)
}

func splitPrefixedSession(raw string) (prefix, rhs string, ok bool) {
	s := strings.TrimSpace(raw)
	idx := strings.IndexByte(s, ':')
	if idx <= 0 || idx >= len(s)-1 {
		return "", "", false
	}
	p, r := s[:idx], strings.TrimSpace(s[idx+1:])
	if r == "" {
		return "", "", false
	}
	if _, err := strconv.Atoi(r); err == nil {
		return "", "", false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLower {
			return "", "", false
		}
		if !isLower && !isDigit && c != '_' && c != '-' {
			return "", "", false
		}
	}
	return p, r, true
}
