package codex

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

const (
	resetToken     = "cxh_ak_reset_secret_123"
	resetDeviceID  = 7
	resetOAuthID   = 8
	resetNoTokenID = 9
)

// sentRequest is one SendAccountRequest the plugin made.
type sentRequest struct {
	accountID  int64
	method     string
	path       string
	headers    map[string]string
	body       string
	background bool
}

// resetClient is the HostService client the reset routes see: it sends
// SendAccountRequest to the fake backend (the core's job) and records
// SetAccountAutomaticState; every other call goes to the harness host.
type resetClient struct {
	pluginv1.HostServiceClient

	mu sync.Mutex
	// transportFailures fails that many first sends with status 0; sendErr,
	// when set, fails every send as an RPC error.
	transportFailures int
	sendErr           error
	sent              []sentRequest
	clears            []*pluginv1.SetAccountAutomaticStateRequest
	clearErr          error
	// status and reason play the account's automatic state as the core
	// keeps it: a clear lifts an auto_disabled account only when its reason
	// starts with the clear's prefix ("" = active).
	status, reason string
	// refresh plays the core's RefreshAccountQuota (resetEnv.coreRefresh);
	// refreshed records the accounts asked for.
	refresh   func(ctx context.Context, id int64) (*pluginv1.RefreshAccountQuotaResponse, error)
	refreshed []int64
}

func (c *resetClient) RefreshAccountQuota(ctx context.Context, in *pluginv1.RefreshAccountQuotaRequest, _ ...grpc.CallOption) (*pluginv1.RefreshAccountQuotaResponse, error) {
	c.mu.Lock()
	c.refreshed = append(c.refreshed, in.GetAccountId())
	c.mu.Unlock()
	return c.refresh(ctx, in.GetAccountId())
}

func (c *resetClient) refreshCalls() []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int64(nil), c.refreshed...)
}

func (c *resetClient) SendAccountRequest(ctx context.Context, in *pluginv1.SendAccountRequestRequest, _ ...grpc.CallOption) (*pluginv1.ExecutionHTTPResponse, error) {
	if c.sendErr != nil {
		return nil, c.sendErr
	}
	req, err := http.NewRequestWithContext(ctx, in.GetMethod(), in.GetUrl(), bytes.NewReader(in.GetBody()))
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	c.mu.Lock()
	c.sent = append(c.sent, sentRequest{accountID: in.GetAccountId(), method: in.GetMethod(), path: req.URL.Path, headers: in.GetHeaders(), body: string(in.GetBody()), background: in.GetBackground()})
	fail := len(c.sent) <= c.transportFailures
	c.mu.Unlock()
	if fail {
		return &pluginv1.ExecutionHTTPResponse{TransportError: "connection reset by peer"}, nil
	}
	for k, v := range in.GetHeaders() {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return &pluginv1.ExecutionHTTPResponse{TransportError: err.Error()}, nil
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return &pluginv1.ExecutionHTTPResponse{Status: int32(resp.StatusCode), Body: body}, nil
}

func (c *resetClient) SetAccountAutomaticState(_ context.Context, in *pluginv1.SetAccountAutomaticStateRequest, _ ...grpc.CallOption) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clears = append(c.clears, in)
	if c.clearErr != nil {
		return nil, c.clearErr
	}
	if c.status == "auto_disabled" && strings.HasPrefix(c.reason, in.GetState().GetClearReasonPrefix()) {
		c.status, c.reason = "active", ""
		return &pluginv1.SetAccountAutomaticStateResponse{Changed: true, Status: "active"}, nil
	}
	if c.status == "" {
		return &pluginv1.SetAccountAutomaticStateResponse{Status: "active"}, nil
	}
	return &pluginv1.SetAccountAutomaticStateResponse{Status: c.status, Reason: c.reason}, nil
}

func (c *resetClient) requests() []sentRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]sentRequest(nil), c.sent...)
}

func (c *resetClient) clearCalls() []*pluginv1.SetAccountAutomaticStateRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*pluginv1.SetAccountAutomaticStateRequest(nil), c.clears...)
}

// resetHost is the harness host with the plugin's accounts and resetClient;
// kv, when set, replaces the harness KV.
type resetHost struct {
	pluginsdk.Host
	client   *resetClient
	accounts map[int64]*pluginv1.Account
	kv       pluginsdk.KV
}

func (h *resetHost) Client() pluginv1.HostServiceClient { return h.client }

func (h *resetHost) KV() pluginsdk.KV {
	if h.kv != nil {
		return h.kv
	}
	return h.Host.KV()
}

