package bgtelemetry

import (
	"sync"
	"testing"
)

// Bridge observations are read on ingest workers while request goroutines still update the same turn.
func TestLookupReturnsPrivateRecord(t *testing.T) {
	newStore := func() *TurnRecordStore {
		rec := &activeTurnRecord{AccountID: 7, LogicalThreadID: "thr", FinalThreadID: "thr", TurnID: "turn", TelemetryEnabled: true, WireAccessToken: "tok"}
		rec.Auth.AccessToken = "tok"
		rec.FeatureFlags = map[string]bool{"a": true}
		s := &TurnRecordStore{turns: map[string]*activeTurnRecord{}, memos: map[string]*turnWireMemo{}}
		s.turns[turnRecordKey(7, "thr", "turn")] = rec
		s.turns[turnRecordKey(7, "thr", "")] = rec
		return s
	}

	for range 50 {
		s := newStore()
		var wg sync.WaitGroup
		wg.Go(func() {
			s.SyncWireFields(SyncActiveTurnWireInput{AccountID: 7, Model: "m", RequestKind: "turn", FeatureFlags: map[string]bool{"b": true}}, "thr", "thr", "turn")
			s.DiscardAborted(7, "thr", "thr", "turn")
		})
		if rec := s.Lookup(7, "thr", "thr", "turn", false, false); rec != nil {
			_ = rec.RequestKind + rec.Model
			_ = rec.FeatureFlags["b"]
			if rec.Auth.AccessToken != "tok" || rec.WireAccessToken != "tok" {
				t.Fatal("a returned record lost its credentials")
			}
		}
		wg.Wait()
	}

	s := newStore()
	stored := s.turns[turnRecordKey(7, "thr", "turn")]
	s.StashRateLimits(7, "", s.Lookup(7, "thr", "thr", "turn", false, false), &ObservedRateLimitsWire{}, 1)
	if stored.LastRateLimits == nil {
		t.Fatal("rate limits did not reach the stored record")
	}
	// Another turn's turn_done falls back to this record; it must not wipe it.
	s.Lookup(7, "thr", "thr", "other", true, false).zeroAll()
	if stored.WireAccessToken != "tok" {
		t.Fatal("an unrelated turn_done wiped the current turn")
	}
	if rec := s.Lookup(7, "thr", "thr", "turn", true, false); rec == nil || rec.Auth.AccessToken != "tok" {
		t.Fatal("consumed record is not usable")
	}
	if len(s.turns) != 0 || stored.WireAccessToken != "" || stored.Auth.AccessToken != "" {
		t.Fatal("consuming a record left its credentials behind")
	}
}
