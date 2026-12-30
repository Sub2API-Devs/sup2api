package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb/pgdbtool"
	"github.com/Sub2API-Devs/sup2api/next/sdk/testpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge/bridgetest"
	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const testProxy = "http://proxyuser:proxy-secret@proxy.example.com:8080"

// canned is an answer of the bridge: of xAI, or a transport error.
type canned struct {
	status int
	body   string
	header http.Header
	err    string
}

// env is an engine whose bridge answers by itself: no call leaves the test, and all of them are known.
type env struct {
	*Engine
	st *store.Store

	mu      sync.Mutex
	answers map[string]canned // by path with query, or by path
	calls   []bridgetest.Call
}

func (e *env) serve(w http.ResponseWriter, _ *http.Request, call bridgetest.Call) bool {
	u, _ := url.Parse(call.URL)
	e.mu.Lock()
	e.calls = append(e.calls, call)
	a, ok := e.answers[u.RequestURI()]
	if !ok {
		a, ok = e.answers[u.Path]
	}
	e.mu.Unlock()
	switch {
	case !ok:
		a = canned{status: http.StatusNotFound, body: `{}`}
	case a.err != "":
		bridgetest.WriteError(w, http.StatusBadGateway, a.err)
		return true
	}
	bridgetest.SetResponseMeta(w, a.status, "HTTP/2.0", a.header)
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, a.body)
	return true
}

func (e *env) on(path string, a canned) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.answers[path] = a
}

// taken returns the calls since the last time and forgets them.
func (e *env) taken() []bridgetest.Call {
	e.mu.Lock()
	defer e.mu.Unlock()
	calls := e.calls
	e.calls = nil
	return calls
}

func paths(calls []bridgetest.Call) string {
	var out []string
	for _, c := range calls {
		u, _ := url.Parse(c.URL)
		out = append(out, u.RequestURI())
	}
	return strings.Join(out, " ")
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	schema := "gkhub_engine_" + hex.EncodeToString(suffix[:])
	cipher, err := crypto.NewCipher("synthetic-engine-master-key-0123456789ab")
	must(t, err)
	vk, err := valkey.Open(valkey.OptionsFor(identity.GrokIdentity, &config.Config{RedisURL: "redis://" + miniredis.RunT(t).Addr(), RedisDB: 1}))
	must(t, err)
	t.Cleanup(func() { _ = vk.Close() })
	st, err := store.Open(store.Options{DatabaseURL: testpg.URL(t), Schema: schema, MaxConns: 4, Cipher: cipher})
	must(t, err)
	t.Cleanup(func() {
		_ = pgdbtool.DropSchema(context.Background(), st.DB(), schema)
		_ = st.Close()
	})
	must(t, st.Migrate(ctx))
	e := &env{st: st, answers: map[string]canned{}}
	e.Engine, err = New(ctx, Config{
		Endpoints: grok.OfficialEndpoints(), Store: st, Valkey: vk, SSOPollGap: time.Millisecond,
		Bridge: bridgetest.NewClient(t, bridgetest.Options{HTTP: e.serve}),
	})
	must(t, err)
	t.Cleanup(func() { _ = e.Shutdown(context.Background()) })
	return e
}

// account saves a login that expires after ttl.
func (e *env) account(t *testing.T, proxyURL string, ttl time.Duration) *store.AccountRuntime {
	t.Helper()
	res, err := e.st.UpsertAccount(t.Context(), store.UpsertInput{
		Email: "one@example.com", Profile: store.Profile{UserID: "user-1"}, ProxyURL: proxyURL,
		Tokens: store.Tokens{AccessToken: "at-secret-1", RefreshToken: "rt-secret-1", ExpiresAt: time.Now().Add(ttl).Unix()},
	})
	must(t, err)
	return e.load(t, res.Account.ID)
}

func (e *env) load(t *testing.T, id int64) *store.AccountRuntime {
	t.Helper()
	acc, err := e.LoadAccount(t.Context(), id)
	must(t, err)
	return acc
}

func (e *env) set(t *testing.T, patch string) {
	t.Helper()
	must(t, e.UpdateSettings(t.Context(), []byte(patch)))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