// Account reads the account with the status the fake core keeps
// (resetClient.status, "" = active).
func (h *resetHost) Account(_ context.Context, id int64) (*pluginv1.Account, error) {
	a, ok := h.accounts[id]
	if !ok {
		return nil, status.Error(codes.NotFound, "account not found")
	}
	h.client.mu.Lock()
	st := h.client.status
	h.client.mu.Unlock()
	if st == "" {
		st = "active"
	}
	out := proto.Clone(a).(*pluginv1.Account)
	out.Properties = &pluginv1.AccountProperties{Status: st}
	return out, nil
}

// resetEnv is a running plugin with a fake chatgpt.com whose answers
// backend sets per test; GET wham/usage answers usage instead.
type resetEnv struct {
	p       *Plugin
	h       *pluginsdktest.Harness
	host    *resetHost
	client  *resetClient
	backend func(w http.ResponseWriter, r *http.Request)
	usage   string
	// usageStatus, when set, is the status of the usage answers.
	usageStatus int
	// usageHeaders are the headers of the usage queries the fake core sent;
	// snapshots the results it would have written, by account.
	usageHeaders []http.Header
	snapshots    map[int64]*pluginv1.QuotaResult
}

// resetUsage is the backend's usage after a reset: both windows back to 0.
const resetUsage = `{"plan_type":"plus","rate_limit":{"allowed":true,"limit_reached":false,
	"primary_window":{"used_percent":0,"limit_window_seconds":18000,"reset_after_seconds":18000,"reset_at":1800018000},
	"secondary_window":{"used_percent":3,"limit_window_seconds":604800,"reset_after_seconds":600000,"reset_at":1800600000}}}`

func newResetEnv(t *testing.T) *resetEnv {
	t.Helper()
	e := &resetEnv{usage: resetUsage, snapshots: map[int64]*pluginv1.QuotaResult{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == usagePath {
			e.usageHeaders = append(e.usageHeaders, r.Header.Clone())
			if e.usageStatus != 0 {
				w.WriteHeader(e.usageStatus)
			}
			_, _ = io.WriteString(w, e.usage)
			return
		}
		e.backend(w, r)
	}))
	t.Cleanup(srv.Close)
	p := newTestPlugin(srv.URL)
	// Re-reads after a reset happen at once in tests.
	p.acct.UsageRetryDelays = []time.Duration{0, 0}
	e.p = p
	e.h = startPlugin(t, p)
	e.client = &resetClient{HostServiceClient: p.Host().Client()}
	e.client.refresh = e.coreRefresh
	e.host = &resetHost{Host: p.Host(), client: e.client, accounts: map[int64]*pluginv1.Account{
		resetDeviceID:  resetAccountRow(resetDeviceID, TypeDevice, `{"account_api_key":"`+resetToken+`","chatgpt_account_id":"acc-1"}`),
		resetOAuthID:   resetAccountRow(resetOAuthID, TypeOAuth, `{"account_api_key":"`+resetToken+`","chatgpt_account_id":"acc-1"}`),
		resetNoTokenID: resetAccountRow(resetNoTokenID, TypeDevice, `{"email":"no-key@example.com"}`),
	}}
	// Requests reach the plugin over the harness connection after this write.
	p.acct.SetHost(e.host)
	return e
}

// coreRefresh does what the core's RefreshAccountQuota does with the
// plugin: build the usage request, send it, parse the answer and keep the
// result as the account's snapshot; a failed query comes back in error.
func (e *resetEnv) coreRefresh(ctx context.Context, id int64) (*pluginv1.RefreshAccountQuotaResponse, error) {
	acc, ok := e.host.accounts[id]
	if !ok {
		return nil, status.Error(codes.NotFound, "not_found: account not found")
	}
	built, err := e.p.BuildQuotaRequest(ctx, &pluginv1.BuildQuotaRequestRequest{Account: acc})
	if err != nil {
		return &pluginv1.RefreshAccountQuotaResponse{Error: "transient: " + err.Error()}, nil
	}
	req, _ := http.NewRequestWithContext(ctx, built.GetMethod(), built.GetUrl(), nil)
	for k, v := range built.GetHeaders() {
		req.Header.Set(k, v)
	}
	in := &pluginv1.ParseQuotaResponseRequest{Account: acc}
	if resp, err := http.DefaultClient.Do(req); err != nil {
		in.TransportError = err.Error()
	} else {
		in.Status = int32(resp.StatusCode)
		in.Body, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
	}
	res, err := e.p.ParseQuotaResponse(ctx, in)
	if err != nil {
		return nil, err
	}
	if res.GetErrorType() != pluginv1.QuotaResult_ERROR_TYPE_UNSPECIFIED {
		return &pluginv1.RefreshAccountQuotaResponse{Error: "transient: " + res.GetErrorMessage()}, nil
	}
	e.snapshots[id] = res
	// The core applies the result's clear after storing the windows; a
	// failed clear is only logged there.
	if st := res.GetAutomaticState(); st != nil {
		_, _ = e.client.SetAccountAutomaticState(ctx, &pluginv1.SetAccountAutomaticStateRequest{AccountId: id, State: st})
	}
	return &pluginv1.RefreshAccountQuotaResponse{}, nil
}

