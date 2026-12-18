package site

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

type fakeTokens struct{}

func (fakeTokens) VerifySession(_ context.Context, tok string) (int64, string, error) {
	return testutil.SessionUser(tok, "u")
}

type fakeAuthz struct {
	admin int64
	perms map[int64][]string
}

func (a fakeAuthz) Can(ctx context.Context, uid int64, key string) (bool, error) {
	set, err := a.PermissionSet(ctx, uid)
	return set.Has(key), err
}
func (a fakeAuthz) PermissionSet(_ context.Context, uid int64) (core.PermissionSet, error) {
	set := core.PermissionSetOf(a.perms[uid]...)
	set.Superuser = uid == a.admin
	return set, nil
}
func (fakeAuthz) CanGrant(context.Context, int64, []string) error { return nil }

// memBus delivers every message to every subscriber, like the cluster bus
// between nodes, and records what was published.
type memBus struct {
	mu   sync.Mutex
	subs map[string][]func([]byte)
	msgs []string
}

func (b *memBus) Publish(_ context.Context, ch string, p []byte) error {
	b.mu.Lock()
	b.msgs = append(b.msgs, ch+" "+string(p))
	subs := append([]func([]byte){}, b.subs[ch]...)
	b.mu.Unlock()
	for _, h := range subs {
		h(p)
	}
	return nil
}

func (b *memBus) Subscribe(ch string, h func([]byte)) func() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.subs == nil {
		b.subs = map[string][]func([]byte){}
	}
	b.subs[ch] = append(b.subs[ch], h)
	return func() {}
}

func (b *memBus) published() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string{}, b.msgs...)
}

// node is one core: a service and its console API.
type node struct {
	svc *Service
	h   http.Handler
}

type env struct {
	t                   *testing.T
	db                  *store.DB
	bus                 *memBus
	a, b                node // two nodes over one database and bus
	admin, reader, user int64
}

func setup(t *testing.T) *env {
	gin.SetMode(gin.TestMode)
	db := testutil.DB(t)
	e := &env{t: t, db: db, bus: &memBus{}}
	e.admin = testutil.InsertUser(t, db, "admin@x.com")
	e.reader = testutil.InsertUser(t, db, "reader@x.com")
	e.user = testutil.InsertUser(t, db, "user@x.com")
	e.a, e.b = e.node(), e.node()
	return e
}

func (e *env) node() node {
	engine := gin.New()
	svc := New(e.db, e.bus)
	e.t.Cleanup(func() { svc.Close(context.Background()) })
	svc.RegisterRoutes(httpapi.NewRouter(engine, fakeTokens{}, fakeAuthz{admin: e.admin, perms: map[int64][]string{
		e.reader: {"settings:read"},
	}}))
	return node{svc: svc, h: engine}
}

// request sends a request as uid (0: nobody signed in).
func (n node) request(uid int64, req *http.Request) *httptest.ResponseRecorder {
	if uid > 0 {
		req.Header.Set("Authorization", fmt.Sprintf("Bearer u%d", uid))
	}
	w := httptest.NewRecorder()
	n.h.ServeHTTP(w, req)
	return w
}

