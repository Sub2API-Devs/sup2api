package subhubclient

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

const (
	startPath, pollPath = "/api/v1/oauth/start", "/api/v1/oauth/poll"
	flowName            = "test"
)

// thinPlugin is a plugin made of nothing but the shared client.
type thinPlugin struct {
	*pluginsdk.Router
	*Client
}

func (p *thinPlugin) Init(_ context.Context, h pluginsdk.Host) error {
	p.SetHost(h)
	return nil
}

type clientTest struct {
	*Client
	h     *pluginsdktest.Harness
	hub   func(method, path, bearer string, body map[string]any) (int, string)
	calls []string
	more  func(context.Context, []int64) map[int64]AccountIssue
	last  string // the data of the last answer
}

func newClientTest(t *testing.T, flow AuthFlow) *clientTest {
	t.Helper()
	ct := &clientTest{Client: NewClient(ClientConfig{
		Identity:   newID,
		Connection: func() (string, string) { return testHub + "/", "gkh_adm_1" },
		KnownType:  func(typ string) bool { return typ == "known" },
	})}
	flow.Client = ct.Client
	r := pluginsdk.NewRouter()
	r.Handle("POST", "/start", func(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
		var in AuthTarget
		_ = json.Unmarshal(req.GetBody(), &in)
		c, bad := flow.Begin(ctx, req, in, map[string]any{}, AuthSession{})
		if bad != nil {
			return bad, nil
		}
		if _, bad := c.Post(ctx, startPath); bad != nil {
			return bad, nil
		}
		return pluginsdk.DataResponse(nil), c.saveErr(ctx, req)
	})
	r.Handle("POST", "/poll", func(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
		var in AuthTarget
		_ = json.Unmarshal(req.GetBody(), &in)
		s, bad := flow.Session(ctx, req, flowName, "s1", in.AccountID)
		if bad != nil {
			return bad, nil
		}
		c, bad := flow.Begin(ctx, req, in, map[string]any{}, s)
		if bad != nil {
			return bad, nil
		}
		_, pending, bad := c.Poll(ctx, pollPath, "s1")
		if bad == nil && !pending {
			flow.End(ctx, s)
		}
		return cmpAnswer(bad, map[string]bool{"pending": pending}), nil
	})
	r.Handle("POST", "/verify", func(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
		return ct.HandleKeyVerify(ctx, req, "", func(self AccountSelf, key string) any {
			return map[string]any{"id": self.RemoteAccountID, "key": key}
		})
	})
	r.Handle("POST", "/fetch", func(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
		var in AuthTarget
		_ = json.Unmarshal(req.GetBody(), &in)
		_, bad := ct.FetchAccount(ctx, req, manifest.AccountsRead, in.AccountID)
		return cmpAnswer(bad, nil), nil
	})
	r.Handle("POST", ProxyTestRoutePath, ct.HandleProxyTest)
	r.Handle("POST", IssueSummaryRoutePath, func(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
		return ct.HandleIssueSummary(ctx, req, ct.more)
	})
	const m = `{"apiVersion": 1, "key": "grok_build", "version": "0.1.0", "publisher": "test", "runtime": "grpc",
		"ui": {"settings": {"entry": "ui/iframe/index.html", "upstreamFields": ["hub_base_url"]}}}`
	ct.h = pluginsdktest.Start(t, &thinPlugin{Router: r, Client: ct.Client}, pluginsdktest.Options{Manifest: []byte(m), Config: map[string]any{"hub_base_url": testHub}})
	ct.h.Host.Accounts = map[int64]*pluginv1.Account{
		1: {Id: 1, Type: "known", CredentialsJson: `{"account_api_key":"gkh_ak_1","remote_account_id":5}`},
		2: {Id: 2, Type: "other", CredentialsJson: `{}`},
		3: {Id: 3, Type: "known", CredentialsJson: `{}`},
	}
	ct.h.Host.AccountScope = func(user int64, _ string, _ []int64) (bool, []int64, error) {
		return user == 1, nil, nil
	}
	ct.h.Host.ProxyTickets = map[string]*pluginv1.AccountProxy{"direct": nil, "proxied": {Protocol: "http", Host: "p", Port: 80, Username: "u", Password: "hidden"}}
	ct.h.Host.SendPluginRequestFunc = func(_ context.Context, in *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		ct.calls = append(ct.calls, sent(in))
		var body map[string]any
		_ = json.Unmarshal(in.GetBody(), &body)
		return answer(ct.hub(in.GetMethod(), strings.TrimPrefix(in.GetUrl(), testHub), strings.TrimPrefix(in.GetHeaders()["Authorization"], "Bearer "), body))
	}
	return ct
}

