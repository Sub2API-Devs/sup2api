package httpapi_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/bridge/bridgetest"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb/pgdbtool"
	"github.com/Sub2API-Devs/sup2api/next/sdk/testpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const adminPassword = "synthetic-admin-password"

type recorded struct {
	Path   string // with the query
	Header http.Header
	Body   []byte
}

// upstream plays xAI. A test replaces the answer of a path with on.
type upstream struct {
	*httptest.Server
	mu       sync.Mutex
	handlers map[string]http.HandlerFunc
	requests []recorded
}

func newUpstream(t *testing.T) *upstream {
	u := &upstream{handlers: map[string]http.HandlerFunc{}}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		u.mu.Lock()
		u.requests = append(u.requests, recorded{Path: r.URL.RequestURI(), Header: r.Header.Clone(), Body: body})
		h := u.handlers[r.URL.Path]
		u.mu.Unlock()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
	t.Cleanup(u.Close)
	u.on("/v1/billing", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("format") == "credits" {
			answer(200, `{"config":{"currentPeriod":{"type":"PERIOD_TYPE_WEEKLY","start":"2026-01-01T00:00:00Z","end":"2099-01-08T00:00:00Z"},"creditUsagePercent":12.5,"prepaidBalance":{"val":300}}}`)(w, r)
			return
		}
		answer(200, `{"config":{"monthlyLimit":{"val":15000},"used":{"val":1200}}}`)(w, r)
	})
	u.on("/v1/responses", sse(`{"type":"response.created","response":{"id":"resp_1"}}`,
		`{"type":"response.output_text.delta","delta":"pong"}`,
		`{"type":"response.completed","response":{"id":"resp_1","model":"grok-4.6","usage":{"input_tokens":3,"output_tokens":2}}}`))
	return u
}

func (u *upstream) on(path string, h http.HandlerFunc) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.handlers[path] = h
}

// seen returns the requests to a path (without query) so far.
func (u *upstream) seen(path string) []recorded {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []recorded
	for _, r := range u.requests {
		if p, _, _ := strings.Cut(r.Path, "?"); p == path {
			out = append(out, r)
		}
	}
	return out
}

func (u *upstream) last(t *testing.T, path string) recorded {
	t.Helper()
	all := u.seen(path)
	if len(all) == 0 {
		t.Fatalf("no request to %s", path)
	}
	return all[len(all)-1]
}