func resetAccountRow(id int64, typ, creds string) *pluginv1.Account {
	return &pluginv1.Account{Id: id, Type: typ, CredentialsJson: creds}
}

func (e *resetEnv) consume(body any) *pluginv1.HTTPResponse {
	return e.h.Do("POST", "/reset-credits/consume", nil, body)
}

// consumeAnswer makes the backend answer every consume with status and body.
func (e *resetEnv) consumeAnswer(status int, body string) {
	e.backend = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// checkHeaders asserts the official TUI's /wham/* headers (golden-0.174.0
// codex-tui/ws-limit): the account's User-Agent (built-in here), bearer
// token, ChatGPT account and accept: */*, no originator, and that no
// x-codex-* header is sent.
func checkHeaders(t *testing.T, h map[string]string) {
	t.Helper()
	if h["authorization"] != "Bearer "+resetToken || h["accept"] != "application/json" {
		t.Errorf("headers = %v", h)
	}
}

func TestResetListParsesAndSorts(t *testing.T) {
	e := newResetEnv(t)
	e.backend = func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != resetCreditsPath {
			http.Error(w, "unexpected", http.StatusTeapot)
			return
		}
		_, _ = io.WriteString(w, `{"available_count": 2, "credits": [
			{"id":"never","reset_type":"future_kind","status":"available","granted_at":"2026-11-01T00:00:00Z","expires_at":null,"title":null,"description":null},
			{"id":"late","reset_type":"codex","status":"redeemed","granted_at":"2026-10-01T00:00:00.5Z","expires_at":"2026-12-31T00:00:00Z","title":"Late","description":"d"},
			{"id":"bad-time","status":"something_new","granted_at":"yesterday","expires_at":"soon"},
			{"id":"soon","status":"available","granted_at":"2026-11-02T08:00:00+08:00","expires_at":"2026-11-20T00:00:00Z","title":"Soon"}
		]}`)
	}
	r := e.h.Do("POST", "/reset-credits/list", nil, map[string]any{"account_id": resetDeviceID})
	if r.GetStatus() != 200 {
		t.Fatalf("list = %d %s", r.GetStatus(), r.GetBody())
	}
	var got ResetCreditsResponse
	mustData(t, r.GetBody(), &got)
	if got.AvailableCount != 2 || len(got.Credits) != 4 {
		t.Fatalf("list = %+v", got)
	}
	var ids []string
	for _, c := range got.Credits {
		ids = append(ids, c.ID)
	}
	if strings.Join(ids, ",") != "soon,late,never,bad-time" {
		t.Errorf("order = %v, want expiry ascending with unknown expiry last", ids)
	}
	soon, late, never, bad := got.Credits[0], got.Credits[1], got.Credits[2], got.Credits[3]
	if soon.Title != "Soon" || soon.Status != "available" || soon.GrantedAt != time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC).Unix() ||
		soon.ExpiresAt == nil || *soon.ExpiresAt != time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC).Unix() {
		t.Errorf("soon = %+v", soon)
	}
	if late.Description != "d" || late.Status != "redeemed" || late.GrantedAt != time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC).Unix() {
		t.Errorf("late = %+v", late)
	}
	if never.ExpiresAt != nil || never.Title != "" || never.Description != "" {
		t.Errorf("never = %+v", never)
	}
	if bad.Status != "something_new" || bad.GrantedAt != 0 || bad.ExpiresAt != nil {
		t.Errorf("bad-time = %+v", bad)
	}
	// expires_at is null, not absent, when unknown.
	if !strings.Contains(string(r.GetBody()), `"id":"never","title":"","description":"","status":"available","granted_at":1793491200,"expires_at":null`) {
		t.Errorf("body = %s", r.GetBody())
	}
	sent := e.client.requests()
	if len(sent) != 1 || sent[0].accountID != resetDeviceID || sent[0].method != http.MethodGet || sent[0].body != "" {
		t.Fatalf("sent = %+v", sent)
	}
	checkHeaders(t, sent[0].headers)
	if _, ok := sent[0].headers["content-type"]; ok {
		t.Errorf("a GET has no content-type: %v", sent[0].headers)
	}
	// A Sign in with Codex account has the same resets.
	if r := e.h.Do("POST", "/reset-credits/list", nil, map[string]any{"account_id": resetOAuthID}); r.GetStatus() != 200 {
		t.Fatalf("oauth list = %d %s", r.GetStatus(), r.GetBody())
	}
	if sent = e.client.requests(); len(sent) != 2 || sent[1].accountID != resetOAuthID {
		t.Fatalf("sent = %+v", sent)
	}
	checkHeaders(t, sent[1].headers)
}

