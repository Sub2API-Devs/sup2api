package codex

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

type fakeHubServer struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	calls    map[string]int
	bodies   map[string][]string
	headers  map[string]http.Header
	handlers map[string]func(w http.ResponseWriter, r *http.Request, body []byte)
}

func newFakeHubServer(t *testing.T) *fakeHubServer {
	f := &fakeHubServer{
		t:        t,
		calls:    map[string]int{},
		bodies:   map[string][]string{},
		headers:  map[string]http.Header{},
		handlers: map[string]func(http.ResponseWriter, *http.Request, []byte){},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls[r.URL.Path]++
		f.bodies[r.URL.Path] = append(f.bodies[r.URL.Path], string(body))
		f.headers[r.URL.Path] = r.Header.Clone()
		h := f.handlers[r.URL.Path]
		f.mu.Unlock()
		if h == nil {
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
			return
		}
		h(w, r, body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeHubServer) on(path string, h func(w http.ResponseWriter, r *http.Request, body []byte)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[path] = h
}

func (f *fakeHubServer) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[path]
}

func (f *fakeHubServer) lastBody(path string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.bodies[path]
	if len(b) == 0 {
		return ""
	}
	return b[len(b)-1]
}

func (f *fakeHubServer) lastHeader(path string) http.Header {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.headers[path]
}

func replyHub(statusCode int, body string) func(http.ResponseWriter, *http.Request, []byte) {
	return func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusCode)
		_, _ = io.WriteString(w, body)
	}
}

