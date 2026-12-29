package session

import (
	"context"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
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
	for _, id := range []string{ids.ConversationID, ids.SessionID} {
		if _, version, ok := hubcore.ParseUUIDBytes(id); !ok || version != 4 {
			f.t.Fatalf("%q is not a UUID v4", id)
		}
	}
	return ids
}

func TestSlotsBelongToTheirCaller(t *testing.T) {
	f := newFixture(t)
	a, b := f.resolve(alice, "s", 2), f.resolve(bob, "s", 2)
	if a.ConversationID == b.ConversationID {
		t.Fatal("two callers with one seed share a conversation")
	}
	if a.SessionID != b.SessionID {
		t.Error("one client has two sessions")
	}
	if f.resolve(alice, "s", 2) != a {
		t.Error("a conversation changed its ID")
	}
	// Both slots are taken; bob's is the older one.
	if c := f.resolve(alice, "other", 2); c.ConversationID == b.ConversationID {
		t.Fatal("alice took over bob's conversation ID")
	}
	// Now both slots are alice's: her own oldest ID is used again.
	if c := f.resolve(alice, "third", 2); c.ConversationID != a.ConversationID {
		t.Error("a caller's own slot got a new ID")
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
	if f.resolve(alice, "s", 4) != first {
		t.Fatal("a restart looks like a new client")
	}
	for range 3 {
		f.now = f.now.Add(ttl * 3 / 4)
		if f.resolve(alice, "s", 4) != first {
			t.Fatal("a conversation in use expired")
		}
	}
	f.now = f.now.Add(ttl)
	if later := f.resolve(alice, "s", 4); later.ConversationID == first.ConversationID || later.SessionID == first.SessionID {
		t.Error("an expired ID was used again")
	}
}

func TestProbesAndNoPool(t *testing.T) {
	f := newFixture(t)
	probe := func(r *Request) { r.Probe = true }
	a := f.resolve(alice, "", 1)
	if p := f.resolve(alice, "", 1, probe); p.ConversationID == a.ConversationID || p.SessionID == a.SessionID {
		t.Error("a probe uses a caller's IDs")
	}
	if f.resolve(alice, "", 1) != a {
		t.Error("a probe displaced a caller")
	}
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

func setCookie(values ...string) http.Header { return http.Header{"Set-Cookie": values} }

func TestCookies(t *testing.T) {
	f := newFixture(t)
	const proxy = "http://user:proxy-secret@10.9.8.7:3128"
	scope := CookieScope{AccountID: 7, ProxyURL: proxy, UserID: "user-1", Host: "api.x.ai"}
	record := func(values ...string) {
		if err := f.RecordCookies(t.Context(), scope, setCookie(values...)); err != nil {
			t.Fatal(err)
		}
	}
	record("a=1; Max-Age=60", "b=2", "huge=3; Max-Age=99999999999")
	f.reopen()
	if got := f.CookieHeader(t.Context(), scope); got != "a=1; b=2; huge=3" {
		t.Errorf("cookies = %q", got)
	}
	record("b=; Max-Age=0", "huge=x; Max-Age=-5")
	if got := f.CookieHeader(t.Context(), scope); got != "a=1" {
		t.Errorf("after deletion = %q", got)
	}
	for name, change := range map[string]func(*CookieScope){
		"account": func(s *CookieScope) { s.AccountID = 8 }, "proxy": func(s *CookieScope) { s.ProxyURL = "" },
		"user": func(s *CookieScope) { s.UserID = "user-2" }, "host": func(s *CookieScope) { s.Host = "auth.x.ai" },
	} {
		other := scope
		change(&other)
		if got := f.CookieHeader(t.Context(), other); got != "" {
			t.Errorf("another %s sends %q", name, got)
		}
	}
	if dump := f.mr.Dump() + strings.Join(f.mr.DB(1).Keys(), "\n"); strings.Contains(dump, "proxy-secret") || strings.Contains(dump, "10.9.8.7") {
		t.Error("the proxy is readable in Valkey")
	}
	f.now = f.now.Add(2 * time.Minute)
	if got := f.CookieHeader(t.Context(), scope); got != "" {
		t.Errorf("expired cookie sent: %q", got)
	}
}

func TestPurgeForgetsOneAccount(t *testing.T) {
	f := newFixture(t)
	a := f.resolve(alice, "s", 4)
	other := f.resolve(alice, "s", 4, func(r *Request) { r.AccountID = 70 })
	f.RememberResponse(t.Context(), 7, alice, "resp_1", a.ConversationID, ttl)
	scope := CookieScope{AccountID: 7, Host: "api.x.ai"}
	if err := f.RecordCookies(t.Context(), scope, setCookie("a=1")); err != nil {
		t.Fatal(err)
	}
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
	if _, l := f.LookupResponse(t.Context(), 7, alice, "resp_1"); l != LineageUnknown || f.CookieHeader(t.Context(), scope) != "" {
		t.Error("responses or cookies survived")
	}
	if now := f.resolve(alice, "s", 4); now.ConversationID == a.ConversationID || now.SessionID == a.SessionID {
		t.Error("IDs survived")
	}
	if f.resolve(alice, "s", 4, func(r *Request) { r.AccountID = 70 }) != other {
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
		s.RememberResponse(t.Context(), 7, alice, "resp_1", "conv", ttl)
		s.RememberResponse(t.Context(), 8, alice, "resp_1", "conv", ttl)
		scope := CookieScope{AccountID: 7, Host: "api.x.ai"}
		if err := s.RecordCookies(t.Context(), scope, setCookie("a=1")); err != nil {
			t.Fatal(err)
		}
		begin, purged := time.Now(), make(chan time.Time, 1)
		go func() {
			s.Purge(t.Context(), 7)
			purged <- time.Now()
		}()
		synctest.Wait()
		if _, l := s.LookupResponse(t.Context(), 7, alice, "resp_1"); l != LineageUnknown || s.CookieHeader(t.Context(), scope) != "" {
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
	scope := CookieScope{AccountID: 7, Host: "api.x.ai"}
	if err := f.RecordCookies(t.Context(), scope, setCookie("sso=PLAINCOOKIE")); err != nil {
		t.Fatal(err)
	}
	db := f.mr.DB(1)
	var poolAt, cookieAt string
	for _, key := range db.Keys() {
		value, err := db.Get(key)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(value, "PLAINCOOKIE") || strings.Contains(value, a.ConversationID) {
			t.Errorf("%s is readable: %s", key, value)
		}
		if strings.HasSuffix(key, poolKey(7)) {
			poolAt = key
		} else {
			cookieAt = key
		}
	}
	f.reopen()
	if got := f.CookieHeader(t.Context(), scope); got != "sso=PLAINCOOKIE" || f.resolve(alice, "s", 4) != a {
		t.Errorf("after a restart: cookies %q", got)
	}

	// Damaged, plain and swapped values are skipped; the rest still loads.
	sealed, _ := db.Get(cookieAt)
	for _, bad := range []string{`{"sso":{"v":"x","exp":99999999999999}}`, sealed[:len(sealed)-3], "", mustGet(t, db, poolAt)} {
		if err := db.Set(cookieAt, bad); err != nil {
			t.Fatal(err)
		}
		f.reopen()
		if got := f.CookieHeader(t.Context(), scope); got != "" {
			t.Errorf("%q was read as %q", bad, got)
		}
		if f.resolve(alice, "s", 4) != a {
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
