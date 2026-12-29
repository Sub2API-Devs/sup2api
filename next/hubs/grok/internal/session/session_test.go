package session

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const ttl = time.Hour

var alice, bob = hubcore.CallerScope{UserID: 1, APIKeyID: 1}, hubcore.CallerScope{UserID: 2, APIKeyID: 2}

type fixture struct {
	*Store
	t   *testing.T
	db  *valkey.Client
	mr  *miniredis.Miniredis
	now time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, mr: miniredis.RunT(t), now: time.Now()}
	var err error
	f.db, err = valkey.Open(valkey.OptionsFor(identity.GrokIdentity, &config.Config{RedisURL: "redis://" + f.mr.Addr(), RedisDB: 1}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Close() })
	f.reopen()
	return f
}

// testSealer stands for the store's: a value is unreadable and only opens under its key.
type testSealer struct{}

func (testSealer) Seal(key string, plain []byte) ([]byte, error) {
	return []byte("sealed:" + hex.EncodeToString([]byte(key+"\x00"+string(plain)))), nil
}

func (testSealer) Unseal(key string, stored []byte) ([]byte, error) {
	encoded, ok := strings.CutPrefix(string(stored), "sealed:")
	raw, err := hex.DecodeString(encoded)
	plain, own := strings.CutPrefix(string(raw), key+"\x00")
	if !ok || err != nil || !own {
		return nil, errors.New("not sealed for " + key)
	}
	return []byte(plain), nil
}

