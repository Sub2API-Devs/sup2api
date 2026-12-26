package bgtelemetry

import (
	"cmp"
	"strconv"
	"sync"
)

const (
	MaxActiveTurnRecords  = 4096
	ActiveTurnRecordTTLMs = 10 * 60 * 1000
)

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
	MultiAgentVersion  string
	ServiceTier        string
	Effort             string
	Summary            string
	ThreadSource       string
	RequestKind        string
	AuxHelper          bool
	Subagent           string
	MultiAgentTurnKind string
	IsSubagent         bool
	SubagentDepth      int
	IsPrewarm          bool
	IsFirstTurn        bool
	TelemetryEnabled   bool
	WireAccessToken    string
	Auth               accountAuthSnapshot
	CreatedAtMs        int64
	prev               *activeTurnRecord
	activeTurnWireState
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

func recString(r *activeTurnRecord, fn func(*activeTurnRecord) string) string {
	if r == nil {
		return ""
	}
	return fn(r)
}

func turnRecordKey(accountID int64, threadID, turnID string) string {
	return strconv.FormatInt(accountID, 10) + "|" + threadID + "|" + turnID
}

func turnMemoKey(accountID int64, turnID string) string {
	return strconv.FormatInt(accountID, 10) + "|" + turnID
}

// TurnRecordStore maintains bounded in-memory per-turn metadata, wire config memos,
// and auth snapshots between request dispatch and stdout wire-observation ingestion.
type TurnRecordStore struct {
	mu    sync.Mutex
	turns map[string]*activeTurnRecord
	memos map[string]*turnWireMemo
}

// NewTurnRecordStore constructs an empty TurnRecordStore.
func NewTurnRecordStore() *TurnRecordStore {
	return &TurnRecordStore{
		turns: make(map[string]*activeTurnRecord),
		memos: make(map[string]*turnWireMemo),
	}
}

func (s *TurnRecordStore) deleteLocked(r *activeTurnRecord) {
	if r == nil {
		return
	}
	mThr := cmp.Or(r.LogicalThreadID, r.FinalThreadID)
	if r.TurnID != "" {
		if k1 := turnRecordKey(r.AccountID, mThr, r.TurnID); s.turns[k1] == r {
			delete(s.turns, k1)
		}
		if r.FinalThreadID != "" {
			if k2 := turnRecordKey(r.AccountID, r.FinalThreadID, r.TurnID); s.turns[k2] == r {
				delete(s.turns, k2)
			}
		}
	}
	if k3 := turnRecordKey(r.AccountID, mThr, ""); s.turns[k3] == r {
		delete(s.turns, k3)
	}
}

func (s *TurnRecordStore) sweepMemosLocked(cutoff int64) {
	for k, m := range s.memos {
		if m.UpdatedAtMs < cutoff {
			delete(s.memos, k)
		}
	}
	if len(s.memos) > MaxActiveTurnRecords {
		clear(s.memos)
	}
}

// Store inserts rec, sweeping expired entries and capping map cardinality to MaxActiveTurnRecords.
func (s *TurnRecordStore) Store(rec *activeTurnRecord) {
	if rec == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.turns) >= MaxActiveTurnRecords/2 || len(s.memos) >= MaxActiveTurnRecords/2 {
		cutoff := rec.CreatedAtMs - ActiveTurnRecordTTLMs
		for k, v := range s.turns {
			if v.CreatedAtMs < cutoff {
				v.zeroAll()
				delete(s.turns, k)
			}
		}
		s.sweepMemosLocked(cutoff)
	}

	metaThr := cmp.Or(rec.LogicalThreadID, rec.FinalThreadID)
	if rec.AuxHelper && rec.FinalThreadID != "" {
		metaThr = rec.FinalThreadID
	}
	keysNeeded := 1
	if rec.TurnID != "" {
		keysNeeded++
		if rec.FinalThreadID != "" && rec.FinalThreadID != metaThr {
			keysNeeded++
		}
	}
	for len(s.turns) >= MaxActiveTurnRecords || len(s.turns)+keysNeeded > MaxActiveTurnRecords {
		if !s.evictOldestTurnRecordLocked() {
			break
		}
	}

	if rec.TurnID != "" {
		if memo := s.memos[turnMemoKey(rec.AccountID, rec.TurnID)]; memo != nil && !rec.AuxHelper {
			rec.activeTurnWireState.mergeFrom(memo.activeTurnWireState)
		}
		primaryKey := turnRecordKey(rec.AccountID, metaThr, rec.TurnID)
		linkReplacedTurnRecord(rec, s.turns[primaryKey])
		s.turns[primaryKey] = rec
		if rec.FinalThreadID != "" && rec.FinalThreadID != metaThr {
			s.turns[turnRecordKey(rec.AccountID, rec.FinalThreadID, rec.TurnID)] = rec
		}
	}
	if !rec.AuxHelper || rec.FinalThreadID != "" {
		s.turns[turnRecordKey(rec.AccountID, metaThr, "")] = rec
	}
}

