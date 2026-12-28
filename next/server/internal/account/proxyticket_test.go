package account

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// A proxy ticket carries the account form's proxy choice to an
// authorization flow (CONTRACTS §117): checked when issued exactly as
// models/fetch checks it, then each fetch with it goes through that proxy -
// or directly - as long as the user of the route call is the one it was
// issued to and may still use the proxy. A pasted proxy URL is only used:
// it creates no proxy row and is never written to a log or an audit row.
func TestProxyTicket(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	az := fakeAuthz{keys: map[int64][]string{}}
	e := setupWith(t, az)
	ctx := context.Background()
	admin := e.uid
	alice, carol, reader := e.addUser("alice@x.com"), e.addUser("carol@x.com"), e.addUser("reader@x.com")
	az.keys[admin], az.keys[alice], az.keys[reader] = adminKeys, supplierKeys, readerKeys
	// carol may create accounts but holds no proxy key at all.
	az.keys[carol] = []string{"account:create:own", "account:read:own", "account:update:own"}

	// The authorization server: where every fetch must end up.
	var issuer atomic.Int64
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		issuer.Add(1)
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"path":%q,"body":%q,"ua":%q}`, r.URL.Path, body, r.Header.Get("User-Agent"))
	}))
	t.Cleanup(auth.Close)
	savedHost, savedPort, savedHits := forwardProxy(t)
	pastedHost, pastedPort, pastedHits := forwardProxy(t)
	const password = "s3cret-proxy-pw"
	pasted := fmt.Sprintf("http://agent:%s@%s:%d", password, pastedHost, pastedPort)

	saved := e.createAs(admin, "saved", map[string]any{"proxy_url": fmt.Sprintf("http://%s:%d", savedHost, savedPort)})
	savedID := int64(saved["proxy_id"].(float64))
	proxies := func() (n int) {
		_ = e.db.SQL.QueryRowContext(ctx, `SELECT count(*) FROM proxies`).Scan(&n)
		return n
	}
	before := proxies()

	issue := func(uid int64, body map[string]any) (int, map[string]any, string) {
		t.Helper()
		code, out := e.doAs(uid, "POST", "/account-types/anthropic/apikey/proxy-ticket", body)
		ticket, _ := data(out)["ticket"].(string)
		return code, out, ticket
	}
	fetch := func(uid int64, plugin, ticket string) (*pluginv1.ExecutionHTTPResponse, error) {
		return e.svc.FetchWithProxyTicket(core.WithUserID(ctx, uid), plugin, &pluginv1.ExecutionHTTPRequest{
			Method: "POST", Url: auth.URL + "/oauth/token", Headers: map[string]string{"User-Agent": "ua/1"},
			Body: []byte("grant_type=x"), ProxyTicket: ticket})
	}
	// via fetches with ticket as uid and reports which proxies it went through.
	via := func(uid int64, ticket string) string {
		t.Helper()
		s0, p0, i0 := savedHits.Load(), pastedHits.Load(), issuer.Load()
		out, err := fetch(uid, "anthropic", ticket)
		if err != nil || out.GetStatus() != 200 || out.GetTransportError() != "" || issuer.Load() != i0+1 ||
			!strings.Contains(string(out.GetBody()), `"body":"grant_type=x","ua":"ua/1"`) {
			t.Fatalf("fetch: %v %v (issuer %d -> %d)", out, err, i0, issuer.Load())
		}
		return fmt.Sprintf("saved=%d pasted=%d", savedHits.Load()-s0, pastedHits.Load()-p0)
	}

	// The three choices of the form.
	code, out, byID := issue(admin, map[string]any{"proxy_id": savedID})
	if code != 200 || byID == "" {
		t.Fatalf("ticket for proxy %d: %d %v", savedID, code, out)
	}
	if got := via(admin, byID); got != "saved=1 pasted=0" {
		t.Fatalf("existing proxy: %s", got)
	}
	code, out, byURL := issue(admin, map[string]any{"proxy_url": "  " + pasted + " "})
	if code != 200 || strings.Contains(byURL, password) {
		t.Fatalf("ticket for a pasted proxy: %d %v", code, out)
	}
	if got := via(admin, byURL); got != "saved=0 pasted=1" {
		t.Fatalf("pasted proxy: %s", got)
	}
	code, out, direct := issue(admin, map[string]any{"proxy_id": nil})
	if code != 200 {
		t.Fatalf("ticket without a proxy: %d %v", code, out)
	}
	if got := via(admin, direct); got != "saved=0 pasted=0" {
		t.Fatalf("no proxy: %s", got)
	}
	// A supplier (own scopes) may use a pasted proxy too.
	if code, out, ticket := issue(alice, map[string]any{"proxy_url": pasted}); code != 200 || via(alice, ticket) != "saved=0 pasted=1" {
		t.Fatalf("supplier: %d %v", code, out)
	}

	// Issuing checks as models/fetch does.
	if code, out, _ := issue(carol, map[string]any{"proxy_url": pasted}); code != 403 || permission(out) != "proxy:manage:own" {
		t.Fatalf("pasted proxy without a proxy key: %d %v", code, out)
	}
	if code, out, _ := issue(carol, map[string]any{"proxy_id": savedID}); code != 400 || fmt.Sprint(fieldsOf(out)) != "[proxy_id:not_found]" {
		t.Fatalf("someone else's proxy: %d %v", code, out)
	}
	if code, out, _ := issue(admin, map[string]any{"proxy_id": savedID, "proxy_url": pasted}); code != 400 || fmt.Sprint(fieldsOf(out)) != "[proxy_url:conflict]" {
		t.Fatalf("both: %d %v", code, out)
	}
	if code, out, _ := issue(admin, map[string]any{"proxy_url": "socks5://agent:" + password + "@h"}); code != 400 ||
		fmt.Sprint(fieldsOf(out)) != "[proxy_url:invalid]" || strings.Contains(fmt.Sprint(out), password) {
		t.Fatalf("bad pasted proxy: %d %v", code, out)
	}
	if code, out, _ := issue(reader, map[string]any{}); code != 403 {
		t.Fatalf("a user who can neither create nor update accounts: %d %v", code, out)
	}
	if code, out := e.doAs(admin, "POST", "/account-types/ghost/apikey/proxy-ticket", map[string]any{}); code != 400 || fmt.Sprint(fieldsOf(out)) != "[type:unknown]" {
		t.Fatalf("unknown type: %d %v", code, out)
	}

	// Using it: only the user it was issued to, only its plugin, only intact.
	i0 := issuer.Load()
	for name, try := range map[string]func() (*pluginv1.ExecutionHTTPResponse, error){
		"another user":   func() (*pluginv1.ExecutionHTTPResponse, error) { return fetch(alice, "anthropic", byID) },
		"no user":        func() (*pluginv1.ExecutionHTTPResponse, error) { return fetch(0, "anthropic", byID) },
		"another plugin": func() (*pluginv1.ExecutionHTTPResponse, error) { return fetch(admin, "relay", byID) },
		"tampered": func() (*pluginv1.ExecutionHTTPResponse, error) {
			return fetch(admin, "anthropic", tamper(byID))
		},
		"made up":          func() (*pluginv1.ExecutionHTTPResponse, error) { return fetch(admin, "anthropic", "not-a-ticket") },
		"without a ticket": func() (*pluginv1.ExecutionHTTPResponse, error) { return fetch(admin, "anthropic", "") },
	} {
		if _, err := try(); !denied(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Every use checks the user's permissions of now: without proxy:manage
	// the pasted proxy is out of reach, without its account keys the saved
	// one too.
	az.keys[admin] = []string{"account:create", "proxy:read"}
	if _, err := fetch(admin, "anthropic", byURL); !denied(err) {
		t.Errorf("pasted proxy after proxy:manage was revoked: %v", err)
	}
	az.keys[admin] = []string{"proxy:read"}
	if _, err := fetch(admin, "anthropic", byID); !denied(err) {
		t.Errorf("after the account keys were revoked: %v", err)
	}
	if issuer.Load() != i0 {
		t.Fatalf("refused fetches reached the issuer: %d", issuer.Load()-i0)
	}

	// A proxy disabled after its ticket was issued refuses the fetch like a
	// revoked permission does: an error of the call, not a transport failure
	// of a request that was never sent.
	az.keys[admin] = adminKeys
	if _, err := e.db.SQL.ExecContext(ctx, `UPDATE proxies SET status = 'disabled', updated_at = clock_timestamp() WHERE id = $1`, savedID); err != nil {
		t.Fatal(err)
	}
	e.prx.Invalidate(savedID)
	if out, err := fetch(admin, "anthropic", byID); err == nil || core.AsError(err).Code != core.ErrUnavailable.Code || issuer.Load() != i0 {
		t.Fatalf("fetch through a disabled proxy: %v %v (issuer hits %d)", out, err, issuer.Load()-i0)
	}

	// The pasted proxy was only used.
	if proxies() != before {
		t.Fatalf("a pasted proxy was stored: %d -> %d proxies", before, proxies())
	}
	var audited int
	if err := e.db.SQL.QueryRowContext(ctx, `SELECT count(*) FROM audit_logs WHERE detail::text LIKE '%' || $1 || '%'`, password).Scan(&audited); err != nil || audited != 0 {
		t.Fatalf("audit rows with the proxy password: %d %v", audited, err)
	}
	if strings.Contains(logs.String(), password) {
		t.Fatalf("the proxy password reached the log:\n%s", logs.String())
	}
}

func TestProxyChoiceCheck(t *testing.T) {
	e := setup(t)
	ctx := core.WithUserID(context.Background(), e.uid)
	blank := "   "
	for name, c := range map[string]ProxyChoice{"none": {}, "blank url": {ProxyURL: &blank}} {
		got, err := e.svc.checkChoice(ctx, c, "account:create")
		if err != nil || got.proxied() || got.choice().ProxyURL != nil || got.choice().ProxyID != nil {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}

func TestFetchDirectPluginRoute(t *testing.T) {
	e := setup(t)
	var hits atomic.Int64
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/other", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("direct-ok"))
	}))
	defer hub.Close()

	// Defense-in-depth: FetchDirectPluginRoute requires an authenticated console user.
	for name, unauthCtx := range map[string]context.Context{
		"without user": context.Background(),
		"zero user":    core.WithUserID(context.Background(), 0),
	} {
		out, err := e.svc.FetchDirectPluginRoute(unauthCtx, "codex", &pluginv1.ExecutionHTTPRequest{
			Method: "GET",
			Url:    hub.URL + "/api/accounts",
		})
		if !denied(err) || out != nil || hits.Load() != 0 {
			t.Fatalf("%s: expected ErrPermissionDenied without hitting upstream, got out=%v err=%v hits=%d", name, out, err, hits.Load())
		}
	}

	ctx := core.WithUserID(context.Background(), 1)
	out, err := e.svc.FetchDirectPluginRoute(ctx, "codex", &pluginv1.ExecutionHTTPRequest{
		Method: "GET",
		Url:    hub.URL + "/api/accounts",
	})
	if err != nil || out.GetStatus() != 200 || string(out.GetBody()) != "direct-ok" {
		t.Fatalf("direct route fetch: out=%v err=%v", out, err)
	}

	redir, err := e.svc.FetchDirectPluginRoute(ctx, "codex", &pluginv1.ExecutionHTTPRequest{
		Method: "GET",
		Url:    hub.URL + "/redirect",
	})
	if err != nil || redir.GetStatus() != http.StatusFound {
		t.Fatalf("direct route fetch should not follow redirects: out=%v err=%v", redir, err)
	}

	// Defense-in-depth: direct callers of FetchDirectPluginRoute enforce PluginNetworkAccess.
	netBlocked := &blockedHosts{hosts: []string{"127.0.0.1"}}
	e.svc.d.NetworkAccess = netBlocked
	hitsBefore := hits.Load()
	netOut, err := e.svc.FetchDirectPluginRoute(ctx, "codex", &pluginv1.ExecutionHTTPRequest{
		Method: "GET",
		Url:    hub.URL + "/api/accounts",
	})
	if (err == nil && (netOut == nil || netOut.GetTransportError() == "")) || hits.Load() != hitsBefore {
		t.Fatalf("expected PluginNetworkAccess rejection on FetchDirectPluginRoute: out=%v err=%v hits=%d->%d", netOut, err, hitsBefore, hits.Load())
	}
	e.svc.d.NetworkAccess = nil

	// With private upstreams disallowed, the SSRF guard rejects loopback targets.
	e.svc.d.AllowPrivateUpstream = false
	blocked, err := e.svc.FetchDirectPluginRoute(ctx, "codex", &pluginv1.ExecutionHTTPRequest{
		Method: "GET",
		Url:    hub.URL + "/api/accounts",
	})
	if err == nil && (blocked == nil || blocked.GetTransportError() == "") {
		t.Fatalf("expected SSRF guard rejection when AllowPrivateUpstream=false: out=%v err=%v", blocked, err)
	}
}

func TestResolveProxyTicket(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	az := fakeAuthz{keys: map[int64][]string{}}
	e := setupWith(t, az)
	ctx := context.Background()
	admin := e.uid
	alice := e.addUser("alice@x.com")
	az.keys[admin], az.keys[alice] = adminKeys, supplierKeys

	savedHost, savedPort, _ := forwardProxy(t)
	pastedHost, pastedPort, _ := forwardProxy(t)
	const password = "res-ticket-secret-pw"
	pasted := fmt.Sprintf("socks5://agent:%s@%s:%d", password, pastedHost, pastedPort)

	saved := e.createAs(admin, "saved-res", map[string]any{"proxy_url": fmt.Sprintf("http://%s:%d", savedHost, savedPort)})
	savedID := int64(saved["proxy_id"].(float64))

	issue := func(uid int64, body map[string]any) string {
		t.Helper()
		code, out := e.doAs(uid, "POST", "/account-types/anthropic/apikey/proxy-ticket", body)
		if code != 200 {
			t.Fatalf("issue ticket: %d %v", code, out)
		}
		tk, _ := data(out)["ticket"].(string)
		return tk
	}
	byID := issue(admin, map[string]any{"proxy_id": savedID})
	byURL := issue(admin, map[string]any{"proxy_url": pasted})
	direct := issue(admin, map[string]any{"proxy_id": nil})

	resolve := func(uid int64, plugin, ticket string) (*pluginv1.AccountProxy, error) {
		c := ctx
		if uid > 0 {
			c = core.WithUserID(ctx, uid)
		}
		return e.svc.ResolveProxyTicket(c, plugin, ticket)
	}

	// Empty ticket requires authenticated user and returns nil without auditing.
	if _, err := resolve(0, "anthropic", ""); !denied(err) {
		t.Fatalf("empty ticket without user: %v", err)
	}
	if got, err := resolve(admin, "anthropic", ""); err != nil || got != nil {
		t.Fatalf("empty ticket with user: got=%v err=%v", got, err)
	}
	// Direct ticket returns nil without auditing.
	if got, err := resolve(admin, "anthropic", direct); err != nil || got != nil {
		t.Fatalf("direct ticket: got=%v err=%v", got, err)
	}
	if rows := e.auditRows(AuditPluginProxyTicketResolve); len(rows) != 0 {
		t.Fatalf("empty/direct tickets must not write proxy disclosure audit rows: %v", rows)
	}

	// Saved proxy_id ticket resolves and commits audit row.
	gotID, err := resolve(admin, "anthropic", byID)
	if err != nil || gotID.GetId() != savedID || gotID.GetHost() != savedHost || gotID.GetPort() != int32(savedPort) {
		t.Fatalf("saved proxy ticket: got=%v err=%v", gotID, err)
	}

	// Pasted proxy_url ticket resolves (id 0, password intact) and audits target "url" without leaking URL/password.
	gotURL, err := resolve(admin, "anthropic", byURL)
	if err != nil || gotURL.GetId() != 0 || gotURL.GetProtocol() != "socks5" || gotURL.GetHost() != pastedHost ||
		gotURL.GetPort() != int32(pastedPort) || gotURL.GetUsername() != "agent" || gotURL.GetPassword() != password {
		t.Fatalf("pasted proxy ticket: got=%v err=%v", gotURL, err)
	}

	rows := e.auditRows(AuditPluginProxyTicketResolve)
	if len(rows) != 2 {
		t.Fatalf("audit rows = %d, want 2", len(rows))
	}
	if rows[0]["target_type"] != "proxy" || rows[0]["target_id"] != itoa(savedID) ||
		rows[0]["detail"].(map[string]any)["via"] != "host.ResolveProxyTicket" ||
		rows[1]["target_type"] != "proxy" || rows[1]["target_id"] != "url" {
		t.Fatalf("unexpected audit rows: %v", rows)
	}

	// Ownership, plugin binding, tampering, and live permission revocation all fail closed without auditing.
	for name, fn := range map[string]func() error{
		"wrong user":   func() error { _, err := resolve(alice, "anthropic", byID); return err },
		"no user":      func() error { _, err := resolve(0, "anthropic", byID); return err },
		"wrong plugin": func() error { _, err := resolve(admin, "relay", byID); return err },
		"tampered":     func() error { _, err := resolve(admin, "anthropic", tamper(byID)); return err },
	} {
		if err := fn(); !denied(err) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	az.keys[admin] = []string{"account:create", "proxy:read"}
	if _, err := resolve(admin, "anthropic", byURL); !denied(err) {
		t.Fatalf("revoked proxy:manage must refuse pasted proxy_url: %v", err)
	}
	az.keys[admin] = adminKeys

	// Disabled proxy row fails closed with ErrUnavailable and no extra audit row.
	if _, err := e.db.SQL.ExecContext(ctx, `UPDATE proxies SET status = 'disabled', updated_at = clock_timestamp() WHERE id = $1`, savedID); err != nil {
		t.Fatal(err)
	}
	e.prx.Invalidate(savedID)
	if _, err := resolve(admin, "anthropic", byID); core.AsError(err).Code != core.ErrUnavailable.Code {
		t.Fatalf("disabled proxy must fail closed with unavailable, got %v", err)
	}
	if got := len(e.auditRows(AuditPluginProxyTicketResolve)); got != 2 {
		t.Fatalf("audit rows after refusals = %d, want 2", got)
	}

	var leaked int
	if err := e.db.SQL.QueryRowContext(ctx, `SELECT count(*) FROM audit_logs WHERE detail::text LIKE '%' || $1 || '%'`, password).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("audit leaked proxy password: %d %v", leaked, err)
	}
	if strings.Contains(logs.String(), password) {
		t.Fatalf("logs leaked proxy password:\n%s", logs.String())
	}

	// [S4-08] Tickets carry a 30-minute Exp and are rejected once expired.
	baseNow := time.Unix(1_800_000_000, 0)
	prevTicketNow := proxyTicketNow
	proxyTicketNow = func() time.Time { return baseNow }
	t.Cleanup(func() { proxyTicketNow = prevTicketNow })

	ttlTicket := issue(admin, map[string]any{"proxy_url": pasted})
	opened, err := e.svc.openTicket("anthropic", ttlTicket)
	if err != nil || opened.Exp != baseNow.Add(30*time.Minute).Unix() {
		t.Fatalf("expected Exp = now+30m, got tk=%+v err=%v", opened, err)
	}

	// Valid at 29m59s.
	proxyTicketNow = func() time.Time { return baseNow.Add(30*time.Minute - time.Second) }
	if got, err := resolve(admin, "anthropic", ttlTicket); err != nil || got.GetPassword() != password {
		t.Fatalf("ticket should still resolve at 29m59s: got=%v err=%v", got, err)
	}

	// Expired at 30m01s: both ResolveProxyTicket and FetchWithProxyTicket reject with ErrPermissionDenied.
	proxyTicketNow = func() time.Time { return baseNow.Add(30*time.Minute + time.Second) }
	auditBefore := len(e.auditRows(AuditPluginProxyTicketResolve))
	if got, err := resolve(admin, "anthropic", ttlTicket); !denied(err) || got != nil {
		t.Fatalf("expired ticket must fail ResolveProxyTicket with permission_denied, got=%v err=%v", got, err)
	}
	if len(e.auditRows(AuditPluginProxyTicketResolve)) != auditBefore {
		t.Fatal("expired ticket must not emit proxy disclosure audit row")
	}
	if out, err := e.svc.FetchWithProxyTicket(core.WithUserID(ctx, admin), "anthropic", &pluginv1.ExecutionHTTPRequest{
		Method: "GET", Url: "https://example.com", ProxyTicket: ttlTicket,
	}); !denied(err) || out != nil {
		t.Fatalf("expired ticket must fail FetchWithProxyTicket with permission_denied, out=%v err=%v", out, err)
	}
}

// denied reports a permission_denied error.
func denied(err error) bool {
	return err != nil && core.AsError(err).Code == core.ErrPermissionDenied.Code
}

// tamper changes one character in the middle of a ticket: every bit of it
// counts, unlike the last character's padding bits.
func tamper(ticket string) string {
	i, c := len(ticket)/2, byte('A')
	if ticket[i] == c {
		c = 'B'
	}
	return ticket[:i] + string(c) + ticket[i+1:]
}