func (c *AuthCall) saveErr(ctx context.Context, req *pluginv1.HTTPRequest) error {
	if bad := c.SaveSession(ctx, req, flowName, "s1", time.Minute); bad != nil {
		return errNoOAuthCode
	}
	return nil
}

func cmpAnswer(bad *pluginv1.HTTPResponse, data any) *pluginv1.HTTPResponse {
	if bad != nil {
		return bad
	}
	return pluginsdk.DataResponse(data)
}

// post answers with the status and the code of an error.
func (ct *clientTest) post(t *testing.T, user int64, path, ticket, body string) (int, string) {
	t.Helper()
	ct.calls = nil
	req := consoleRequest(body)
	req.Path, req.RoutePath, req.Caller.UserId = path, path, user
	if ticket != "" {
		req.Headers = map[string]*pluginv1.HeaderValues{HeaderProxyTicket: {Values: []string{ticket}}}
	}
	defer ct.h.Host.Serve(user)()
	call := ct.h.Host.BeginRoute()
	defer call.End()
	req.ExecutionToken = call.Token()
	r, err := ct.h.HTTP.HandleHTTP(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(r.GetBody()), "hidden") {
		t.Errorf("%s shows a secret: %s", path, r.GetBody())
	}
	ct.last = string(UnwrapData(r.GetBody()))
	code, _ := ExtractError(r.GetBody())
	return int(r.GetStatus()), code
}

func always(status int, body string) func(string, string, string, map[string]any) (int, string) {
	return func(string, string, string, map[string]any) (int, string) { return status, body }
}

func TestAuthFlowNamesTheAccount(t *testing.T) {
	const post = "POST " + startPath + " "
	for name, tc := range map[string]struct {
		flow         AuthFlow
		user         int64
		ticket, body string
		status       int
		code         string
		sent         []string
	}{
		"new":                {body: `{}`, status: 200, sent: []string{post + `{}`}},
		"new, proxied":       {ticket: "proxied", body: `{}`, status: 200, sent: []string{post + `{"proxy_url":"http://u:hidden@p:80"}`}},
		"new, direct":        {ticket: "direct", body: `{}`, status: 200, sent: []string{post + `{}`}},
		"saved":              {body: `{"account_id":1}`, status: 200, sent: []string{post + `{"account_api_key":"gkh_ak_1","account_id":5}`}},
		"saved, direct":      {ticket: "direct", body: `{"account_id":1}`, status: 200, sent: []string{post + `{"account_api_key":"gkh_ak_1","account_id":5,"clear_proxy":true}`}},
		"saved, masked key":  {body: `{"account_id":1,"account_api_key":"******"}`, status: 200, sent: []string{post + `{"account_api_key":"gkh_ak_1","account_id":5}`}},
		"saved, other key":   {body: `{"account_id":1,"account_api_key":"gkh_ak_9","remote_account_id":77}`, status: 200, sent: []string{post + `{"account_api_key":"gkh_ak_9"}`}},
		"two id names":       {flow: AuthFlow{RemoteIDFields: []string{"a", "b"}}, body: `{"account_id":1}`, status: 200, sent: []string{post + `{"a":5,"account_api_key":"gkh_ak_1","b":5}`}},
		"draft":              {body: `{"account_api_key":"gkh_ak_9","remote_account_id":77}`, status: 200, sent: []string{post + `{"account_api_key":"gkh_ak_9"}`}},
		"id without a key":   {body: `{"remote_account_id":77}`, status: 403, code: CodeAccountKeyRequired},
		"management key":     {body: `{"account_api_key":"gkh_adm_1"}`, status: 400, code: "invalid_argument"},
		"raw proxy":          {body: `{"proxy_url":"http://u:hidden@p:80"}`, status: 400, code: "proxy_ticket_required"},
		"ticket in the body": {body: `{"proxy_ticket":"proxied"}`, status: 400, code: "proxy_ticket_required"},
		"unknown ticket":     {ticket: "old", body: `{}`, status: 400, code: "invalid_proxy_ticket"},
		"not the caller's":   {user: 2, body: `{"account_id":1,"account_api_key":"gkh_ak_9"}`, status: 404, code: "not_found"},
		"not the plugin's":   {body: `{"account_id":2}`, status: 404, code: CodeAccountNotFound},
		"detached": {flow: AuthFlow{ByID: true, Detached: func(c *AuthCall) { c.Payload[upsertField] = true }}, ticket: "direct", body: `{"account_id":3}`, status: 200,
			sent: []string{post + `{"clear_proxy":true,"upsert_by_identity":true}`}},
	} {
		t.Run(name, func(t *testing.T) {
			ct := newClientTest(t, tc.flow)
			ct.hub = always(200, `{"data":{}}`)
			status, code := ct.post(t, max(tc.user, 1), "/start", tc.ticket, tc.body)
			if status != tc.status || code != tc.code || !slices.Equal(ct.calls, tc.sent) {
				t.Errorf("%d %s, sent %q", status, code, ct.calls)
			}
		})
	}
}

