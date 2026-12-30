package account

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// The renewal after a 401 of the calls outside the gateway (CONTRACTS §175),
// and what a renewal and a manual save do to the account's quota (§44.1).

const (
	expiredKey = "sk-expired"
	goodKey    = "sk-good-key-123"
)

// keyIssuer is a token endpoint that renews credentials to key, or answers
// fail when it is set; hold, when set, runs before it answers.
type keyIssuer struct {
	*httptest.Server
	key   string
	fail  int
	hold  func()
	calls atomic.Int32
}

func newKeyIssuer(t *testing.T, key string) *keyIssuer {
	k := &keyIssuer{key: key}
	k.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		k.calls.Add(1)
		if k.hold != nil {
			k.hold()
		}
		if k.fail != 0 {
			w.WriteHeader(k.fail)
			return
		}
		fmt.Fprintf(w, `{"api_key":%q,"access_token":"at","expires_in":28800}`, k.key)
	}))
	t.Cleanup(k.Close)
	return k
}

// retryCase is one kind of upstream call on account id, whose stored key
// the upstream refuses.
type retryCase struct {
	e  *env
	id int64
	// sent counts the requests the upstream received.
	sent func() int
	// run makes the call and returns the error it reports, "" for none.
	run func() string
	// settled checks what the call recorded, once, from its last run.
	settled func(errText string)
}

// refreshable points the fake plugins at issuer and has every account type
// declare refresh.
func (e *env) refreshable(issuer *keyIssuer, plats ...*fakePlatform) {
	for _, p := range append(plats, e.plat) {
		p.refreshURL = issuer.URL
	}
	for i := range e.gen.types {
		e.gen.types[i].Type.Refresh = &manifest.AccountRefresh{}
	}
}