func TestResetListErrors(t *testing.T) {
	e := newResetEnv(t)
	e.backend = func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `not json`) }
	for _, tc := range []struct {
		name       string
		body       any
		wantStatus int32
		wantCode   string
	}{
		{"missing account", map[string]any{}, 400, "invalid_argument"},
		{"invalid json", "{", 400, "invalid_argument"},
		{"unknown account", map[string]any{"account_id": 404}, 404, "account_not_found"},
		{"no token", map[string]any{"account_id": resetNoTokenID}, 409, "not_authorized"},
		{"unreadable answer", map[string]any{"account_id": resetDeviceID}, 502, "upstream_error"},
	} {
		r := e.h.Do("POST", "/reset-credits/list", nil, tc.body)
		if r.GetStatus() != tc.wantStatus || decodeError(t, r).Error.Code != tc.wantCode {
			t.Errorf("%s: %d %s, want %d %s", tc.name, r.GetStatus(), r.GetBody(), tc.wantStatus, tc.wantCode)
		}
	}
	if n := len(e.client.requests()); n != 1 {
		t.Errorf("sent %d requests, want only the readable account's", n)
	}
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestResetConsumeOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body       string
		wantStatus int32
		wantCode   string // error code; "" = success, outcome = name
		wantClear  bool
	}{
		{"reset", 200, `{"data":{"outcome":"reset","windows_reset":2}}`, 200, "", true},
		{"already_redeemed", 200, `{"data":{"outcome":"already_redeemed","windows_reset":1}}`, 200, "", true},
		{"nothing to reset", 409, `{"error":{"code":"nothing_to_reset","message":"no window"}}`, 409, "nothing_to_reset", false},
		{"no credit", 409, `{"error":{"code":"no_credit","message":"no card"}}`, 409, "no_credit", false},
		{"hub 409 auth_rejected", 409, `{"error":{"code":"auth_rejected","message":"OpenAI rejected token"}}`, 409, "auth_rejected", false},
		{"hub 409 busy", 409, `{"error":{"code":"busy","message":"reset already in flight"}}`, 409, "busy", false},
		{"unknown code", 200, `{"code":"brand_new","windows_reset":0}`, 502, "upstream_error", false},
		{"not json", 200, `oops`, 502, "upstream_error", false},
		{"unauthorized", 401, `{"detail":"expired"}`, 409, "auth_rejected", false},
		{"forbidden", 403, `{}`, 409, "auth_rejected", false},
		{"server error", 500, `{"detail":"boom"}`, 502, "upstream_error", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newResetEnv(t)
			e.consumeAnswer(tc.status, tc.body)
			r := e.consume(map[string]any{"account_ids": []int64{resetDeviceID}, "credit_id": " credit-1 "})
			if r.GetStatus() != tc.wantStatus {
				t.Fatalf("consume = %d %s, want %d", r.GetStatus(), r.GetBody(), tc.wantStatus)
			}
			if tc.wantCode != "" {
				if c := decodeError(t, r).Error.Code; c != tc.wantCode {
					t.Errorf("code = %s, want %s", c, tc.wantCode)
				}
			} else {
				var got ResetConsumeResponse
				mustData(t, r.GetBody(), &got)
				if got.Outcome != tc.name || !got.AccountRestored {
					t.Errorf("answer = %+v", got)
				}
			}
			// Only a transport failure is retried.
			if n := len(e.client.requests()); n != 1 {
				t.Errorf("sent %d requests, want 1", n)
			}
			clears := e.client.clearCalls()
			if !tc.wantClear {
				if len(clears) != 0 {
					t.Errorf("CLEAR called on %s", tc.name)
				}
				return
			}
			// The usage query's clear (the usage is back under its limits),
			// only the used-up-window block; the reset sends none of its own.
			if len(clears) != 1 || clears[0].GetAccountId() != resetDeviceID ||
				clears[0].GetState().GetAction() != pluginv1.AccountAutomaticState_ACTION_CLEAR || clears[0].GetState().GetClearReasonPrefix() != AutoLimitClearPrefix {
				t.Errorf("clears = %v", clears)
			}
		})
	}
}