type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Fields []struct {
				Field   string `json:"field"`
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"fields"`
		} `json:"details"`
	} `json:"error"`
}

func decodeError(t *testing.T, r *pluginv1.HTTPResponse) errorBody {
	t.Helper()
	var e errorBody
	mustJSON(t, r.GetBody(), &e)
	return e
}

type reauthHost struct {
	pluginsdk.Host
	accounts map[int64]*pluginv1.Account
}

func (h *reauthHost) Account(_ context.Context, id int64) (*pluginv1.Account, error) {
	acc, ok := h.accounts[id]
	if !ok {
		return nil, status.Error(codes.NotFound, "not found")
	}
	return acc, nil
}

func TestDeviceFlowAndPollLockThroughCodexHub(t *testing.T) {
	hub := newFakeHubServer(t)
	p := newTestPlugin(hub.srv.URL)
	h := startPlugin(t, p)
	p.host = &reauthHost{
		Host: p.host,
		accounts: map[int64]*pluginv1.Account{
			7: {Id: 7, Platform: "openai", Type: TypeDevice, CredentialsJson: `{"account_api_key":"cxh_ak_prev_7"}`},
		},
	}

	hub.on(acctpkg.HubOAuthDeviceStartPath, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if r.Header.Get("Authorization") != "Bearer "+defaultHubAdminKey {
			http.Error(w, `{"error":{"code":"unauthorized"}}`, http.StatusUnauthorized)
			return
		}
		if gjson.GetBytes(body, "proxy_url").Str != "http://127.0.0.1:8899" {
			t.Errorf("expected proxy_url forwarded, got %s", body)
		}
		replyHub(200, `{"data":{"session_id":"hub-dev-1","verification_url":"https://auth.openai.com/codex/device","user_code":"ABCD-1234","interval":5,"expires_in":900}}`)(w, r, body)
	})

	rStart := h.Do("POST", "/auth/device/start", nil, map[string]any{
		"proxy_url":  "http://127.0.0.1:8899",
		"account_id": 7,
	})
	if rStart.GetStatus() != 200 {
		t.Fatalf("device start = %d %s", rStart.GetStatus(), rStart.GetBody())
	}
	var start DeviceStartResponse
	mustData(t, rStart.GetBody(), &start)
	if start.SessionID != "hub-dev-1" || start.UserCode != "ABCD-1234" || start.Interval != 5 || start.ExpiresIn != 900 {
		t.Fatalf("start = %+v", start)
	}

	// Lock contention returns pending without hitting codex-hub.
	ctx := context.Background()
	lockName := pollLockName(start.SessionID)
	if !pluginsdk.ValidLockName(lockName) {
		t.Fatalf("invalid lock name %q", lockName)
	}
	if acq, err := h.Host.LockAcquire(ctx, &pluginv1.LockAcquireRequest{Name: lockName, TtlMs: 60_000, Token: "another-poll-holds-it"}); err != nil || !acq.GetAcquired() {
		t.Fatalf("acquire poll lock: %v %v", acq, err)
	}
	var lockedPoll DevicePollResponse
	mustData(t, h.Do("POST", "/auth/device/poll", nil, map[string]any{"session_id": start.SessionID, "account_id": 7}).GetBody(), &lockedPoll)
	if lockedPoll.Status != pollPending || hub.count(acctpkg.HubOAuthDevicePollPath) != 0 {
		t.Fatalf("locked poll = %+v calls=%d", lockedPoll, hub.count(acctpkg.HubOAuthDevicePollPath))
	}
	_, _ = h.Host.LockRelease(ctx, &pluginv1.LockReleaseRequest{Name: lockName, Token: "another-poll-holds-it"})

	// Pending -> Done with populated cxh_ak_... credentials and KV cache warm-up.
	hub.on(acctpkg.HubOAuthDevicePollPath, replyHub(200, `{"data":{"status":"pending","interval":10}}`))
	var pendPoll DevicePollResponse
	mustData(t, h.Do("POST", "/auth/device/poll", nil, map[string]any{"session_id": start.SessionID, "account_id": 7}).GetBody(), &pendPoll)
	if pendPoll.Status != pollPending || pendPoll.Interval != 10 {
		t.Fatalf("pending poll = %+v", pendPoll)
	}

	hub.on(acctpkg.HubOAuthDevicePollPath, replyHub(200, `{
		"data":{
			"status":"done",
			"account_api_key":"cxh_ak_dev_bound_1",
			"account":{
				"id":31,
				"email":"dev@example.com",
				"plan_type":"pro",
				"subscription_active_until":"2026-12-31T00:00:00Z",
				"chatgpt_account_id":"org-dev-1",
				"reset_credits_available":2,
				"credits_has_credits":true,
				"credits_balance":"18.00"
			}
		}
	}`))
	var donePoll DevicePollResponse
	mustData(t, h.Do("POST", "/auth/device/poll", nil, map[string]any{
		"session_id": start.SessionID,
		"account_id": 7,
	}).GetBody(), &donePoll)
	if donePoll.Status != pollDone || donePoll.Credentials == nil ||
		donePoll.Credentials.AccountAPIKey != "cxh_ak_dev_bound_1" ||
		donePoll.Credentials.RemoteAccountID != 31 ||
		donePoll.Credentials.Email != "dev@example.com" ||
		donePoll.Credentials.PlanType != "pro" ||
		donePoll.Credentials.SubscriptionActiveUntil != "2026-12-31T00:00:00Z" ||
		donePoll.Credentials.ChatGPTAccountID != "org-dev-1" {
		t.Fatalf("done poll credentials = %+v", donePoll)
	}
	if h.Host.Locks.Held(lockName) {
		t.Fatal("device poll lock still held")
	}

	// Control-char user_code is rejected with 502.
	hub.on(acctpkg.HubOAuthDeviceStartPath, replyHub(200, `{"data":{"session_id":"s","verification_url":"https://auth.openai.com/codex/device","user_code":"AB\u001b[2JCD"}}`))
	if rCtrl := h.Do("POST", "/auth/device/start", nil, nil); rCtrl.GetStatus() != 502 {
		t.Fatalf("control-char user_code = %d %s", rCtrl.GetStatus(), rCtrl.GetBody())
	}
}

func TestDirectKeyVerifyAndReauthForwarding(t *testing.T) {
	hub := newFakeHubServer(t)
	p := newTestPlugin(hub.srv.URL)
	h := startPlugin(t, p)

	p.host = &reauthHost{
		Host: p.host,
		accounts: map[int64]*pluginv1.Account{
			15: {
				Id:              15,
				Platform:        "openai",
				Type:            TypeOAuth,
				CredentialsJson: `{"account_api_key":"cxh_ak_stored_15"}`,
			},
		},
	}

	hub.on(acctpkg.HubAccountInfoPath, func(w http.ResponseWriter, r *http.Request, body []byte) {
		auth := r.Header.Get("Authorization")
		if auth != "Bearer cxh_ak_direct_9" && auth != "Bearer cxh_ak_stored_15" {
			replyHub(401, `{"error":{"code":"invalid_api_key","message":"invalid key"}}`)(w, r, body)
			return
		}
		replyHub(200, `{
			"data":{
				"account_id":55,
				"email":"key@example.com",
				"plan_type":"team",
				"subscription_active_until":"2027-02-01T00:00:00Z",
				"subscription_verified_at":"2026-12-25T00:00:00Z",
				"chatgpt_account_id":"ws-team-55",
				"reset_credits_available":3,
				"credits":{"has_credits":true,"unlimited":false,"balance":"50.00"}
			}
		}`)(w, r, body)
	})

	// 1. Verify pasted cxh_ak_... key directly (without needing hub_api_key!).
	stNoAdmin := *p.Settings()
	stNoAdmin.HubAPIKey = ""
	p.settings.Store(&stNoAdmin)

	rOk := h.Do("POST", KeyVerifyPath, nil, map[string]any{
		"account_api_key": "  cxh_ak_direct_9  ",
	})
	if rOk.GetStatus() != 200 {
		t.Fatalf("key verify = %d %s", rOk.GetStatus(), rOk.GetBody())
	}
	var out KeyVerifyResponse
	mustData(t, rOk.GetBody(), &out)
	if out.Credentials.AccountAPIKey != "cxh_ak_direct_9" ||
		out.Credentials.RemoteAccountID != 55 ||
		out.Credentials.Email != "key@example.com" ||
		out.Credentials.PlanType != "team" ||
		out.Credentials.SubscriptionActiveUntil != "2027-02-01T00:00:00Z" ||
		out.Credentials.ChatGPTAccountID != "ws-team-55" {
		t.Fatalf("key verify credentials = %+v", out.Credentials)
	}

	// 2. Masked "******" on /auth/key/verify is rejected with 400 invalid_argument (never reads Host.Account or discloses stored key!).
	infoCallsBefore := hub.count(acctpkg.HubAccountInfoPath)
	rMasked := h.Do("POST", KeyVerifyPath, nil, map[string]any{
		"account_api_key": "******",
		"account_id":      15,
	})
	eMasked := decodeError(t, rMasked)
	if rMasked.GetStatus() != 400 || eMasked.Error.Code != "invalid_argument" ||
		len(eMasked.Error.Details.Fields) != 1 || eMasked.Error.Details.Fields[0].Field != "account_api_key" ||
		eMasked.Error.Details.Fields[0].Code != "required" || strings.Contains(string(rMasked.GetBody()), "cxh_ak_stored_15") ||
		hub.count(acctpkg.HubAccountInfoPath) != infoCallsBefore {
		t.Fatalf("masked key verify must be rejected with 400 required without reading stored key: %d %s", rMasked.GetStatus(), rMasked.GetBody())
	}

	// 3. Invalid key returns 400 invalid_account_key without echoing secret in logs.
	rBad := h.Do("POST", KeyVerifyPath, nil, map[string]any{
		"account_api_key": "cxh_ak_revoked_secret",
	})
	if rBad.GetStatus() != 400 || decodeError(t, rBad).Error.Code != "invalid_account_key" {
		t.Fatalf("bad key verify = %d %s", rBad.GetStatus(), rBad.GetBody())
	}

	// 4. [Dim5 P2-2] Disabled Hub account on /auth/key/verify returns 403 account_disabled with Hub message instead of invalid_account_key,
	// and [BIZ-12] successful pre-save /auth/key/verify never writes AccountID-keyed KV caches!
	if counts := p.loadResetCounts(context.Background(), []int64{15}); len(counts) != 0 {
		t.Fatalf("expected NO pre-save reset_count KV write on key verify, got %+v", counts)
	}
	hub.on(acctpkg.HubAccountInfoPath, replyHub(403, `{"error":{"code":"account_disabled","message":"account #55 is disabled in Codex Hub / 该账号已停用"}}`))
	rDisabled := h.Do("POST", KeyVerifyPath, nil, map[string]any{"account_api_key": "cxh_ak_direct_9", "account_id": 15})
	eDis := decodeError(t, rDisabled)
	if rDisabled.GetStatus() != http.StatusForbidden || eDis.Error.Code != "account_disabled" || !strings.Contains(eDis.Error.Message, "account #55 is disabled") {
		t.Fatalf("expected 403 account_disabled, got %d %s", rDisabled.GetStatus(), rDisabled.GetBody())
	}
}

func TestAuthScopeIDORSessionBindingAndStaleReauthRecovery(t *testing.T) {
	hub := newFakeHubServer(t)
	p := newTestPlugin(hub.srv.URL)
	h := startPlugin(t, p)

	// User 1 owns account 21; user 2 only owns account 22 (cannot update account 21).
	h.Host.AccountScope = func(userID int64, action string, ids []int64) (bool, []int64, error) {
		switch userID {
		case 1:
			return false, []int64{21}, nil
		case 2:
			return false, []int64{22}, nil
		default:
			return false, nil, status.Error(codes.PermissionDenied, "denied")
		}
	}
	p.host = &reauthHost{
		Host: p.host,
		accounts: map[int64]*pluginv1.Account{
			21: {Id: 21, Platform: "openai", Type: TypeOAuth, CredentialsJson: `{"account_api_key":"cxh_ak_stale_deleted_21","remote_account_id":210}`},
			22: {Id: 22, Platform: "openai", Type: TypeOAuth, CredentialsJson: `{"account_api_key":"cxh_ak_user2_22"}`},
		},
	}

	// 1. [P0-1] Out-of-scope account_id is rejected BEFORE hitting codex-hub EVEN when unmasked account_api_key is supplied!
	for _, path := range []string{"/auth/codex/start", "/auth/device/start", KeyVerifyPath} {
		rDenied := h.DoAs(2, "POST", path, nil, map[string]any{
			"account_id":      21,
			"account_api_key": "cxh_ak_attacker_own_key",
		})
		if rDenied.GetStatus() != http.StatusNotFound {
			t.Fatalf("%s out-of-scope account_id with unmasked key = %d %s, want 404", path, rDenied.GetStatus(), rDenied.GetBody())
		}
	}
	if hub.count(acctpkg.HubOAuthCodexStartPath) != 0 || hub.count(acctpkg.HubOAuthDeviceStartPath) != 0 || hub.count(acctpkg.HubAccountInfoPath) != 0 {
		t.Fatalf("out-of-scope requests must never reach codex-hub")
	}

	// 2. [P1-4] Stale re-auth key 404 auto-recovery on Codex OAuth start + exchange, and [P0-1] session binding enforcement.
	var codexStartBodies []string
	hub.on(acctpkg.HubOAuthCodexStartPath, func(w http.ResponseWriter, r *http.Request, body []byte) {
		codexStartBodies = append(codexStartBodies, string(body))
		if gjson.GetBytes(body, "account_api_key").Str == "cxh_ak_stale_deleted_21" {
			replyHub(404, `{"error":{"code":"account_not_found","message":"Account API key not found"}}`)(w, r, body)
			return
		}
		replyHub(200, `{"data":{"session_id":"sess-recover-oauth","authorize_url":"https://auth.openai.com/oauth/authorize?state=st-rec"}}`)(w, r, body)
	})
	hub.on(acctpkg.HubOAuthCodexExchangePath, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if gjson.GetBytes(body, "account_api_key").Exists() || gjson.GetBytes(body, "account_id").Int() != 210 {
			t.Errorf("expected stale account_api_key omitted while preserving remote account_id=210 on rotated-key exchange, got %s", body)
		}
		replyHub(200, `{"data":{"account_api_key":"cxh_ak_fresh_minted_21","account":{"id":210,"email":"fresh@example.com","plan_type":"pro"}}}`)(w, r, body)
	})

	rStart := h.DoAs(1, "POST", "/auth/codex/start", nil, map[string]any{"account_id": 21})
	if rStart.GetStatus() != 200 || len(codexStartBodies) != 2 ||
		gjson.Get(codexStartBodies[0], "account_api_key").Str != "cxh_ak_stale_deleted_21" ||
		gjson.Get(codexStartBodies[0], "account_id").Int() != 210 ||
		gjson.Get(codexStartBodies[1], "account_api_key").Exists() ||
		gjson.Get(codexStartBodies[1], "account_id").Int() != 210 {
		t.Fatalf("expected 404 rotated-key reauth retry keeping remote account_id=210: status=%d bodies=%v", rStart.GetStatus(), codexStartBodies)
	}

	// Wrong caller user (user 2) or mismatched account_id (0 instead of 21) is rejected with 403 forbidden!
	if rWrongUser := h.DoAs(2, "POST", "/auth/codex/exchange", nil, map[string]any{
		"session_id":   "sess-recover-oauth",
		"callback_url": "http://127.0.0.1:1455/auth/callback?code=c1&state=st-rec",
		"account_id":   21,
	}); rWrongUser.GetStatus() != http.StatusForbidden {
		t.Fatalf("cross-user session exchange = %d %s, want 403", rWrongUser.GetStatus(), rWrongUser.GetBody())
	}
	if rWrongAcct := h.DoAs(1, "POST", "/auth/codex/exchange", nil, map[string]any{
		"session_id":   "sess-recover-oauth",
		"callback_url": "http://127.0.0.1:1455/auth/callback?code=c1&state=st-rec",
	}); rWrongAcct.GetStatus() != http.StatusForbidden {
		t.Fatalf("mismatched account_id session exchange = %d %s, want 403", rWrongAcct.GetStatus(), rWrongAcct.GetBody())
	}
	if rUnknownSess := h.DoAs(1, "POST", "/auth/codex/exchange", nil, map[string]any{
		"session_id":   "non-existent-session",
		"callback_url": "http://127.0.0.1:1455/auth/callback?code=c1&state=st-rec",
		"account_id":   21,
	}); rUnknownSess.GetStatus() != http.StatusNotFound {
		t.Fatalf("unknown session exchange = %d %s, want 404", rUnknownSess.GetStatus(), rUnknownSess.GetBody())
	}

	// Legitimate caller (user 1, account_id 21) succeeds and receives fresh cxh_ak_... key.
	rEx := h.DoAs(1, "POST", "/auth/codex/exchange", nil, map[string]any{
		"session_id":   "sess-recover-oauth",
		"callback_url": "http://127.0.0.1:1455/auth/callback?code=c1&state=st-rec",
		"account_id":   21,
	})
	if rEx.GetStatus() != 200 {
		t.Fatalf("recovered exchange = %d %s", rEx.GetStatus(), rEx.GetBody())
	}
	var exOut CodexExchangeResponse
	mustData(t, rEx.GetBody(), &exOut)
	if exOut.Credentials.AccountAPIKey != "cxh_ak_fresh_minted_21" {
		t.Fatalf("recovered credentials = %+v", exOut.Credentials)
	}

	// 3. [P1-4] Stale re-auth key 404 auto-recovery on Device Code start + poll, and [P0-1] session binding on poll.
	var devStartBodies []string
	hub.on(acctpkg.HubOAuthDeviceStartPath, func(w http.ResponseWriter, r *http.Request, body []byte) {
		devStartBodies = append(devStartBodies, string(body))
		if gjson.GetBytes(body, "account_api_key").Str == "cxh_ak_stale_deleted_21" {
			replyHub(404, `{"error":{"code":"account_not_found"}}`)(w, r, body)
			return
		}
		replyHub(200, `{"data":{"session_id":"sess-recover-dev","verification_url":"https://auth.openai.com/codex/device","user_code":"WXYZ-1234","interval":5,"expires_in":900}}`)(w, r, body)
	})
	hub.on(acctpkg.HubOAuthDevicePollPath, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if gjson.GetBytes(body, "account_api_key").Exists() {
			t.Errorf("expected stale account_api_key omitted on recovered device poll, got %s", body)
		}
		replyHub(200, `{"data":{"status":"done","account_api_key":"cxh_ak_fresh_dev_21","account":{"id":100,"email":"devfresh@example.com","plan_type":"plus"}}}`)(w, r, body)
	})

	rDevStart := h.DoAs(1, "POST", "/auth/device/start", nil, map[string]any{"account_id": 21})
	if rDevStart.GetStatus() != 200 || len(devStartBodies) != 2 {
		t.Fatalf("device 404 recovery start = %d bodies=%v", rDevStart.GetStatus(), devStartBodies)
	}
	if rWrongPoll := h.DoAs(2, "POST", "/auth/device/poll", nil, map[string]any{"session_id": "sess-recover-dev", "account_id": 21}); rWrongPoll.GetStatus() != http.StatusForbidden {
		t.Fatalf("cross-user device poll = %d %s, want 403", rWrongPoll.GetStatus(), rWrongPoll.GetBody())
	}
	rDevPoll := h.DoAs(1, "POST", "/auth/device/poll", nil, map[string]any{"session_id": "sess-recover-dev", "account_id": 21})
	if rDevPoll.GetStatus() != 200 {
		t.Fatalf("recovered device poll = %d %s", rDevPoll.GetStatus(), rDevPoll.GetBody())
	}
	var pollOut DevicePollResponse
	mustData(t, rDevPoll.GetBody(), &pollOut)
	if pollOut.Status != pollDone || pollOut.Credentials == nil || pollOut.Credentials.AccountAPIKey != "cxh_ak_fresh_dev_21" {
		t.Fatalf("recovered device poll credentials = %+v", pollOut)
	}
}

func TestRouteRequestErrorsAndJSONNames(t *testing.T) {
	h := startPlugin(t, newTestPlugin(defaultHubURL))
	for _, tc := range []struct {
		path  string
		body  any
		field string
		code  string
	}{
		{"/auth/device/poll", map[string]string{}, "session_id", "required"},
		{"/auth/device/poll", map[string]string{"session_id": "  "}, "session_id", "required"},
		{"/auth/device/poll", "{not json", "body", "invalid_json"},
		{"/auth/codex/exchange", map[string]string{"callback_url": "?code=x"}, "session_id", "required"},
		{"/auth/codex/exchange", "{not json", "body", "invalid_json"},
		{KeyVerifyPath, map[string]string{}, "account_api_key", "required"},
		{KeyVerifyPath, map[string]string{"account_api_key": "has space"}, "account_api_key", "pattern"},
	} {
		r := h.Do("POST", tc.path, nil, tc.body)
		e := decodeError(t, r)
		if r.GetStatus() != 400 || e.Error.Code != "invalid_argument" || len(e.Error.Details.Fields) != 1 ||
			e.Error.Details.Fields[0].Field != tc.field || e.Error.Details.Fields[0].Code != tc.code ||
			!strings.Contains(e.Error.Details.Fields[0].Message, " / ") {
			t.Errorf("%s %v = %d %s, want invalid_argument on %s (%s)", tc.path, tc.body, r.GetStatus(), r.GetBody(), tc.field, tc.code)
		}
	}

	// Unauthenticated callers are rejected with 401.
	for _, path := range []string{"/auth/device/start", "/auth/codex/start", KeyVerifyPath} {
		if r := h.DoAs(0, "POST", path, nil, map[string]string{"account_api_key": "cxh_ak_1"}); r.GetStatus() != 401 {
			t.Fatalf("%s without caller = %d %s", path, r.GetStatus(), r.GetBody())
		}
	}

	b, _ := json.Marshal(DevicePollResponse{
		Status: "done",
		Credentials: &Credentials{
			AccountAPIKey:    "cxh_ak_1",
			RemoteAccountID:  9,
			Email:            "e@x.com",
			PlanType:         "pro",
			ChatGPTAccountID: "acc",
		},
		Interval: 5,
	})
	want := `{"status":"done","credentials":{"account_api_key":"cxh_ak_1","remote_account_id":9,"email":"e@x.com","plan_type":"pro","chatgpt_account_id":"acc"},"interval":5}`
	if string(b) != want {
		t.Fatalf("poll JSON = %s, want %s", b, want)
	}
}