func (s *TurnRecordStore) evictOldestTurnRecordLocked() bool {
	var oldestKey string
	var oldestRec *activeTurnRecord
	for k, v := range s.turns {
		if oldestRec == nil || v.CreatedAtMs < oldestRec.CreatedAtMs {
			oldestKey, oldestRec = k, v
		}
	}
	if oldestRec == nil {
		return false
	}
	s.deleteLocked(oldestRec)
	delete(s.turns, oldestKey)
	oldestRec.zeroAll()
	return true
}

func linkReplacedTurnRecord(rec, old *activeTurnRecord) {
	if old == nil || old == rec {
		return
	}
	if rec.CreatedAtMs-old.CreatedAtMs >= 60_000 {
		old.zeroAll()
		return
	}
	if old.prev != nil {
		old.prev.zeroAll()
		old.prev = nil
	}
	rec.prev = old
}

func (s *TurnRecordStore) resolveLookupHitLocked(head *activeTurnRecord, consume, preferPrev, allowDelete bool) *activeTurnRecord {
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
		s.deleteLocked(head)
	}
	return head
}

// Lookup finds a matching activeTurnRecord, optionally consuming it on final turn_done.
func (s *TurnRecordStore) Lookup(accountID int64, logicalThreadID, finalThreadID, turnID string, consume, preferPrev bool) *activeTurnRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	primaryThr := cmp.Or(logicalThreadID, finalThreadID)
	if turnID != "" {
		for _, thr := range []string{primaryThr, finalThreadID} {
			if thr == "" {
				continue
			}
			if r, ok := s.turns[turnRecordKey(accountID, thr, turnID)]; ok {
				return s.resolveLookupHitLocked(r, consume, preferPrev, true)
			}
		}
	}
	r := s.turns[turnRecordKey(accountID, primaryThr, "")]
	return s.resolveLookupHitLocked(r, consume, preferPrev, turnID == "" || (r != nil && r.TurnID == turnID))
}

// UpdateAuth atomically updates rec.Auth under the store mutex.
func (s *TurnRecordStore) UpdateAuth(rec *activeTurnRecord, auth accountAuthSnapshot) {
	if rec == nil {
		return
	}
	s.mu.Lock()
	if rec.TelemetryEnabled {
		rec.Auth = auth
	}
	s.mu.Unlock()
}

// SweepExpired zeroes and deletes turn records and memos older than ActiveTurnRecordTTLMs.
func (s *TurnRecordStore) SweepExpired(nowMs int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := nowMs - ActiveTurnRecordTTLMs
	for k, v := range s.turns {
		if v.CreatedAtMs < cutoff {
			v.zeroAll()
			delete(s.turns, k)
		}
	}
	s.sweepMemosLocked(cutoff)
}

// ClearAndZeroAll zeroes all stored secrets and empties the turn record map on shutdown.
func (s *TurnRecordStore) ClearAndZeroAll() {
	s.mu.Lock()
	for _, r := range s.turns {
		r.zeroAll()
	}
	clear(s.turns)
	clear(s.memos)
	s.mu.Unlock()
}