// The hub may have a new key for the account, or no longer have it at all.
func TestAuthFlowDropsWhatTheHubForgot(t *testing.T) {
	for name, tc := range map[string]struct {
		byID, known bool // the hub takes the id alone; it knows the id
		start, poll []string
	}{
		"key replaced": {true, true, []string{`{"account_api_key":"gkh_ak_1","account_id":5}`, `{"account_id":5}`}, []string{`{"account_id":5}`}},
		"deleted":      {true, false, []string{`{"account_api_key":"gkh_ak_1","account_id":5}`, `{"account_id":5}`, `{}`}, []string{`{}`}},
		"by key only":  {false, true, []string{`{"account_api_key":"gkh_ak_1","account_id":5}`, `{}`}, []string{`{}`}},
	} {
		t.Run(name, func(t *testing.T) {
			ct := newClientTest(t, AuthFlow{ByID: tc.byID})
			ct.hub = func(_, _, _ string, body map[string]any) (int, string) {
				if body["account_api_key"] != nil || body["account_id"] != nil && !tc.known {
					return 404, errorBody(CodeAccountNotFound, "gone")
				}
				return 200, `{"data":{}}`
			}
			check := func(route, path string, want []string) {
				t.Helper()
				if status, code := ct.post(t, 1, route, "", `{"account_id":1}`); status != 200 {
					t.Fatalf("%s = %d %s", route, status, code)
				}
				var bodies []string
				for _, c := range ct.calls {
					bodies = append(bodies, strings.TrimPrefix(c, "POST "+path+" "))
				}
				if !slices.Equal(bodies, want) {
					t.Errorf("%s sent %q, want %q", route, bodies, want)
				}
			}
			check("/start", startPath, tc.start)
			check("/poll", pollPath, tc.poll)
		})
	}
}