func (f *fixture) reopen() {
	f.t.Helper()
	var err error
	if f.Store, err = Open(f.t.Context(), f.db, testSealer{}, func() time.Time { return f.now }, slog.New(slog.DiscardHandler)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) resolve(caller hubcore.CallerScope, seed string, size int, change ...func(*Request)) IDs {
	f.t.Helper()
	f.now = f.now.Add(time.Second)
	r := Request{AccountID: 7, Caller: caller, Seed: seed, PoolSize: size, TTL: ttl}
	for _, c := range change {
		c(&r)
	}
	ids, err := f.Resolve(f.t.Context(), r)
	if err != nil {
		f.t.Fatal(err)
	}
	_, version, ok := hubcore.ParseUUIDBytes(ids.ConversationID)
	if !ok || ids.SessionID != ids.ConversationID || version != 7 {
		f.t.Fatalf("IDs = %+v, want one UUID v7", ids)
	}
	return ids
}

func TestSlotsBelongToTheirCaller(t *testing.T) {
	f := newFixture(t)
	a, b := f.resolve(alice, "s", 2), f.resolve(bob, "s", 2)
	if a.ConversationID == b.ConversationID {
		t.Fatal("two callers with one seed share a conversation")
	}
	if again := f.resolve(alice, "s", 2); again.ConversationID != a.ConversationID {
		t.Error("a conversation changed its ID")
	}
	// Both slots are taken; bob's is the older one.
	if c := f.resolve(alice, "other", 2); c.ConversationID == b.ConversationID {
		t.Fatal("alice took over bob's conversation ID")
	}
	// Now both slots are alice's: her own oldest ID is used again.
	if c := f.resolve(alice, "third", 2); c.ConversationID != a.ConversationID || c.TurnIdx != "3" {
		t.Errorf("a caller's own slot got a new ID, or counts its turns anew: %+v", c)
	}
	if n := f.ActiveSessions(t.Context(), 7, ttl); n != 2 {
		t.Errorf("active sessions = %d, want 2", n)
	}
	if n, err := f.TotalActiveSessions(t.Context(), ttl); err != nil || n != 2 {
		t.Errorf("total = %d, %v", n, err)
	}
}

func TestSlotsSlideExpireAndSurviveARestart(t *testing.T) {
	f := newFixture(t)
	first := f.resolve(alice, "s", 4)
	f.reopen() // before the clock moves: Valkey counts in real time
	if again := f.resolve(alice, "s", 4); first.TurnIdx != "1" || again.TurnIdx != "2" || again.SessionID != first.SessionID {
		t.Fatal("a restart looks like a new client")
	}
	for range 3 {
		f.now = f.now.Add(ttl * 3 / 4)
		if f.resolve(alice, "s", 4).SessionID != first.SessionID {
			t.Fatal("a conversation in use expired")
		}
	}
	f.now = f.now.Add(ttl)
	if later := f.resolve(alice, "s", 4); later.ConversationID == first.ConversationID || later.TurnIdx != "1" {
		t.Error("an expired ID was used again")
	}
}

func TestNoTurnOnlyNamesTheConversation(t *testing.T) {
	f := newFixture(t)
	media := func(r *Request) { r.NoTurn = true }
	first := f.resolve(alice, "s", 2, media)
	if first.TurnIdx != "1" {
		t.Errorf("before the first turn: %+v", first)
	}
	for want := 1; want <= 2; want++ {
		if got := f.resolve(alice, "s", 2); got.SessionID != first.SessionID || got.TurnIdx != strconv.Itoa(want) {
			t.Errorf("turn %d = %+v", want, got)
		}
		f.resolve(alice, "s", 2, media)
	}
}

func TestSlotsWithoutATurnCountStillLoad(t *testing.T) {
	f := newFixture(t)
	first := f.resolve(alice, "s", 2)
	old, _ := json.Marshal(map[string]any{"session": map[string]any{"id": "x", "used_ms": 1}, "conversations": []slot{{
		ID: first.ConversationID, Owner: ownerOf(alice), Seed: hubcore.ShortSHA256Hex(ownerOf(alice)+"\x00s", 16), UsedMs: f.now.UnixMilli()}}})
	if err := f.kv.Set(t.Context(), namespace, poolKey(7), old, ttl); err != nil {
		t.Fatal(err)
	}
	if got := f.resolve(alice, "s", 2); got != first {
		t.Errorf("an entry of before gives %+v, want %+v", got, first)
	}
}

func TestIDsOfEarlierVersionsAreDropped(t *testing.T) {
	const v4 = "0a4e7d0c-3f0f-4a53-9d5e-0d1b6a4b9c11"
	f := newFixture(t)
	seed := hubcore.ShortSHA256Hex(ownerOf(alice)+"\x00s", 16)
	old, _ := json.Marshal(pool{Conversations: []slot{{ID: v4, Owner: ownerOf(alice), Seed: seed, UsedMs: f.now.UnixMilli(), Turns: 5}}})
	if err := f.kv.Set(t.Context(), namespace, poolKey(7), old, ttl); err != nil {
		t.Fatal(err)
	}
	f.RememberResponse(t.Context(), 7, alice, "resp_old", v4, ttl)
	f.reopen()
	if n := f.ActiveSessions(t.Context(), 7, ttl); n != 0 {
		t.Errorf("active sessions = %d", n)
	}
	id, l := f.LookupResponse(t.Context(), 7, alice, "resp_old")
	if id != "" || l != LineageUnknown {
		t.Errorf("the owner sees %q, %v", id, l)
	}
	if _, l := f.LookupResponse(t.Context(), 7, bob, "resp_old"); l != LineageForeign {
		t.Errorf("another caller may continue an old response: %v", l)
	}
	got := f.resolve(alice, "s", 2, func(r *Request) { r.ConversationID = id }) // checks that it is a v7
	if got.TurnIdx != "1" || f.ActiveSessions(t.Context(), 7, ttl) != 1 {
		t.Errorf("the new slot = %+v", got)
	}
}

func TestNoPool(t *testing.T) {
	f := newFixture(t)
	seen := map[string]bool{}
	for i := range 32 {
		seen[f.resolve(alice, strconv.Itoa(i), 0).ConversationID] = true
	}
	if len(seen) != 32 {
		t.Errorf("32 conversations have %d IDs", len(seen))
	}
	x, y := f.resolve(alice, "x", 0), f.resolve(alice, "y", 0)
	if x.ConversationID == y.ConversationID || f.resolve(alice, "x", 0).ConversationID != x.ConversationID || f.resolve(bob, "x", 0).ConversationID == x.ConversationID {
		t.Error("without a pool every conversation of every caller needs its own stable ID")
	}
}

func TestNoPoolLineage(t *testing.T) {
	f := newFixture(t)
	first := f.resolve(alice, "s", 0)
	f.RememberResponse(t.Context(), 7, alice, "resp_1", first.ConversationID, ttl)
	if f.resolve(alice, "new seed", 0).ConversationID == first.ConversationID {
		t.Fatal("two seeds share a conversation")
	}
	id, l := f.LookupResponse(t.Context(), 7, alice, "resp_1")
	if l != LineageOwn || id != first.ConversationID {
		t.Fatalf("alice sees %q, %v", id, l)
	}
	for range 2 {
		if back := f.resolve(alice, "new seed", 0, func(r *Request) { r.ConversationID = id }); back != first {
			t.Errorf("a follow-up left its conversation: %+v, want %+v", back, first)
		}
	}
	if id, l := f.LookupResponse(t.Context(), 7, bob, "resp_1"); id != "" || l != LineageForeign {
		t.Errorf("bob sees %q, %v", id, l)
	}
}

func TestDerivedUUIDHasAStableRecentTime(t *testing.T) {
	first := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := range 256 {
		id := derivedUUID(7, strconv.Itoa(i))
		raw, version, ok := hubcore.ParseUUIDBytes(id)
		if !ok || version != 7 || raw[8]>>6 != 0b10 || id != derivedUUID(7, strconv.Itoa(i)) {
			t.Fatalf("%s is no stable RFC 9562 UUID v7", id)
		}
		at := time.UnixMilli(int64(binary.BigEndian.Uint64(append([]byte{0, 0}, raw[:6]...))))
		if at.Before(first) || at.After(first.Add(13*24*time.Hour)) {
			t.Errorf("%s is from %v", id, at)
		}
	}
}

func TestLineage(t *testing.T) {
	f := newFixture(t)
	a := f.resolve(alice, "s", 1)
	f.RememberResponse(t.Context(), 7, alice, "resp_1", a.ConversationID, ttl)
	if id, l := f.LookupResponse(t.Context(), 7, bob, "resp_1"); id != "" || l != LineageForeign {
		t.Errorf("bob sees %q, %v", id, l)
	}
	if _, l := f.LookupResponse(t.Context(), 8, alice, "resp_1"); l != LineageUnknown {
		t.Error("another account knows the response")
	}
	f.resolve(bob, "s", 1) // displaces alice
	id, l := f.LookupResponse(t.Context(), 7, alice, "resp_1")
	if l != LineageOwn || id != a.ConversationID {
		t.Fatalf("alice sees %q, %v", id, l)
	}
	if back := f.resolve(alice, "new seed", 1, func(r *Request) { r.ConversationID = id }); back.ConversationID != id {
		t.Error("a follow-up left its conversation")
	}
}

func TestPurgeForgetsOneAccount(t *testing.T) {
	f := newFixture(t)
	a := f.resolve(alice, "s", 4)
	other := f.resolve(alice, "s", 4, func(r *Request) { r.AccountID = 70 })
	f.RememberResponse(t.Context(), 7, alice, "resp_1", a.ConversationID, ttl)
	for i := range 3 * deleteParallel {
		f.RememberResponse(t.Context(), 7, alice, "resp_many_"+strconv.Itoa(i), a.ConversationID, ttl)
	}
	f.Purge(t.Context(), 7)
	for _, key := range f.mr.DB(1).Keys() {
		if strings.Contains(key, ":7:") || strings.HasSuffix(key, ":7") {
			t.Errorf("%s survived in Valkey", key)
		}
	}
	f.reopen()
	if _, l := f.LookupResponse(t.Context(), 7, alice, "resp_1"); l != LineageUnknown {
		t.Error("responses survived")
	}
	if now := f.resolve(alice, "s", 4); now.ConversationID == a.ConversationID {
		t.Error("IDs survived")
	}
	if f.resolve(alice, "s", 4, func(r *Request) { r.AccountID = 70 }).SessionID != other.SessionID {
		t.Error("another account lost its conversation")
	}
}

// stuckValkey never finishes a deletion before release is closed, whatever the context says.
type stuckValkey struct {
	persistence
	release chan struct{}
}

func (stuckValkey) EngineKVLoadNamespace(context.Context, string) (map[string]valkey.EngineKVEntry, error) {
	return map[string]valkey.EngineKVEntry{}, nil
}

func (stuckValkey) EngineKVSet(context.Context, string, string, []byte, time.Duration) error {
	return nil
}

func (v stuckValkey) EngineKVDelete(context.Context, string, string) error {
	<-v.release
	return nil
}

func TestPurgeDoesNotWaitLongForValkey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := stuckValkey{release: make(chan struct{})}
		defer close(db.release)
		s, err := Open(t.Context(), db, testSealer{}, nil, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		conv := newConversationID()
		s.RememberResponse(t.Context(), 7, alice, "resp_1", conv, ttl)
		s.RememberResponse(t.Context(), 8, alice, "resp_1", conv, ttl)
		begin, purged := time.Now(), make(chan time.Time, 1)
		go func() {
			s.Purge(t.Context(), 7)
			purged <- time.Now()
		}()
		synctest.Wait()
		if _, l := s.LookupResponse(t.Context(), 7, alice, "resp_1"); l != LineageUnknown {
			t.Error("the account is still in memory while Valkey hangs")
		}
		if _, l := s.LookupResponse(t.Context(), 8, alice, "resp_1"); l != LineageOwn {
			t.Error("another account lost its response")
		}
		if took := (<-purged).Sub(begin); took != purgeTimeout {
			t.Errorf("the purge took %v", took)
		}
	})
}

