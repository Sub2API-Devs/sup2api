package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func (h *testHub) call(method, path, token, body string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func expect(t *testing.T, r *httptest.ResponseRecorder, status int, code string) gjson.Result {
	t.Helper()
	doc := gjson.ParseBytes(r.Body.Bytes())
	if r.Code != status || doc.Get("error.code").Str != code {
		t.Errorf("answer = %d %s, want %d %q", r.Code, r.Body, status, code)
	}
	return doc
}

func mountConsole(h *testHub, change func(*httpapi.Console)) *httpapi.API {
	var mu sync.Mutex
	settings := map[string]any{}
	console := httpapi.Console{
		Store: h.st, Valkey: h.vk, Auth: h.auth, GatewaySig: httpapi.NewGatewaySigVerifier(codexIdentity(), h.st), Async: httpapi.NewAsyncRunner(),
		Overview: func(context.Context) (any, error) { return gin.H{"total_accounts": 3}, nil },
		Settings: func() any { mu.Lock(); defer mu.Unlock(); return settings },
		UpdateSettings: func(_ context.Context, raw []byte) error {
			next := map[string]any{}
			if json.Unmarshal(raw, &next) != nil {
				return httpapi.InvalidSettings(errors.New("no object"))
			}
			mu.Lock()
			defer mu.Unlock()
			settings = next
			return nil
		},
		RespondError: func(c *gin.Context, err error) { httpapi.RespondError(c, 500, "internal_error", err.Error()) },
	}
	if change != nil {
		change(&console)
	}
	return httpapi.MountConsole(h.router, console)
}

func TestConsole(t *testing.T) {
	h := openHub(t)
	var deleted atomic.Int64
	mountConsole(h, func(c *httpapi.Console) { c.OnKeyDeleted = func(id int64) { deleted.Store(id) } })

	expect(t, h.call("POST", "/api/v1/admin/login", "", ""), 400, "invalid_json")
	expect(t, h.call("POST", "/api/v1/admin/login", "", `{"username":"admin","password":"wrong"}`), 401, "invalid_credentials")
	expect(t, h.call("POST", "/api/v1/admin/login", "", strings.Repeat(" ", httpapi.MaxControlBody+1)), 413, "payload_too_large")
	session := expect(t, h.call("POST", "/api/v1/admin/login", "", `{"username":"admin","password":"synthetic-pass"}`), 200, "").Get("data.token").Str

	if me := expect(t, h.call("GET", "/api/v1/admin/me", session, ""), 200, ""); me.Get("data.username").Str != "admin" || me.Get("data.id").Int() <= 0 {
		t.Errorf("me = %s", me)
	}
	if me := expect(t, h.call("GET", "/api/v1/admin/me", adminKey, ""), 200, ""); me.Get("data.username").Str != "api-key" || me.Get("data.id").Int() != 0 {
		t.Errorf("me with a management key = %s", me)
	}
	expect(t, h.call("GET", "/api/v1/admin/me", "", ""), 401, "unauthorized")
	expect(t, h.call("GET", "/api/v1/overview", session, ""), 200, "")

	expect(t, h.call("POST", "/api/v1/api-keys", session, `{"name":" "}`), 400, "missing_name")
	key := expect(t, h.call("POST", "/api/v1/api-keys", session, `{"name":"ci"}`), 201, "")
	raw, id := key.Get("data.api_key").Str, key.Get("data.id").Int()
	if n := expect(t, h.call("GET", "/api/v1/api-keys", raw, ""), 200, "").Get("data.items.#").Int(); n != 2 {
		t.Errorf("%d keys", n)
	}
	expect(t, h.call("DELETE", "/api/v1/api-keys/x", session, ""), 400, "invalid_id")
	expect(t, h.call("DELETE", fmt.Sprint("/api/v1/api-keys/", id), session, ""), 200, "")
	if deleted.Load() != id {
		t.Errorf("OnKeyDeleted got %d, want %d", deleted.Load(), id)
	}
	expect(t, h.call("DELETE", fmt.Sprint("/api/v1/api-keys/", id), session, ""), 404, "not_found")
	expect(t, h.call("GET", "/api/v1/overview", raw, ""), 401, "invalid_api_key")

	expect(t, h.call("PUT", "/api/v1/settings", session, `[`), 400, "invalid_settings")
	if got := expect(t, h.call("PUT", "/api/v1/settings", session, `{"a":1}`), 200, ""); got.Get("data.a").Int() != 1 {
		t.Errorf("settings = %s", got)
	}
	expect(t, h.call("POST", "/api/v1/admin/logout", adminKey, ""), 403, "forbidden")
	expect(t, h.call("POST", "/api/v1/admin/logout", session, ""), 200, "")
	expect(t, h.call("GET", "/api/v1/overview", session, ""), 401, "unauthorized")
}

func TestSettingsAreChangedOneAtATime(t *testing.T) {
	h := openHub(t)
	var running, overlaps atomic.Int32
	mountConsole(h, func(c *httpapi.Console) {
		c.UpdateSettings = func(context.Context, []byte) error {
			if running.Add(1) > 1 {
				overlaps.Add(1)
			}
			time.Sleep(5 * time.Millisecond)
			running.Add(-1)
			return nil
		}
	})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { expect(t, h.call("PUT", "/api/v1/settings", adminKey, `{}`), 200, "") })
	}
	wg.Wait()
	if n := overlaps.Load(); n != 0 {
		t.Errorf("%d changes ran next to another one", n)
	}
}