func TestAuthFlowPolls(t *testing.T) {
	ct := newClientTest(t, AuthFlow{})
	ct.hub = always(200, `{"data":{}}`)
	if status, code := ct.post(t, 1, "/poll", "", `{}`); status != 404 {
		t.Fatalf("a session nobody started: %d %s", status, code)
	}
	if status, code := ct.post(t, 1, "/start", "", `{}`); status != 200 {
		t.Fatalf("start: %d %s", status, code)
	}
	if status, _ := ct.post(t, 2, "/poll", "", `{}`); status != 403 {
		t.Errorf("another user's session: %d", status)
	}
	if status, _ := ct.post(t, 1, "/poll", "", `{"account_id":1}`); status != 403 {
		t.Errorf("another account's session: %d", status)
	}
	name := PollLockName("s1")
	if a, err := ct.h.Host.LockAcquire(t.Context(), &pluginv1.LockAcquireRequest{Name: name, TtlMs: 60_000, Token: "another-node-holds-it"}); err != nil || !a.GetAcquired() {
		t.Fatal(a, err)
	}
	if status, _ := ct.post(t, 1, "/poll", "", `{}`); status != 200 || len(ct.calls) != 0 {
		t.Errorf("while another node polls: %d, sent %q", status, ct.calls)
	}
	if _, err := ct.h.Host.LockRelease(t.Context(), &pluginv1.LockReleaseRequest{Name: name, Token: "another-node-holds-it"}); err != nil {
		t.Fatal(err)
	}
	// The hub is away: the session goes on.
	ct.hub = always(503, errorBody("down", "down"))
	if status, _ := ct.post(t, 1, "/poll", "", `{}`); status != 200 || len(ct.calls) != 1 || ct.h.Host.Locks.Held(name) {
		t.Errorf("hub away: %d, sent %q", status, ct.calls)
	}
	ct.hub = always(200, `{"data":{}}`)
	if status, code := ct.post(t, 1, "/poll", "", `{}`); status != 200 {
		t.Errorf("done: %d %s", status, code)
	}
	if status, _ := ct.post(t, 1, "/poll", "", `{}`); status != 404 {
		t.Errorf("a finished session is left: %d", status)
	}
}

func TestHandleKeyVerifyOnlyReads(t *testing.T) {
	ct := newClientTest(t, AuthFlow{})
	ct.hub = func(_, _, bearer string, _ map[string]any) (int, string) {
		switch bearer {
		case "gkh_ak_9":
			return 200, `{"data":{"account":{"id":9}}}`
		case "gkh_ak_odd":
			return 200, `{"data":{}}`
		}
		return 401, errorBody("no", "hidden")
	}
	for _, tc := range []struct {
		user   int64
		body   string
		status int
		code   string
		asked  int
	}{
		{1, `{"account_api_key":" gkh_ak_9 ","account_id":1}`, 200, "", 1},
		{1, `{"account_api_key":"gkh_ak_odd"}`, 502, "upstream_error", 1},
		{1, `{"account_api_key":"gkh_ak_old"}`, 400, "invalid_account_key", 1},
		{1, `{"account_api_key":"******","account_id":1}`, 400, "invalid_argument", 0},
		{1, `{"account_api_key":"a b"}`, 400, "invalid_argument", 0},
		{1, `{"account_api_key":"gkh_adm_1"}`, 400, "invalid_argument", 0},
		{1, `{`, 400, "invalid_argument", 0},
		{2, `{"account_api_key":"gkh_ak_9","account_id":1}`, 404, "not_found", 0},
	} {
		if status, code := ct.post(t, tc.user, "/verify", "", tc.body); status != tc.status || code != tc.code || len(ct.calls) != tc.asked {
			t.Errorf("%s: %d %s, sent %q", tc.body, status, code, ct.calls)
		}
	}
	if b, _ := ct.Bindings.LoadMany(t.Context(), []int64{1}); len(b) != 0 {
		t.Errorf("an account that was not saved is bound: %v", b)
	}
}

// scopelessHost is a host whose client is missing.
type scopelessHost struct{ pluginsdk.Host }

func (scopelessHost) Client() pluginv1.HostServiceClient { return nil }