func answer(status int, body string, header ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func sse(events ...string) http.HandlerFunc {
	return answer(200, "data: "+strings.Join(events, "\n\ndata: ")+"\n\n", "Content-Type", "text/event-stream")
}

type env struct {
	t    *testing.T
	xai  *upstream
	st   *store.Store
	eng  *engine.Engine
	mr   *miniredis.Miniredis
	http *httptest.Server
	// admin is a management key.
	admin string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	schema := "gkhub_http_" + hex.EncodeToString(suffix[:])
	cipher, err := crypto.NewCipher("synthetic-httpapi-master-key-0123456789")
	must(t, err)
	e := &env{t: t, xai: newUpstream(t), mr: miniredis.RunT(t)}
	vk, err := valkey.Open(valkey.OptionsFor(identity.GrokIdentity, &config.Config{RedisURL: "redis://" + e.mr.Addr(), RedisDB: 1}))
	must(t, err)
	t.Cleanup(func() { _ = vk.Close() })
	e.st, err = store.Open(store.Options{DatabaseURL: testpg.URL(t), Schema: schema, MaxConns: 6, Cipher: cipher, OnKeyInvalidated: vk.InvalidateAPIKeys})
	must(t, err)
	t.Cleanup(func() {
		_ = pgdbtool.DropSchema(context.Background(), e.st.DB(), schema)
		_ = e.st.Close()
	})
	must(t, e.st.Migrate(ctx))
	must(t, e.st.EnsureDefaultCasbinPolicies(ctx))
	must(t, e.st.EnsureBootstrapAdmin(ctx, "admin", adminPassword))
	enforcer, err := authz.NewEnforcer(ctx, e.st)
	must(t, err)
	e.eng, err = engine.New(ctx, engine.Config{
		Endpoints:         grok.Endpoints{Auth: e.xai.URL, Accounts: e.xai.URL + "/web", CLIBase: e.xai.URL + "/v1", AllowPrivate: true},
		Store:             e.st,
		Valkey:            vk,
		Bridge:            bridgetest.NewClient(t),
		AllowPrivateProxy: true,
		SSOPollGap:        time.Millisecond,
	})
	must(t, err)
	api, err := httpapi.NewServer(httpapi.Config{Store: e.st, Valkey: vk, Enforcer: enforcer, Engine: e.eng, AllowPrivateProxy: true})
	must(t, err)
	e.http = httptest.NewServer(api.Handler())
	t.Cleanup(func() {
		e.http.Close()
		_ = api.Shutdown(context.Background())
		_ = e.eng.Shutdown(context.Background())
	})
	_, e.admin, err = e.st.CreateAdminAPIKey(ctx, "gateway", "")
	must(t, err)
	return e
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type reply struct {
	Status int
	Header http.Header
	Body   []byte
	Err    error // of reading the body
}

func (r reply) get(path string) gjson.Result { return gjson.GetBytes(r.Body, path) }

// do sends a request and waits for the work it left behind. header is a list of names and values.
func (e *env) do(method, path, key, body string, header ...string) reply {
	e.t.Helper()
	req, err := http.NewRequest(method, e.http.URL+path, strings.NewReader(body))
	must(e.t, err)
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	must(e.t, err)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	must(e.t, e.eng.WaitIdle(context.Background())) // the first billing query of a new login
	return reply{Status: resp.StatusCode, Header: resp.Header, Body: raw, Err: err}
}

func (e *env) want(r reply, status int) reply {
	e.t.Helper()
	if r.Status != status {
		e.t.Fatalf("status = %d, want %d: %s", r.Status, status, r.Body)
	}
	return r
}

// wantError checks the standard error contract.
func (e *env) wantError(r reply, status int, code string) reply {
	e.t.Helper()
	e.want(r, status)
	if got := r.get("error.code").String(); got != code {
		e.t.Fatalf("error code = %q, want %q: %s", got, code, r.Body)
	}
	return r
}

type account struct {
	id  int64
	key string
}

func (e *env) importAccount(fields map[string]any) account {
	e.t.Helper()
	req := map[string]any{"access_token": "at-1", "refresh_token": "rt-1", "expires_at": time.Now().Add(6 * time.Hour).Unix(),
		"email": "owner@example.com", "user_id": "user-1"}
	for k, v := range fields {
		req[k] = v
	}
	raw, _ := json.Marshal(req)
	r := e.want(e.do("POST", "/api/v1/accounts/import", e.admin, string(raw)), 200)
	acc := account{id: r.get("data.account.id").Int(), key: r.get("data.account_api_key").String()}
	if acc.id == 0 || !strings.HasPrefix(acc.key, "gkh_ak_") {
		e.t.Fatalf("import = %s", r.Body)
	}
	return acc
}

// queryMonth asks for the monthly bill too, which gives an account its plan and amounts.
func (e *env) queryMonth(id int64) {
	e.t.Helper()
	acc, err := e.eng.LoadAccount(context.Background(), id)
	must(e.t, err)
	_, err = e.eng.QueryBillingWithMonthly(context.Background(), acc, true)
	must(e.t, err)
}

func (e *env) status(id int64) (status, lastError string) {
	e.t.Helper()
	v, err := e.st.GetAccountView(context.Background(), id)
	must(e.t, err)
	return v.Status, v.LastError
}

// caller returns the headers a gateway signs for one of its users.
func (e *env) caller(acc account, userID, keyID int64, probe bool) []string {
	id := identity.GrokIdentity
	flag := "0"
	if probe {
		flag = "1"
	}
	return []string{
		id.HeaderUserID(), strconv.FormatInt(userID, 10), id.HeaderAPIKeyID(), strconv.FormatInt(keyID, 10), id.HeaderIsProbe(), flag,
		id.HeaderGatewaySig(), hubhttp.ComputeGatewaySigV2(id.GatewaySigV2Tag, e.admin, acc.key, probe, userID, keyID),
	}
}

func jwt(claims map[string]any) string {
	raw, _ := json.Marshal(claims)
	return "e30." + base64.RawURLEncoding.EncodeToString(raw) + ".sig"
}

func form(t *testing.T, r recorded) url.Values {
	t.Helper()
	v, err := url.ParseQuery(string(r.Body))
	must(t, err)
	return v
}