func TestResetConsumeRequest(t *testing.T) {
	e := newResetEnv(t)
	e.consumeAnswer(200, `{"code":"reset","windows_reset":2}`)
	r := e.consume(map[string]any{"account_ids": []int64{resetDeviceID}, "credit_id": " credit-1 "})
	var got ResetConsumeResponse
	mustData(t, r.GetBody(), &got)
	if got != (ResetConsumeResponse{Outcome: "reset", WindowsReset: 2, AccountRestored: true, UsageRefreshed: true}) {
		t.Errorf("answer = %+v", got)
	}
	// The usage was read again after the reset and replaced the snapshot.
	if ids := e.client.refreshCalls(); len(ids) != 1 || ids[0] != resetDeviceID {
		t.Errorf("refreshed = %v", ids)
	}
	if w := e.snapshots[resetDeviceID].GetWindows(); len(w) != 2 || w[0].GetKey() != "5h" || w[0].GetUtilization() != 0 || w[0].GetUtilizationUnknown() ||
		w[1].GetKey() != "7d" || w[1].GetUtilization() != 3 {
		t.Errorf("snapshot after the reset = %v", w)
	}
	// Without credit_id the backend picks the credit.
	e.consume(map[string]any{"account_ids": []int64{resetDeviceID}})

	sent := e.client.requests()
	if len(sent) != 2 {
		t.Fatalf("sent = %+v", sent)
	}
	var first, second consumeBody
	mustJSON(t, []byte(sent[0].body), &first)
	mustJSON(t, []byte(sent[1].body), &second)
	if first.CreditID != "credit-1" || !uuidPattern.MatchString(first.RedeemRequestID) {
		t.Errorf("first body = %s", sent[0].body)
	}
	if strings.Contains(sent[1].body, "credit_id") || second.RedeemRequestID == first.RedeemRequestID {
		t.Errorf("second body = %s (first %s)", sent[1].body, sent[0].body)
	}
	for _, s := range sent {
		if s.method != http.MethodPost || s.path != resetConsumePath || s.headers["content-type"] != "application/json" {
			t.Errorf("request = %+v", s)
		}
		checkHeaders(t, s.headers)
	}
	// The lock is given back after each consume.
	if e.h.Host.Locks.Held(resetLockName(resetDeviceID)) {
		t.Error("reset lock still held")
	}
}

func TestResetConsumeRetriesTransportFailureOnce(t *testing.T) {
	e := newResetEnv(t)
	e.consumeAnswer(200, `{"code":"reset","windows_reset":1}`)
	e.client.transportFailures = 1
	r := e.consume(map[string]any{"account_ids": []int64{resetDeviceID}})
	if r.GetStatus() != 200 {
		t.Fatalf("consume = %d %s", r.GetStatus(), r.GetBody())
	}
	sent := e.client.requests()
	if len(sent) != 2 || sent[0].body != sent[1].body {
		t.Fatalf("sent = %+v, want one retry with the same redeem_request_id", sent)
	}

	// Two transport failures: no third attempt, 502.
	e = newResetEnv(t)
	e.consumeAnswer(200, `{"code":"reset","windows_reset":1}`)
	e.client.transportFailures = 2
	r = e.consume(map[string]any{"account_ids": []int64{resetDeviceID}})
	if r.GetStatus() != 502 || decodeError(t, r).Error.Code != "upstream_error" || !strings.Contains(decodeError(t, r).Error.Message, "connection reset") {
		t.Fatalf("consume = %d %s", r.GetStatus(), r.GetBody())
	}
	if sent := e.client.requests(); len(sent) != 2 || sent[0].body != sent[1].body {
		t.Fatalf("sent = %+v", sent)
	}
	if len(e.client.clearCalls()) != 0 {
		t.Error("CLEAR after a failed consume")
	}
}

func TestResetConsumeClearFailureStillSucceeds(t *testing.T) {
	e := newResetEnv(t)
	e.consumeAnswer(200, `{"code":"reset","windows_reset":2}`)
	e.client.clearErr = status.Error(codes.Unavailable, "core down")
	e.client.status, e.client.reason = "auto_disabled", usageLimitReason+" until later"
	r := e.consume(map[string]any{"account_ids": []int64{resetDeviceID}})
	if r.GetStatus() != 200 {
		t.Fatalf("consume = %d %s", r.GetStatus(), r.GetBody())
	}
	var got ResetConsumeResponse
	mustData(t, r.GetBody(), &got)
	if got != (ResetConsumeResponse{Outcome: "reset", WindowsReset: 2, UsageRefreshed: true}) {
		t.Errorf("answer = %+v, want account_restored false", got)
	}
	// The reading lifts the block (its CLEAR fails here), so the usage is
	// read again after each retry delay, each reading asking for the CLEAR.
	if n := len(e.client.clearCalls()); n != 1+len(e.p.acct.UsageRetryDelays) {
		t.Errorf("CLEAR attempts = %d", n)
	}
}