func TestFetchAccountFailsClosed(t *testing.T) {
	ct := newClientTest(t, AuthFlow{})
	for _, tc := range []struct {
		user   int64
		body   string
		status int
	}{
		{1, `{"account_id":1}`, 200}, {1, `{}`, 400}, {1, `{"account_id":2}`, 404}, {1, `{"account_id":4}`, 404}, {2, `{"account_id":1}`, 404},
	} {
		if status, code := ct.post(t, tc.user, "/fetch", "", tc.body); status != tc.status {
			t.Errorf("user %d %s: %d %s", tc.user, tc.body, status, code)
		}
	}
	ct.SetHost(scopelessHost{ct.Host()})
	if _, bad := ct.FetchAccount(t.Context(), consoleRequest(``), manifest.AccountsRead, 1); bad.GetStatus() != http.StatusServiceUnavailable {
		t.Errorf("a host that cannot tell: %v", bad)
	}
	c := NewClient(ClientConfig{Identity: newID, Connection: func() (string, string) { return "", "" }})
	if _, bad := c.FetchAccount(t.Context(), consoleRequest(``), manifest.AccountsRead, 1); bad.GetStatus() != http.StatusServiceUnavailable {
		t.Errorf("before Init: %v", bad)
	}
	if bad := c.SignedIn(&pluginv1.HTTPRequest{}); bad.GetStatus() != http.StatusUnauthorized {
		t.Errorf("without a user: %v", bad)
	}
	if _, _, bad := c.ManagedHub(); bad == nil {
		t.Error("managed a hub that is not configured")
	}
}

// New credentials end what the former ones ran into, but neither a used-up
// quota nor a refused proxy.
func TestClientAfterNewCredentials(t *testing.T) {
	for status, lifts := range map[string]bool{"auto_disabled": true, "disabled": false, "active": false} {
		h := newFakeHost()
		h.hub = func(*pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
			return answer(200, `{"data":{"account_id":5}}`)
		}
		acc := testAccount()
		acc.Properties = &pluginv1.AccountProperties{Status: status}
		h.accounts[1] = acc
		var seen []string
		c := NewClient(ClientConfig{
			Identity: newID, Connection: func() (string, string) { return testHub, "gkh_adm_1" },
			CredentialReasons: []string{"Platform reason"},
			AfterEvent:        func(_ context.Context, e AccountEvent) { seen = append(seen, e.Type) },
		})
		c.SetHost(h)
		if err := c.Issues.SaveIssue(t.Context(), 1, AccountIssue{Code: CodeAccountBanned}); err != nil {
			t.Fatal(err)
		}
		r, err := c.OnEvents(t.Context(), []*pluginv1.Event{event(1, EventAccountUpdated, 1, "credentials"), event(2, EventAccountUpdated, 1, "name")})
		if err != nil || r.GetAckedThroughId() != 2 || len(seen) != 2 {
			t.Fatalf("OnEvents = %v, %v; seen %q", r, err, seen)
		}
		if _, left, _ := c.Issues.GetIssue(t.Context(), 1); left {
			t.Errorf("%s: the ban of the former account is left", status)
		}
		var prefixes []string
		for _, s := range h.states {
			prefixes = append(prefixes, s.GetState().GetClearReasonPrefix())
		}
		if slices.Contains(prefixes, "Platform reason") != lifts || slices.Contains(prefixes, ReasonAccountBanned) != lifts ||
			slices.Contains(prefixes, ReasonAccountQuota) || slices.Contains(prefixes, ReasonProxySyncRejected) {
			t.Errorf("%s: lifted %q", status, prefixes)
		}
	}
}

func TestClientAnswersPartOfTheEvents(t *testing.T) {
	h := newFakeHost()
	h.accounts[1] = testAccount()
	down := false
	h.hub = func(*pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if down {
			return answer(502, errorBody("bad_gateway", "gkh_adm_1 is down"))
		}
		down = true
		return answer(200, `{"data":{}}`)
	}
	c := NewClient(ClientConfig{Identity: newID, Connection: func() (string, string) { return testHub, "gkh_adm_1" }})
	c.SetHost(h)
	events := []*pluginv1.Event{event(1, EventAccountUpdated, 1, "name"), event(2, EventAccountUpdated, 1, "name")}
	if r, err := c.OnEvents(t.Context(), events); err != nil || r.GetAckedThroughId() != 1 {
		t.Errorf("part: %v, %v", r, err)
	}
	r, err := c.OnEvents(t.Context(), events[1:])
	if err == nil || r != nil || strings.Contains(err.Error()+h.logs.String(), "gkh_adm_1") {
		t.Errorf("none: %v, %v", r, err)
	}
}