type rule struct {
	allowed bool
	err     error
}

func (r rule) Enforce(string, string, string) (bool, error) { return r.allowed, r.err }

func TestDataplaneAuth(t *testing.T) {
	h := openHub(t)
	access := &httpapi.DataplaneAuth{Identity: codexIdentity(), Auth: h.auth, Enforcer: rule{allowed: true}}
	target := func(p *authz.Principal, header string, r rule) *httptest.ResponseRecorder {
		d := *access
		d.Enforcer = r
		return ginCall(map[string]string{codexIdentity().HeaderAccountID(): header}, func(c *gin.Context) {
			if id, ok := d.Target(c, p, "responses"); ok {
				c.JSON(200, gin.H{"id": id})
			}
		})
	}
	account := &authz.Principal{Kind: authz.PrincipalAccountKey, APIKeyID: 5, AccountID: 7}
	manager := &authz.Principal{Kind: authz.PrincipalAdminKey, APIKeyID: 1}
	yes, no, broken := rule{allowed: true}, rule{}, rule{err: errors.New("no rules")}
	for _, tc := range []struct {
		name   string
		p      *authz.Principal
		header string
		rule   rule
		status int
		code   string
		typ    string
		id     int64
	}{
		{name: "account key", p: account, rule: yes, status: 200, id: 7},
		{name: "account key naming its account", p: account, header: " 7 ", rule: yes, status: 200, id: 7},
		{name: "account key naming another", p: account, header: "8", rule: yes, status: 403, code: "cross_account_denied", typ: "permission_error"},
		{name: "account key naming nonsense", p: account, header: "x", rule: yes, status: 403, code: "cross_account_denied", typ: "permission_error"},
		{name: "account key without permission", p: account, rule: no, status: 403, code: "account_key_required", typ: "permission_error"},
		{name: "manager", p: manager, header: "8", rule: yes, status: 200, id: 8},
		{name: "manager naming none", p: manager, rule: yes, status: 403, code: "account_key_required", typ: "permission_error"},
		{name: "manager naming nonsense", p: manager, header: "-1", rule: yes, status: 400, code: "invalid_account_id", typ: "invalid_request_error"},
		{name: "broken rules, account key", p: account, rule: broken, status: 503, code: "service_unavailable", typ: "server_error"},
		{name: "broken rules, manager", p: manager, rule: broken, status: 503, code: "service_unavailable", typ: "server_error"},
	} {
		doc := expect(t, target(tc.p, tc.header, tc.rule), tc.status, tc.code)
		if doc.Get("error.type").Str != tc.typ || doc.Get("id").Int() != tc.id {
			t.Errorf("%s: %s", tc.name, doc)
		}
	}
	for activeKey, status := range map[int64]int{5: 200, 6: 401, 0: 401} {
		r := ginCall(nil, func(c *gin.Context) { access.CheckActiveKey(c, account, activeKey) })
		if r.Code != status {
			t.Errorf("active key %d: %d %s", activeKey, r.Code, r.Body)
		}
	}

	h.router.GET("/v1/x", access.Middleware, func(c *gin.Context) { c.Status(204) })
	if r := h.call("GET", "/v1/x", adminKey, ""); r.Code != 204 {
		t.Errorf("valid key = %d %s", r.Code, r.Body)
	}
	if doc := expect(t, h.call("GET", "/v1/x", "", ""), 401, "unauthorized"); doc.Get("error.type").Str != "authentication_error" {
		t.Errorf("no key = %s", doc)
	}
	expect(t, h.call("GET", "/v1/x", accountKey, ""), 401, "invalid_api_key")
	user, err := h.st.AuthenticateUser(t.Context(), "admin", "synthetic-pass")
	if err != nil {
		t.Fatal(err)
	}
	session, err := h.vk.CreateSession(t.Context(), user.ID, user.Role, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// Neither a console session nor a key can be judged without the database.
	db, err := h.st.DB().DB()
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	busy, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	for _, token := range []string{session, accountKey} {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/x", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.router.ServeHTTP(rec, req)
		cancel()
		if doc := expect(t, rec, 503, "service_unavailable"); doc.Get("error.type").Str != "server_error" {
			t.Errorf("database down = %s", doc)
		}
	}
}

type view struct {
	ID  int64
	Key string
}

type views map[int64]view

func (v views) ListAccountSummariesByIDs(_ context.Context, ids []int64) ([]view, error) {
	var out []view
	for _, id := range ids {
		if found, ok := v[id]; ok {
			out = append(out, found)
		}
	}
	return out, nil
}

func (v views) ListAccountsByKeyHashes(_ context.Context, keys []string) (map[string]view, error) {
	out := map[string]view{}
	for _, key := range keys {
		for _, found := range v {
			if found.Key == key {
				out[key] = found
			}
		}
	}
	return out, nil
}

func TestSummaries(t *testing.T) {
	src := views{1: {1, "a"}, 2: {2, "b"}, 3: {3, "c"}, 4: {4, "d"}}
	load := func(req httpapi.SummariesRequest) (*httpapi.Summaries[view], error) {
		return httpapi.LoadSummaries(t.Context(), src, req, func(v view) int64 { return v.ID })
	}
	found, err := load(httpapi.SummariesRequest{AccountIDs: []int64{3, 9, 1, 3}, AccountAPIKeys: []string{"d", "zz"}, KeyHashes: []string{"b", "a"}})
	if err != nil {
		t.Fatal(err)
	}
	r := ginCall(nil, func(c *gin.Context) { httpapi.RespondSummaries(c, found, func(v view) int64 { return v.ID }) })
	want := `{"data":{"by_id":{"1":1,"2":2,"3":3,"4":4},"by_key":{"a":1,"b":2,"d":4},"items":[3,1,2,4]}}`
	if r.Body.String() != want {
		t.Errorf("summaries = %s\nwant %s", r.Body, want)
	}
	for name, req := range map[string]httpapi.SummariesRequest{
		"ids":  {AccountIDs: make([]int64, 1001)},
		"keys": {AccountAPIKeys: make([]string, 501), KeyHashes: make([]string, 500)},
	} {
		var hub *hubcore.HubError
		if _, err := load(req); !errors.As(err, &hub) || hub.HTTPStatus != 400 || hub.Code != "batch_too_large" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := load(httpapi.SummariesRequest{AccountIDs: make([]int64, 1000), KeyHashes: make([]string, 1000)}); err != nil {
		t.Errorf("1000 of each: %v", err)
	}
}

func TestPositiveQuery(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/?a=3&b=0&c=-2&d=x", nil)
	for name, want := range map[string]int{"a": 3, "b": 9, "c": 9, "d": 9, "e": 9} {
		if got := httpapi.PositiveQuery(c, name, 9); got != want {
			t.Errorf("%s = %d, want %d", name, got, want)
		}
	}
}

var _ httpapi.SummarySource[view] = views{}