// keyedUpstream answers /quota and test requests with goodKey, 401 without.
func keyedUpstream(t *testing.T) (string, func() int) {
	var sent atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Header.Get("x-api-key") != goodKey:
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"code":"token_expired","message":"expired"}}`)
		case r.URL.Path == "/quota":
			fmt.Fprint(w, `{"5h":42}`)
		default:
			fmt.Fprint(w, testResponse)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() int { return int(sent.Load()) }
}

func probeCase(pluginKey, typ, model string) func(*testing.T, *keyIssuer) retryCase {
	return func(t *testing.T, issuer *keyIssuer) retryCase {
		pe := setupProbe(t)
		if issuer.key == goodKey {
			issuer.key = probeKey
		}
		pe.refreshable(issuer, pe.answer.fakePlatform)
		usage := &probeSettler{}
		pe.svc.d.Usage = usage
		id := pe.account(pluginKey, typ, expiredKey, "")
		return retryCase{e: pe.env, id: id,
			sent: func() int {
				pe.up.mu.Lock()
				defer pe.up.mu.Unlock()
				return len(pe.up.requests)
			},
			run: func() string {
				out, err := pe.probe(id, model, 0)
				require.NoError(t, err)
				require.Equal(t, out.GetOk(), out.GetErrorCode() == "")
				return out.GetErrorCode()
			},
			settled: func(errText string) {
				require.Len(t, usage.recs, 1)
				require.Equal(t, errText, usage.recs[0].ErrorType)
				require.Equal(t, errText == "", usage.recs[0].Success)
			}}
	}
}

func testCase(answering bool) func(*testing.T, *keyIssuer) retryCase {
	return func(t *testing.T, issuer *keyIssuer) retryCase {
		e := setup(t)
		url, sent := keyedUpstream(t)
		e.plat.testURL = url + "/v1/messages"
		if answering {
			e.answering()
		}
		e.refreshable(issuer)
		id := e.mkRawAccount("anthropic", "apikey", "test", expiredKey, false)
		return retryCase{e: e, id: id, sent: sent,
			run: func() string {
				code, out := e.do("POST", fmt.Sprintf("/accounts/%d/test", id), map[string]any{"model": "claude-x"})
				require.Equal(t, http.StatusOK, code, fmt.Sprint(out))
				errText, _ := data(out)["error_code"].(string)
				require.Equal(t, errText == "", data(out)["ok"])
				return errText
			},
			settled: func(errText string) {
				var ok bool
				var code string
				require.NoError(t, e.db.SQL.QueryRowContext(t.Context(), `SELECT last_test_ok,last_test_error_code FROM accounts WHERE id=$1`, id).Scan(&ok, &code))
				require.Equal(t, errText == "", ok)
				require.Equal(t, errText, code)
			}}
	}
}

func quotaCase(sweep bool) func(*testing.T, *keyIssuer) retryCase {
	return func(t *testing.T, issuer *keyIssuer) retryCase {
		e := setup(t)
		url, sent := keyedUpstream(t)
		e.plat.quotaURL = url + "/quota"
		e.withQuota(&manifest.AccountQuota{Query: true, AutoRefresh: sweep})
		e.refreshable(issuer)
		id := e.mkRawAccount("anthropic", "apikey", "quota", expiredKey, sweep)
		e.ensureQuotaRow(id, quotaPluginRevision(e.gen.types[0]), sweep)
		require.NoError(t, e.db.SaveAccountQuota(t.Context(), id, store.QuotaPassive, map[string]store.QuotaWindow{"7d": {Utilization: 7}}))
		run := func() {
			code, out := e.do("GET", fmt.Sprintf("/accounts/%d/quota?force=true", id), nil)
			require.Equal(t, http.StatusOK, code, fmt.Sprint(out))
		}
		if sweep {
			run = func() { require.NoError(t, e.svc.sweepQuotas(t.Context())) }
		}
		stored := func() *store.QuotaSnapshot {
			snap, err := e.db.AccountQuota(t.Context(), id)
			require.NoError(t, err)
			return snap
		}
		return retryCase{e: e, id: id, sent: sent,
			run: func() string { run(); return stored().Error },
			settled: func(errText string) {
				snap := stored()
				require.Equal(t, float64(7), snap.Windows["7d"].Utilization, "the windows seen before stay")
				if errText == "" {
					require.Equal(t, float64(42), snap.Windows["5h"].Utilization)
					require.Equal(t, "ready", snap.RefreshStatus)
					return
				}
				require.NotContains(t, snap.Windows, "5h")
				require.Equal(t, "error", snap.RefreshStatus)
			}}
	}
}

// Every upstream call outside the gateway renews credentials refused 401 and
// runs once more with the new ones; when they cannot be renewed, or are
// refused again, it reports the failure it reported before.
func TestRefusedCredentialsAreRenewedOnce(t *testing.T) {
	calls := []struct {
		name    string
		start   func(*testing.T, *keyIssuer) retryCase
		refused string
	}{
		{"probe", probeCase("openai", "apikey", "gpt-4o"), "invalid_api_key"},
		{"probe answered by the plugin", probeCase("bedrock", "aws", "claude-x"), "invalid_api_key"},
		{"test", testCase(false), "token_expired"},
		{"test answered by the plugin", testCase(true), "token_expired"},
		{"quota", quotaCase(false), "auth_rejected: token revoked"},
		{"quota sweep", quotaCase(true), "auth_rejected: token revoked"},
	}
	for _, call := range calls {
		for _, tc := range []struct {
			name           string
			key            string // what the credentials are renewed to
			fail           int    // the renewal's failure
			fixed          bool   // the type declares no refresh
			ok             bool
			sent, renewals int
		}{
			{name: "renewed", key: goodKey, ok: true, sent: 2, renewals: 1},
			{name: "refused again", key: "sk-refused-too", sent: 2, renewals: 1},
			{name: "renewal refused", fail: http.StatusBadRequest, sent: 1, renewals: 1},
			{name: "renewal failed", fail: http.StatusBadGateway, sent: 1, renewals: 1},
			{name: "no refresh declared", key: goodKey, fixed: true, sent: 1},
		} {
			t.Run(call.name+"/"+tc.name, func(t *testing.T) {
				issuer := newKeyIssuer(t, tc.key)
				issuer.fail = tc.fail
				c := call.start(t, issuer)
				if tc.fixed {
					for i := range c.e.gen.types {
						c.e.gen.types[i].Type.Refresh = nil
					}
				}
				want := call.refused
				if tc.ok {
					want = ""
				}
				require.Equal(t, want, c.run())
				require.Equal(t, tc.sent, c.sent())
				require.EqualValues(t, tc.renewals, issuer.calls.Load())
				c.settled(want)
			})
		}
	}
}

// Probes refused at the same time share one renewal.
func TestConcurrentProbesRenewOnce(t *testing.T) {
	const n = 5
	issuer := newKeyIssuer(t, goodKey)
	pe := setupProbe(t)
	issuer.key = probeKey
	pe.refreshable(issuer)
	id := pe.account("openai", "apikey", expiredKey, "")
	refused := func() int {
		pe.up.mu.Lock()
		defer pe.up.mu.Unlock()
		return len(pe.up.requests)
	}
	// The renewal is answered once every probe was refused.
	issuer.hold = func() {
		for deadline := time.Now().Add(10 * time.Second); refused() < n && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
	}
	answers := make([]*pluginv1.ProbeAccountModelResponse, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { answers[i], _ = pe.probe(id, "gpt-4o", 0) })
	}
	wg.Wait()
	for _, out := range answers {
		require.True(t, out.GetOk(), "%v", out)
	}
	require.EqualValues(t, 1, issuer.calls.Load())
	require.Equal(t, 2*n, refused())
}

// Both runs of a probe share its time limit: a renewal that outlasts it does
// not hold the probe, and is still saved.
func TestProbeRenewalWithinTheTimeLimit(t *testing.T) {
	issuer := newKeyIssuer(t, probeKey)
	release := make(chan struct{})
	issuer.hold = func() { <-release }
	pe := setupProbe(t)
	pe.refreshable(issuer)
	id := pe.account("openai", "apikey", expiredKey, "")
	start := time.Now()
	out, err := pe.svc.ProbeAccountModel(context.Background(), "modelcheck", &pluginv1.ProbeAccountModelRequest{
		AccountId: id, Model: "gpt-4o", Prompt: "count", TimeoutSeconds: 1})
	took := time.Since(start)
	close(release)
	require.NoError(t, err)
	require.False(t, out.GetOk())
	require.Equal(t, "probe_timeout", out.GetErrorCode())
	require.EqualValues(t, http.StatusUnauthorized, out.GetStatusCode())
	require.Less(t, took, 5*time.Second)
	waitUntil(t, "the renewal saved", func() bool { return pe.keyOf(id, "openai") == probeKey })
}

// keyOf is the api_key stored for account id of pluginKey.
func (e *env) keyOf(id int64, pluginKey string) string {
	e.t.Helper()
	a, err := e.svc.loadLive(context.Background(), id)
	require.NoError(e.t, err)
	plain, err := e.svc.decrypt(pluginKey, a.CredEnc)
	require.NoError(e.t, err)
	creds, err := decodeCreds(plain)
	require.NoError(e.t, err)
	key, _ := creds["api_key"].(string)
	return key
}

// A 401 the plugin gave without asking the upstream renews nothing.
func TestPluginsOwn401RenewsNothing(t *testing.T) {
	issuer := newKeyIssuer(t, goodKey)
	e := setup(t)
	e.answering().refuse = true
	e.refreshable(issuer)
	id := e.mkRawAccount("anthropic", "apikey", "local", expiredKey, true)
	_, out := e.do("POST", fmt.Sprintf("/accounts/%d/test", id), map[string]any{"model": "claude-x"})
	require.EqualValues(t, http.StatusUnauthorized, data(out)["status"], fmt.Sprint(out))
	require.Zero(t, issuer.calls.Load())
}

// quotaSeen gives account id a snapshot with one window and returns it.
func (e *env) quotaSeen(id int64) *store.QuotaSnapshot {
	e.t.Helper()
	require.NoError(e.t, e.db.SaveAccountQuota(e.t.Context(), id, store.QuotaPassive, map[string]store.QuotaWindow{"5h": {Utilization: 42}}))
	return e.quotaNow(id)
}

func (e *env) quotaNow(id int64) *store.QuotaSnapshot {
	e.t.Helper()
	snap, err := e.db.AccountQuota(e.t.Context(), id)
	require.NoError(e.t, err)
	return snap
}

// A renewal is of the same account: its quota stays, the samples not written
// yet too, under a new generation.
func TestRenewalKeepsQuota(t *testing.T) {
	e, _, id := recoveryFixture(t)
	e.quotaSeen(id)
	e.svc.quota.observe(id, map[string]store.QuotaWindow{"7d": {Utilization: 1}}, time.Now())
	waitUntil(t, "the first sample written", func() bool { return e.quotaNow(id).Windows["7d"].Utilization == 1 })
	before := e.quotaNow(id)
	e.svc.quota.observe(id, map[string]store.QuotaWindow{"7d": {Utilization: 2}}, time.Now())

	code, out := e.do("POST", fmt.Sprintf("/accounts/%d/refresh-credentials", id), nil)
	require.Equal(t, http.StatusOK, code, fmt.Sprint(out))
	require.Equal(t, true, data(out)["refreshed"])
	after := e.quotaNow(id)
	require.Greater(t, after.Generation, before.Generation)
	require.Equal(t, before.Windows, after.Windows)
	require.Equal(t, before.UpdatedAt, after.UpdatedAt)
	require.Equal(t, "ready", after.RefreshStatus)

	e.svc.quota.flush(t.Context(), true)
	require.Equal(t, float64(2), e.quotaNow(id).Windows["7d"].Utilization, "the sample waiting to be written")
}

// The console sends proxy_id with every save. The event names it only when the
// account's proxy is another one afterwards: on that word a hub plugin drops
// the proxy its hub keeps for the account.
func TestAccountUpdateNamesOnlyAMovedProxy(t *testing.T) {
	e := setup(t)
	var proxies [2]int64
	for i := range proxies {
		require.NoError(t, e.db.SQL.QueryRowContext(t.Context(),
			`INSERT INTO proxies(name,protocol,host,port) VALUES($1,'http','127.0.0.1',$2) RETURNING id`, fmt.Sprintf("p%d", i), 9001+i).Scan(&proxies[i]))
	}
	id := e.mkAccountCreds("hubbed", map[string]any{"api_key": goodKey})
	for _, tc := range []struct {
		name   string
		body   map[string]any
		fields string
	}{
		{"none stays none", map[string]any{"name": "renamed", "proxy_id": nil}, `["name"]`},
		{"assigned", map[string]any{"name": "renamed", "proxy_id": proxies[0]}, `["name", "proxy_id"]`},
		{"same again", map[string]any{"name": "renamed", "proxy_id": proxies[0]}, `["name"]`},
		{"same address pasted", map[string]any{"proxy_url": "http://127.0.0.1:9001"}, `["proxy_url"]`},
		{"another address pasted", map[string]any{"proxy_url": "http://127.0.0.1:9002"}, `["proxy_id", "proxy_url"]`},
		{"not sent", map[string]any{"name": "again"}, `["name"]`},
		{"removed", map[string]any{"name": "again", "proxy_id": nil}, `["name", "proxy_id"]`},
	} {
		code, out := e.do("PATCH", fmt.Sprintf("/accounts/%d", id), tc.body)
		require.Equal(t, http.StatusOK, code, "%s: %v", tc.name, out)
		require.JSONEq(t, tc.fields, e.updateEvent(id), tc.name)
	}
}

// updateEvent is the changed_fields of the account's last account.updated
// event; the last audit entry of the update names the same.
func (e *env) updateEvent(id int64) string {
	e.t.Helper()
	var event, audited string
	require.NoError(e.t, e.db.SQL.QueryRowContext(e.t.Context(),
		`SELECT payload->>'changed_fields' FROM events WHERE type='account.updated' AND payload->>'account_id'=$1::text ORDER BY id DESC LIMIT 1`, itoa(id)).Scan(&event))
	require.NoError(e.t, e.db.SQL.QueryRowContext(e.t.Context(),
		`SELECT detail->>'fields' FROM audit_logs WHERE action='account.update' AND target_id=$1::text ORDER BY id DESC LIMIT 1`, itoa(id)).Scan(&audited))
	require.Equal(e.t, event, audited)
	return event
}

// Only a save of other credentials empties the quota and is announced as a
// change of them: the stored ones sent back masked change nothing, in
// whatever order their keys come, another address or proxy keeps the quota.
func TestAccountUpdateQuota(t *testing.T) {
	const base = "https://api.example.com"
	creds := func(key, url, nested string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"base_url":%q, "extra":%s, "api_key":%q}`, url, nested, key))
	}
	for _, tc := range []struct {
		name    string
		body    map[string]any
		fields  string
		changed bool // a new generation
		emptied bool
	}{
		{"renamed, same credentials", map[string]any{"name": "renamed", "credentials": creds(core.SecretMask, base, `{"b":1, "a":"x"}`)}, `["name"]`, false, false},
		{"settings", map[string]any{"credentials": creds(core.SecretMask, "https://other.example.com", `{"a":"x","b":1}`)}, `["settings"]`, true, false},
		{"proxy", map[string]any{"proxy_url": "http://127.0.0.1:8899"}, `["proxy_id", "proxy_url"]`, true, false},
		{"other key", map[string]any{"credentials": creds("sk-another-account", base, `{"a":"x","b":1}`)}, `["credentials"]`, true, true},
		{"other nested value", map[string]any{"credentials": creds(core.SecretMask, base, `{"a":"x","b":2}`)}, `["credentials"]`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			id := e.mkAccountCreds("edited", map[string]any{"api_key": goodKey, "extra": map[string]any{"a": "x", "b": 1}})
			_, err := e.db.SQL.ExecContext(t.Context(), `UPDATE accounts SET settings=$2 WHERE id=$1`, id, `{"base_url":"`+base+`"}`)
			require.NoError(t, err)
			e.ensureQuotaRow(id, quotaPluginRevision(e.gen.types[0]), false)
			before := e.quotaSeen(id)
			row, err := e.svc.loadLive(t.Context(), id)
			require.NoError(t, err)
			code, out := e.do("PATCH", fmt.Sprintf("/accounts/%d", id), tc.body)
			require.Equal(t, http.StatusOK, code, fmt.Sprint(out))
			require.JSONEq(t, tc.fields, e.updateEvent(id))
			saved, err := e.svc.loadLive(t.Context(), id)
			require.NoError(t, err)
			require.Equal(t, tc.emptied, string(row.CredEnc) != string(saved.CredEnc), "the ciphertext is written only for other credentials")
			after := e.quotaNow(id)
			require.Equal(t, tc.changed, after.Generation > before.Generation)
			if tc.emptied {
				require.Empty(t, after.Windows)
				require.Nil(t, after.UpdatedAt)
				require.Equal(t, "pending", after.RefreshStatus)
				return
			}
			require.Equal(t, before.Windows, after.Windows)
			require.Equal(t, before.UpdatedAt, after.UpdatedAt)
		})
	}
}