func (n node) json(t *testing.T, uid int64, method, path string, body any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	w := n.request(uid, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (n node) upload(t *testing.T, uid int64, field string, data []byte) (int, map[string]any) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	// The client's name and type are not trusted: they claim a PNG.
	fw, err := mw.CreateFormFile(field, "logo.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(data)
	_ = mw.Close()
	req := httptest.NewRequest("PUT", "/api/v1/settings/site/logo", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w := n.request(uid, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func data(out map[string]any) map[string]any {
	d, _ := out["data"].(map[string]any)
	return d
}

func errCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func TestDefaults(t *testing.T) {
	e := setup(t)
	for _, path := range []string{"/site", "/settings/site"} {
		code, out := e.a.json(t, e.admin, "GET", path, nil)
		if code != 200 || fmt.Sprint(out["data"]) != "map[logo_url:<nil> name:]" {
			t.Fatalf("%s: %d %v", path, code, out)
		}
	}
	if code, _ := e.a.json(t, 0, "GET", "/site/logo", nil); code != 404 {
		t.Fatalf("logo without one: %d", code)
	}
}

func TestPermissions(t *testing.T) {
	e := setup(t)
	// Anyone reads the public routes.
	if code, _ := e.a.json(t, 0, "GET", "/site", nil); code != 200 {
		t.Fatalf("public GET /site: %d", code)
	}
	for _, tc := range []struct {
		uid          int64
		method, path string
		want         int
	}{
		{0, "GET", "/settings/site", 401},
		{0, "PUT", "/settings/site", 401},
		{0, "DELETE", "/settings/site/logo", 401},
		{e.user, "GET", "/settings/site", 403},
		{e.user, "PUT", "/settings/site", 403},
		{e.reader, "GET", "/settings/site", 200},
		{e.reader, "PUT", "/settings/site", 403},
		{e.reader, "DELETE", "/settings/site/logo", 403},
	} {
		if code, _ := e.a.json(t, tc.uid, tc.method, tc.path, map[string]string{"name": "x"}); code != tc.want {
			t.Errorf("user %d %s %s: %d, want %d", tc.uid, tc.method, tc.path, code, tc.want)
		}
	}
	if code, _ := e.a.upload(t, 0, "file", pngBytes(t)); code != 401 {
		t.Errorf("anonymous upload: %d", code)
	}
	if code, _ := e.a.upload(t, e.reader, "file", pngBytes(t)); code != 403 {
		t.Errorf("reader upload: %d", code)
	}
	if code, out := e.a.json(t, 0, "GET", "/site", nil); data(out)["name"] != "" || code != 200 {
		t.Fatalf("refused writes changed the site: %v", out)
	}
}

func TestName(t *testing.T) {
	e := setup(t)
	code, out := e.a.json(t, e.admin, "PUT", "/settings/site", map[string]string{"name": "  Acme API "})
	if code != 200 || data(out)["name"] != "Acme API" || data(out)["logo_url"] != nil {
		t.Fatalf("put: %d %v", code, out)
	}
	for _, n := range []node{e.a, e.b} {
		if _, out := n.json(t, 0, "GET", "/site", nil); data(out)["name"] != "Acme API" {
			t.Fatalf("after put: %v", out)
		}
	}
	for _, body := range []any{
		map[string]string{"name": strings.Repeat("x", 65)},
		map[string]string{"name": "a\x01b"},
		map[string]any{},
	} {
		code, out := e.a.json(t, e.admin, "PUT", "/settings/site", body)
		if code != 400 || errCode(out) != "invalid_argument" {
			t.Errorf("%v: %d %v", body, code, out)
		}
	}
	// "" restores the default.
	if code, out := e.a.json(t, e.admin, "PUT", "/settings/site", map[string]string{"name": " "}); code != 200 || data(out)["name"] != "" {
		t.Fatalf("restore: %d %v", code, out)
	}
	var n int64
	if err := e.db.Gorm.Table("audit_logs").Where("action = ? AND target_id = ? AND user_id = ?", "settings.site.update", "site", e.admin).Count(&n).Error; err != nil || n != 2 {
		t.Fatalf("audit rows: %d %v", n, err)
	}
}

func TestLogo(t *testing.T) {
	e := setup(t)
	img := pngBytes(t)
	code, out := e.a.upload(t, e.admin, "file", img)
	if code != 200 {
		t.Fatalf("upload: %d %v", code, out)
	}
	url, _ := data(out)["logo_url"].(string)
	etag := newLogo("image/png", img).ETag
	if url != "/api/v1/site/logo?v="+etag || len(etag) != 16 {
		t.Fatalf("logo_url %q", url)
	}
	// The name is kept by a logo upload, and the logo by a name change.
	if _, out := e.a.json(t, e.admin, "PUT", "/settings/site", map[string]string{"name": "Acme"}); data(out)["logo_url"] != url {
		t.Fatalf("name put dropped the logo: %v", out)
	}

	// Served by both nodes, with its headers.
	for _, n := range []node{e.a, e.b} {
		w := n.request(0, httptest.NewRequest("GET", url, nil))
		h := w.Header()
		switch {
		case w.Code != 200 || !bytes.Equal(w.Body.Bytes(), img):
			t.Fatalf("logo: %d", w.Code)
		case h.Get("Content-Type") != "image/png", h.Get("ETag") != `"`+etag+`"`,
			h.Get("Cache-Control") != "public, max-age=31536000, immutable",
			h.Get("X-Content-Type-Options") != "nosniff",
			h.Get("Content-Security-Policy") != "default-src 'none'; style-src 'unsafe-inline'; sandbox":
			t.Fatalf("logo headers: %v", h)
		}
	}
	req := httptest.NewRequest("GET", url, nil)
	req.Header.Set("If-None-Match", `"`+etag+`"`)
	if w := e.a.request(0, req); w.Code != 304 || w.Body.Len() != 0 || w.Header().Get("ETag") == "" {
		t.Fatalf("revalidation: %d %q", w.Code, w.Body.String())
	}
	if w := e.a.request(0, httptest.NewRequest("GET", "/api/v1/site/logo?v=old", nil)); w.Code != 200 || w.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("stale v: %d %v", w.Code, w.Header())
	}

	// An SVG is detected by its content, whatever the client claimed.
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 2 2"><rect width="2" height="2"/></svg>`)
	if code, out := e.a.upload(t, e.admin, "file", svg); code != 200 || data(out)["logo_url"] == url {
		t.Fatalf("svg upload: %d %v", code, out)
	}
	if w := e.b.request(0, httptest.NewRequest("GET", "/api/v1/site/logo", nil)); w.Header().Get("Content-Type") != "image/svg+xml" {
		t.Fatalf("svg type on the other node: %v", w.Header())
	}

	// Deleting restores the default.
	if code, out := e.a.json(t, e.admin, "DELETE", "/settings/site/logo", nil); code != 200 || data(out)["logo_url"] != nil || data(out)["name"] != "Acme" {
		t.Fatalf("delete: %d %v", code, out)
	}
	for _, n := range []node{e.a, e.b} {
		if w := n.request(0, httptest.NewRequest("GET", "/api/v1/site/logo", nil)); w.Code != 404 {
			t.Fatalf("logo after delete: %d", w.Code)
		}
	}
}

func TestLogoRefused(t *testing.T) {
	e := setup(t)
	big := append(pngBytes(t), make([]byte, MaxLogoBytes)...)
	for name, tc := range map[string]struct {
		field string
		data  []byte
		code  int
	}{
		"too large":  {"file", big, 413},
		"body over":  {"file", make([]byte, 2*MaxLogoBytes), 413},
		"just over":  {"file", append(pngBytes(t), make([]byte, MaxLogoBytes-len(pngBytes(t))+1)...), 413},
		"no file":    {"other", pngBytes(t), 400},
		"not image":  {"file", []byte("hello"), 400},
		"script svg": {"file", []byte(`<svg onload="alert(1)"/>`), 400},
	} {
		code, out := e.a.upload(t, e.admin, tc.field, tc.data)
		if code != tc.code {
			t.Errorf("%s: %d %v", name, code, out)
		}
		if e := out["error"].(map[string]any); e["message"] == "" {
			t.Errorf("%s: no reason: %v", name, out)
		}
	}
	// Exactly the limit passes the size check.
	exact := append(pngBytes(t), make([]byte, MaxLogoBytes-len(pngBytes(t)))...)
	if code, out := e.a.upload(t, e.admin, "file", exact); code != 200 {
		t.Fatalf("exactly 1 MB: %d %v", code, out)
	}
	if code, _ := e.a.json(t, 0, "GET", "/site", nil); code != 200 {
		t.Fatal(code)
	}
}

// A save drops the cache of its node at once and, through config:changed,
// the caches of the others; another key leaves them alone.
func TestCacheInvalidation(t *testing.T) {
	e := setup(t)
	for _, n := range []node{e.a, e.b} { // fill both caches
		if _, out := n.json(t, 0, "GET", "/site", nil); data(out)["name"] != "" {
			t.Fatal(out)
		}
	}
	if code, _ := e.a.json(t, e.admin, "PUT", "/settings/site", map[string]string{"name": "One"}); code != 200 {
		t.Fatal(code)
	}
	if got := e.bus.published(); len(got) != 1 || got[0] != `config:changed {"key":"settings.site"}` {
		t.Fatalf("published %v", got)
	}
	for _, n := range []node{e.a, e.b} {
		if _, out := n.json(t, 0, "GET", "/site", nil); data(out)["name"] != "One" {
			t.Fatalf("after save: %v", out)
		}
	}

	// Without a broadcast a node keeps its cached value; another key does
	// not drop it, the site's does.
	writeRow(t, e.db, `{"name":"Two"}`)
	_ = e.bus.Publish(context.Background(), core.ChannelConfigChanged, []byte(`{"key":"settings.gateway"}`))
	if _, out := e.b.json(t, 0, "GET", "/site", nil); data(out)["name"] != "One" {
		t.Fatalf("dropped by another key: %v", out)
	}
	_ = e.bus.Publish(context.Background(), core.ChannelConfigChanged, []byte(`{"key":"settings.site"}`))
	if _, out := e.b.json(t, 0, "GET", "/site", nil); data(out)["name"] != "Two" {
		t.Fatalf("not dropped by config:changed: %v", out)
	}
}

// writeRow replaces the row behind the services' backs, as another node's
// save would.
func writeRow(t *testing.T, db *store.DB, doc string) {
	t.Helper()
	if err := db.Tx(context.Background(), func(tx *gorm.DB) error {
		_, err := store.UpdateSettingJSONTx(context.Background(), tx, SettingsKey, nil, func(json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(doc), nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