// Right after a consume the fresh reading may still show the used-up
// window (wham/usage not updated yet, or the core's snapshot of a query in
// flight): the usage is read again, and the reading that shows the reset
// lifts the block.
func TestResetConsumeRereadsUsageUntilRestored(t *testing.T) {
	e := newResetEnv(t)
	e.client.status, e.client.reason = "auto_disabled", usageLimitReason+" until later"
	e.consumeAnswer(200, `{"code":"reset","windows_reset":1}`)
	stale := 1
	e.client.refresh = func(ctx context.Context, id int64) (*pluginv1.RefreshAccountQuotaResponse, error) {
		if stale > 0 {
			stale--
			return &pluginv1.RefreshAccountQuotaResponse{}, nil
		}
		return e.coreRefresh(ctx, id)
	}
	r := e.consume(map[string]any{"account_ids": []int64{resetDeviceID}})
	var got ResetConsumeResponse
	mustData(t, r.GetBody(), &got)
	if got != (ResetConsumeResponse{Outcome: "reset", WindowsReset: 1, AccountRestored: true, UsageRefreshed: true}) {
		t.Errorf("answer = %+v", got)
	}
	if ids := e.client.refreshCalls(); len(ids) != 2 {
		t.Errorf("refreshed = %v, want a second reading", ids)
	}
	if e.client.status != "active" {
		t.Errorf("status = %s", e.client.status)
	}
}

// A window the readings keep showing used up keeps the account blocked:
// the reads stop after the retry delays and the reset lifts nothing itself.
func TestResetConsumeStopsRereadingWhileStillFull(t *testing.T) {
	e := newResetEnv(t)
	e.client.status, e.client.reason = "auto_disabled", usageLimitReason+" until later"
	e.usage = `{"rate_limit":{"allowed":false,"limit_reached":true,"primary_window":{"used_percent":0,"limit_window_seconds":18000,"reset_at":1800018000},"secondary_window":{"used_percent":100,"limit_window_seconds":604800,"reset_at":1800600000}}}`
	e.consumeAnswer(200, `{"code":"reset","windows_reset":1}`)
	r := e.consume(map[string]any{"account_ids": []int64{resetDeviceID}})
	var got ResetConsumeResponse
	mustData(t, r.GetBody(), &got)
	if got != (ResetConsumeResponse{Outcome: "reset", WindowsReset: 1, UsageRefreshed: true}) {
		t.Errorf("answer = %+v, want account_restored false", got)
	}
	if ids := e.client.refreshCalls(); len(ids) != 1+len(e.p.acct.UsageRetryDelays) {
		t.Errorf("refreshed = %v", ids)
	}
	if len(e.client.clearCalls()) != 0 || e.client.status != "auto_disabled" {
		t.Errorf("clears = %v, status = %s", e.client.clearCalls(), e.client.status)
	}

	// A re-read that fails ends the retries with the fresh reading's answer.
	e = newResetEnv(t)
	e.client.status, e.client.reason = "auto_disabled", usageLimitReason+" until later"
	e.consumeAnswer(200, `{"code":"reset","windows_reset":1}`)
	calls := 0
	e.client.refresh = func(context.Context, int64) (*pluginv1.RefreshAccountQuotaResponse, error) {
		calls++
		if calls == 1 {
			return &pluginv1.RefreshAccountQuotaResponse{}, nil
		}
		return &pluginv1.RefreshAccountQuotaResponse{Error: "transient: usage endpoint status 503"}, nil
	}
	mustData(t, e.consume(map[string]any{"account_ids": []int64{resetDeviceID}}).GetBody(), &got)
	if got != (ResetConsumeResponse{Outcome: "reset", WindowsReset: 1, UsageRefreshed: true}) || calls != 2 || len(e.client.clearCalls()) != 0 {
		t.Errorf("answer = %+v, refreshes = %d, clears = %v", got, calls, e.client.clearCalls())
	}
}

// A usage refresh that fails, or a core without RefreshAccountQuota, leaves
// the spent reset a success and says why the usage is not fresh.
func TestResetConsumeUsageRefreshFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refresh func(context.Context, int64) (*pluginv1.RefreshAccountQuotaResponse, error)
		want    string
	}{
		{"upstream refused", nil, "usage endpoint status 401"},
		{"old core", func(context.Context, int64) (*pluginv1.RefreshAccountQuotaResponse, error) {
			return nil, status.Error(codes.Unimplemented, "method RefreshAccountQuota not implemented")
		}, "core 0.3.5"},
		{"core error", func(context.Context, int64) (*pluginv1.RefreshAccountQuotaResponse, error) {
			return nil, status.Error(codes.Unavailable, "plugin_unavailable: plugin unavailable")
		}, "plugin unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newResetEnv(t)
			e.consumeAnswer(200, `{"code":"already_redeemed","windows_reset":1}`)
			if tc.refresh != nil {
				e.client.refresh = tc.refresh
			}
			e.usageStatus, e.usage = http.StatusUnauthorized, `{"detail":"token `+resetToken+` expired"}`
			r := e.consume(map[string]any{"account_ids": []int64{resetDeviceID}})
			if r.GetStatus() != 200 {
				t.Fatalf("consume = %d %s", r.GetStatus(), r.GetBody())
			}
			var got ResetConsumeResponse
			mustData(t, r.GetBody(), &got)
			if got.Outcome != "already_redeemed" || !got.AccountRestored || got.UsageRefreshed || !strings.Contains(got.UsageError, tc.want) ||
				strings.Contains(got.UsageError, resetToken) {
				t.Errorf("answer = %+v, want usage_error containing %q and no token", got, tc.want)
			}
		})
	}
}