func TestValkeyHoldsOnlySealedState(t *testing.T) {
	f := newFixture(t)
	a := f.resolve(alice, "s", 4)
	f.RememberResponse(t.Context(), 7, alice, "resp_1", a.ConversationID, ttl)
	db := f.mr.DB(1)
	var poolAt, responseAt string
	for _, key := range db.Keys() {
		if value := mustGet(t, db, key); strings.Contains(value, a.ConversationID) {
			t.Errorf("%s is readable: %s", key, value)
		}
		if strings.HasSuffix(key, poolKey(7)) {
			poolAt = key
		} else {
			responseAt = key
		}
	}
	f.reopen()
	if id, l := f.LookupResponse(t.Context(), 7, alice, "resp_1"); id != a.ConversationID || l != LineageOwn {
		t.Errorf("after a restart: %q, %v", id, l)
	}

	// Damaged, plain and swapped values are skipped; the rest still loads.
	sealed := mustGet(t, db, responseAt)
	for _, bad := range []string{`{"owner":"x","conv":"y"}`, sealed[:len(sealed)-3], "", mustGet(t, db, poolAt)} {
		if err := db.Set(responseAt, bad); err != nil {
			t.Fatal(err)
		}
		f.reopen()
		if id, l := f.LookupResponse(t.Context(), 7, alice, "resp_1"); l != LineageUnknown {
			t.Errorf("%q was read as %q", bad, id)
		}
		if f.resolve(alice, "s", 4).SessionID != a.SessionID {
			t.Error("a damaged entry took the others with it")
		}
	}
}

func mustGet(t *testing.T, db *miniredis.RedisDB, key string) string {
	t.Helper()
	v, err := db.Get(key)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