func TestRemoteAccount(t *testing.T) {
	for name, tc := range map[string]struct {
		creds, adminKey string
		byID            int
		want            []string
	}{
		"by id":        {`{"account_api_key":"gkh_ak_1","remote_account_id":5}`, "gkh_adm_1", 200, []string{"GET /api/v1/accounts/5"}},
		"id unknown":   {`{"account_api_key":"gkh_ak_1","remote_account_id":5}`, "gkh_adm_1", 404, []string{"GET /api/v1/accounts/5", "GET " + HubAccountInfoPath}},
		"another key":  {`{"account_api_key":"gkh_ak_1","remote_account_id":5}`, "gkh_adm_1", 409, []string{"GET /api/v1/accounts/5"}},
		"no admin key": {`{"account_api_key":"gkh_ak_1","remote_account_id":5}`, "", 200, []string{"GET " + HubAccountInfoPath}},
		"nothing":      {`{}`, "gkh_adm_1", 200, nil},
	} {
		h := newFakeHost()
		h.hub = func(r *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
			if strings.HasSuffix(r.GetUrl(), "/5") {
				return answer(tc.byID, `{}`)
			}
			return answer(200, `{}`)
		}
		c := NewClient(ClientConfig{Identity: newID, Connection: func() (string, string) { return testHub, tc.adminKey }})
		c.SetHost(h)
		_, asked, err := c.RemoteAccount(t.Context(), &pluginv1.Account{Id: 1, CredentialsJson: tc.creds})
		if err != nil || asked != (tc.want != nil) || !slices.Equal(h.sent(), tc.want) {
			t.Errorf("%s: asked %v, sent %q, %v", name, asked, h.sent(), err)
		}
	}
}

func TestHandleIssueSummary(t *testing.T) {
	ct := newClientTest(t, AuthFlow{})
	many, _ := json.Marshal(AccountBatchRequest{AccountIDs: make([]int64, manifest.MaxAccountBatch+1)})
	for _, tc := range []struct {
		user   int64
		body   string
		status int
	}{
		{1, `{}`, 200}, {1, `{"account_ids":[0,-1]}`, 200}, {1, `{`, 400}, {1, string(many), 400}, {2, `{"account_ids":[1]}`, 404},
	} {
		if status, code := ct.post(t, tc.user, IssueSummaryRoutePath, "", tc.body); status != tc.status || status == 200 && ct.last != `{"accounts":{}}` {
			t.Errorf("user %d %.40s: %d %s %s", tc.user, tc.body, status, code, ct.last)
		}
	}
	for id, issue := range map[int64]AccountIssue{
		1: {Code: CodeAccountBanned, Message: "m", AppealURL: "https://a.test/", DetectedAtUnix: 5}, 3: {Code: CodeProxySyncRejected, DetectedAtUnix: 6},
	} {
		if err := ct.Issues.SaveIssue(t.Context(), id, issue); err != nil {
			t.Fatal(err)
		}
	}
	const stored = `{"accounts":{"1":{"code":"account_banned","message":"m","appeal_url":"https://a.test/","detected_at_unix":5},"3":{"code":"proxy_sync_rejected","detected_at_unix":6}`
	if ct.post(t, 1, IssueSummaryRoutePath, "", `{"account_ids":[1,3,1,4]}`); ct.last != stored+`}}` {
		t.Errorf("issues %s", ct.last)
	}
	var asked []int64
	ct.more = func(_ context.Context, ids []int64) map[int64]AccountIssue {
		asked = ids
		return map[int64]AccountIssue{4: {Code: CodeVerificationRequired}}
	}
	if ct.post(t, 1, IssueSummaryRoutePath, "", `{"account_ids":[1,3,4]}`); ct.last != stored+`,"4":{"code":"verification_required"}}}` || !slices.Equal(asked, []int64{4}) {
		t.Errorf("with those from elsewhere: %s, asked for %v", ct.last, asked)
	}
}