// A refused consume spent nothing: the usage is not queried.
func TestResetConsumeRefusalNoUsageRefresh(t *testing.T) {
	e := newResetEnv(t)
	e.consumeAnswer(200, `{"code":"nothing_to_reset","windows_reset":0}`)
	if r := e.consume(map[string]any{"account_ids": []int64{resetDeviceID}}); r.GetStatus() != 409 {
		t.Fatalf("consume = %d %s", r.GetStatus(), r.GetBody())
	}
	if ids := e.client.refreshCalls(); len(ids) != 0 {
		t.Errorf("refreshed = %v", ids)
	}
}

func TestResetConsumeBusy(t *testing.T) {
	e := newResetEnv(t)
	e.consumeAnswer(200, `{"code":"reset","windows_reset":1}`)
	lock, ok, err := e.host.Locks().TryAcquire(context.Background(), resetLockName(resetDeviceID), time.Minute)
	if err != nil || !ok {
		t.Fatalf("take the lock: %v %v", ok, err)
	}
	r := e.consume(map[string]any{"account_ids": []int64{resetDeviceID}})
	if r.GetStatus() != 409 || decodeError(t, r).Error.Code != "busy" {
		t.Fatalf("consume = %d %s", r.GetStatus(), r.GetBody())
	}
	if n := len(e.client.requests()); n != 0 {
		t.Fatalf("sent %d requests while the account was locked", n)
	}
	_ = lock.Release(context.Background())
	if r := e.consume(map[string]any{"account_ids": []int64{resetDeviceID}}); r.GetStatus() != 200 {
		t.Fatalf("consume after release = %d %s", r.GetStatus(), r.GetBody())
	}
}

func TestResetConsumeRefusals(t *testing.T) {
	e := newResetEnv(t)
	e.consumeAnswer(200, `{"code":"reset","windows_reset":1}`)
	for _, tc := range []struct {
		name       string
		body       any
		wantStatus int32
		wantCode   string
		wantField  string
	}{
		{"no ids", map[string]any{}, 400, "invalid_argument", "account_ids"},
		{"empty ids", map[string]any{"account_ids": []int64{}}, 400, "invalid_argument", "account_ids"},
		{"two ids", map[string]any{"account_ids": []int64{resetDeviceID, resetNoTokenID}}, 400, "invalid_argument", "account_ids"},
		{"zero id", map[string]any{"account_ids": []int64{0}}, 400, "invalid_argument", "account_ids"},
		{"invalid json", "{", 400, "invalid_argument", "body"},
		{"no token", map[string]any{"account_ids": []int64{resetNoTokenID}}, 409, "not_authorized", ""},
		{"unknown account", map[string]any{"account_ids": []int64{404}}, 404, "account_not_found", ""},
	} {
		r := e.consume(tc.body)
		eb := decodeError(t, r)
		if r.GetStatus() != tc.wantStatus || eb.Error.Code != tc.wantCode {
			t.Errorf("%s: %d %s, want %d %s", tc.name, r.GetStatus(), r.GetBody(), tc.wantStatus, tc.wantCode)
		}
		if tc.wantField != "" && (len(eb.Error.Details.Fields) != 1 || eb.Error.Details.Fields[0].Field != tc.wantField) {
			t.Errorf("%s: fields = %+v", tc.name, eb.Error.Details.Fields)
		}
	}
	if n := len(e.client.requests()); n != 0 {
		t.Errorf("sent %d requests for refused consumes", n)
	}
}

func TestResetErrorsNeverEchoTheToken(t *testing.T) {
	e := newResetEnv(t)
	e.backend = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"detail":"bad header `+r.Header.Get("Authorization")+`"}`)
	}
	for _, r := range []*pluginv1.HTTPResponse{
		e.consume(map[string]any{"account_ids": []int64{resetDeviceID}}),
		e.h.Do("POST", "/reset-credits/list", nil, map[string]any{"account_id": resetDeviceID}),
	} {
		msg := decodeError(t, r).Error.Message
		if r.GetStatus() != 502 || !strings.Contains(msg, "status 502") || !strings.Contains(strings.ToLower(msg), "[redacted]") || strings.Contains(string(r.GetBody()), resetToken) {
			t.Errorf("answer = %d %s", r.GetStatus(), r.GetBody())
		}
	}
}

func TestResetHostCallFailure(t *testing.T) {
	e := newResetEnv(t)
	// A host failure is 503 with the host's reason.
	for _, err := range []error{status.Error(codes.Unimplemented, "unknown method"), status.Error(codes.Unavailable, "core busy")} {
		e.client.sendErr = err
		r := e.h.Do("POST", "/reset-credits/list", nil, map[string]any{"account_id": resetDeviceID})
		if msg := decodeError(t, r).Error.Message; r.GetStatus() != 503 || !strings.Contains(msg, status.Convert(err).Message()) {
			t.Errorf("list = %d %s", r.GetStatus(), r.GetBody())
		}
	}
}

func TestParseResetCreditsRejectsNonJSON(t *testing.T) {
	if _, err := parseResetCredits([]byte(`<html>`)); err == nil {
		t.Fatal("want an error")
	}
	got, err := parseResetCredits([]byte(`{}`))
	if err != nil || got.AvailableCount != 0 || got.Credits == nil || len(got.Credits) != 0 {
		t.Fatalf("empty = %+v %v", got, err)
	}
}

func TestParseResetCreditsCountsAvailableWithoutCount(t *testing.T) {
	got, err := parseResetCredits([]byte(`{"credits":[{"id":"a","status":"available"},{"id":"b","status":"redeemed"},{"id":"c","status":"available"}]}`))
	if err != nil || got.AvailableCount != 2 {
		t.Fatalf("got %+v %v, want 2 available", got, err)
	}
	got, _ = parseResetCredits([]byte(`{"available_count":5,"credits":[]}`))
	if got.AvailableCount != 5 {
		t.Fatalf("explicit count = %d, want 5", got.AvailableCount)
	}
}

// The account after a reset: the usage query decides (back under every
// limit lifts the used-up-window block, a window still used up keeps it);
// without a fresh reading the reset lifts that block itself. Another
// reason's disable (a revoked token) stays either way, and
// account_restored says whether the account is active.
func TestResetConsumeLiftsOnlyTheUsageLimit(t *testing.T) {
	const (
		limited = usageLimitReason + " until 2026-12-07T10:00:00Z (primary window reset)"
		revoked = "upstream rejected the access token (401): token_revoked"
		weekly  = `{"rate_limit":{"allowed":false,"limit_reached":true,"primary_window":{"used_percent":0,"limit_window_seconds":18000,"reset_at":1800018000},"secondary_window":{"used_percent":100,"limit_window_seconds":604800,"reset_at":1800600000}}}`
	)
	for _, tc := range []struct {
		name, reason, usage string
		usageStatus         int
		want                string
		clears              int
	}{
		{"recovered", limited, resetUsage, 0, "active", 1},
		// The reading's CLEAR leaves the token's disable; the usage is read again each retry.
		{"revoked token", revoked, resetUsage, 0, "auto_disabled", 3},
		{"weekly still full", limited, weekly, 0, "auto_disabled", 0},
		{"no reading, usage limit", limited, `{}`, http.StatusServiceUnavailable, "active", 1},
		{"no reading, spend limit", "Codex spend limit reached until 2026-12-08T10:00:00Z (default)", `{}`, http.StatusServiceUnavailable, "active", 1},
		{"no reading, revoked token", revoked, `{}`, http.StatusServiceUnavailable, "auto_disabled", 1},
		{"no reading, workspace 403", "workspace has no Codex access / 账号所在工作区无 Codex 权限: upstream 403", `{}`, http.StatusServiceUnavailable, "auto_disabled", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newResetEnv(t)
			e.client.status, e.client.reason = "auto_disabled", tc.reason
			e.usage, e.usageStatus = tc.usage, tc.usageStatus
			e.consumeAnswer(200, `{"code":"reset","windows_reset":1}`)
			r := e.consume(map[string]any{"account_ids": []int64{resetDeviceID}})
			if r.GetStatus() != 200 {
				t.Fatalf("consume = %d %s", r.GetStatus(), r.GetBody())
			}
			var got ResetConsumeResponse
			mustData(t, r.GetBody(), &got)
			if got.AccountRestored != (tc.want == "active") || got.UsageRefreshed != (tc.usageStatus == 0) {
				t.Errorf("answer = %+v", got)
			}
			clears := e.client.clearCalls()
			if len(clears) != tc.clears {
				t.Errorf("clears = %v", clears)
			}
			for _, c := range clears {
				if c.GetState().GetClearReasonPrefix() != AutoLimitClearPrefix {
					t.Errorf("clear without the auto-limit prefix: %v", c)
				}
			}
			if e.client.status != tc.want {
				t.Errorf("status after the reset = %s, want %s", e.client.status, tc.want)
			}
		})
	}
}
