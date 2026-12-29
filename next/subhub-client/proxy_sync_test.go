package subhubclient

import (
	"errors"
	"strings"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

type proxySync struct {
	*Syncer
	h      *fakeHost
	status int
}

func newProxySync(t *testing.T) *proxySync {
	t.Helper()
	h := newFakeHost()
	h.accounts[1] = testAccount()
	p := &proxySync{Syncer: newTestSyncer(h), h: h, status: 422}
	p.Issues = NewAccountIssueStore(h.fn(), "")
	h.hub = func(*pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		return answer(p.status, errorBody("invalid_proxy", "bad http://u:pass@p:80 for gkh_adm_1 gkh_ak_1"))
	}
	return p
}

func (p *proxySync) event(t *testing.T, fields ...string) error {
	t.Helper()
	_, err := p.ProcessEvents(t.Context(), []*pluginv1.Event{event(1, EventAccountUpdated, 1, fields...)})
	return err
}

func (p *proxySync) code(t *testing.T) string {
	t.Helper()
	issue, _, err := NewAccountIssueStore(p.h.fn(), "").GetIssue(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	return issue.Code
}

func TestSyncerTakesAccountWithRefusedProxyOutOfUse(t *testing.T) {
	p := newProxySync(t)
	if err := p.event(t, "proxy_id"); err != nil {
		t.Fatalf("a refusal holds up the events: %v", err)
	}
	issue, _, _ := p.Issues.GetIssue(t.Context(), 1)
	if issue.Code != CodeProxySyncRejected || !strings.HasPrefix(issue.Message, "Hub rejected proxy update / 远端 Hub 拒绝代理更新: HTTP ") || !strings.Contains(issue.Message, "422") {
		t.Fatalf("issue %+v", issue)
	}
	if len(p.h.states) != 1 {
		t.Fatalf("states %v", p.h.states)
	}
	st := p.h.states[0].GetState()
	if st.GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE || st.GetDurationSeconds() != 30*24*3600 || !strings.HasPrefix(st.GetReason(), ReasonProxySyncRejected) {
		t.Errorf("state %v", st)
	}
	for _, text := range []string{issue.Message, st.GetReason(), p.h.logs.String()} {
		for _, secret := range []string{"pass@", "gkh_adm_1", "gkh_ak_1"} {
			if strings.Contains(text, secret) {
				t.Errorf("%s in %s", secret, text)
			}
		}
	}

	// A change of the name alone settles nothing.
	p.status = 200
	if err := p.event(t, "name"); err != nil || p.code(t) != CodeProxySyncRejected {
		t.Fatalf("after a name change: %q, %v", p.code(t), err)
	}
	// The next proxy is taken; the account stays disabled for another reason.
	p.h.status = "disabled"
	if err := p.event(t, "proxy"); err != nil || p.code(t) != "" {
		t.Fatalf("after another proxy: %q, %v", p.code(t), err)
	}
	st = p.h.states[len(p.h.states)-1].GetState()
	if len(p.h.states) != 2 || st.GetAction() != pluginv1.AccountAutomaticState_ACTION_CLEAR || st.GetClearReasonPrefix() != ReasonProxySyncRejected {
		t.Errorf("states %v", p.h.states)
	}
}

func TestSyncerProxyRefusals(t *testing.T) {
	for st, want := range map[int]string{400: CodeProxySyncRejected, 403: CodeProxySyncRejected, 409: CodeProxySyncRejected,
		404: "", 408: "", 429: "", 502: "", 200: ""} {
		p := newProxySync(t)
		p.status = st
		if err := p.event(t, "proxy"); (err != nil) != (st == 408 || st == 429 || st == 502) || p.code(t) != want {
			t.Errorf("%d: issue %q, %v", st, p.code(t), err)
		}
	}
	// Removing the proxy, and moving to another hub account, count as well.
	p := newProxySync(t)
	p.h.accounts[1].Proxy = nil
	if err := p.event(t, "proxy"); err != nil || p.code(t) != CodeProxySyncRejected {
		t.Errorf("clear: %q, %v", p.code(t), err)
	}
	p = newProxySync(t)
	if err := p.event(t, "credentials"); err != nil || p.code(t) != CodeProxySyncRejected {
		t.Errorf("credentials: %q, %v", p.code(t), err)
	}
	p = newProxySync(t)
	if err := p.event(t, "name"); err != nil || p.code(t) != "" {
		t.Errorf("name: %q, %v", p.code(t), err)
	}
	p.Issues = nil
	if err := p.event(t, "proxy"); err != nil {
		t.Error(err)
	}
}

// Accepting a proxy lifts what a refused one did and nothing else.
func TestSyncerAcceptedProxyKeepsOtherIssues(t *testing.T) {
	p := newProxySync(t)
	p.status = 200
	for _, code := range []string{CodeAccountBanned, CodeVerificationRequired} {
		if err := p.Issues.SaveIssue(t.Context(), 1, AccountIssue{Code: code}); err != nil {
			t.Fatal(err)
		}
		if err := p.event(t, "proxy"); err != nil || p.code(t) != code || len(p.h.states) != 0 {
			t.Errorf("%s: %q, %v, %v", code, p.code(t), p.h.states, err)
		}
	}
}

// The refusal was seen by another node after this one had read "none".
func TestSyncerAcceptsProxyRefusedElsewhere(t *testing.T) {
	p := newProxySync(t)
	if _, ok, _ := p.Issues.GetIssue(t.Context(), 1); ok {
		t.Fatal("an issue already")
	}
	if err := NewAccountIssueStore(p.h.fn(), "").SaveIssue(t.Context(), 1, AccountIssue{Code: CodeProxySyncRejected}); err != nil {
		t.Fatal(err)
	}
	p.status = 200
	if err := p.event(t, "proxy"); err != nil || p.code(t) != "" {
		t.Errorf("%q, %v", p.code(t), err)
	}
}

func TestSyncerProxyRefusalIsNotLost(t *testing.T) {
	p := newProxySync(t)
	p.h.stateErr = errors.New("no")
	if err := p.event(t, "proxy"); err != nil || p.code(t) != CodeProxySyncRejected {
		t.Fatalf("%q, %v", p.code(t), err)
	}
	p.status = 200
	if err := p.event(t, "proxy"); err == nil || p.code(t) != CodeProxySyncRejected {
		t.Fatalf("a failed restore is not tried again: %q, %v", p.code(t), err)
	}
	// Neither another verdict, nor a restore for another reason, nor new
	// credentials end it.
	p.h.stateErr = nil
	c := &Classifier{Identity: newID, Issues: p.Issues}
	in := classifyRequest(403, errorBody(CodeAccountBanned, "tos"), nil)
	in.Account.Id = 1
	c.Classify(t.Context(), in, testNow)
	if _, err := p.Issues.ClearIssueAndRestore(t.Context(), 1, ReasonAccountBanned); err != nil {
		t.Fatal(err)
	}
	if err := p.Issues.DeleteUpstreamIssue(t.Context(), 1); err != nil || p.code(t) != CodeProxySyncRejected {
		t.Fatalf("%q, %v", p.code(t), err)
	}
	if err := p.Issues.DeleteIssue(t.Context(), 1); err != nil || p.code(t) != "" {
		t.Fatalf("%q, %v", p.code(t), err)
	}
}

// A management key the hub no longer takes refuses the proxy as well, and the
// issue says so. The account's own key is not in the plugin settings.
func TestSyncerProxyRefusalNamesTheManagementKey(t *testing.T) {
	for _, tc := range []struct {
		status int
		admin  string
		want   string
	}{
		{401, "gkh_adm_1", proxyIssueAdminKeyText + "HTTP 401: "},
		{403, "gkh_adm_1", proxyIssueAdminKeyText + "HTTP 403: "},
		{422, "gkh_adm_1", proxyIssueText + "HTTP 422: "},
		{401, "", proxyIssueText + "HTTP 401: "},
	} {
		p := newProxySync(t)
		p.status = tc.status
		p.Connection = func() (string, string) { return testHub, tc.admin }
		if err := p.event(t, "proxy"); err != nil {
			t.Fatal(err)
		}
		issue, _, _ := p.Issues.GetIssue(t.Context(), 1)
		if issue.Code != CodeProxySyncRejected || !strings.HasPrefix(issue.Message, tc.want) || len(p.h.states) != 1 {
			t.Errorf("%d with key %q: issue %+v, states %v", tc.status, tc.admin, issue, p.h.states)
		}
	}
}

// A proxy that is there but incomplete is not sent, and the log says so.
func TestSyncerWarnsOfAnIncompleteProxy(t *testing.T) {
	const warning = "account proxy not sent to the hub"
	for _, tc := range []struct {
		field  string
		change func(*pluginv1.Account)
		warned bool
	}{
		{"proxy", func(a *pluginv1.Account) { a.Proxy.Port = 0 }, true},
		{"credentials", func(a *pluginv1.Account) { a.Proxy.Host = " " }, true},
		{"name", func(a *pluginv1.Account) { a.Proxy.Port = 0 }, false},
		{"proxy", func(a *pluginv1.Account) { a.Proxy = nil }, false},
		{"proxy", func(*pluginv1.Account) {}, false},
	} {
		p := newProxySync(t)
		p.status = 200
		tc.change(p.h.accounts[1])
		if err := p.event(t, tc.field); err != nil {
			t.Fatal(err)
		}
		logs := p.h.logs.String()
		if strings.Contains(logs, warning) != tc.warned || strings.Contains(logs, "pass") {
			t.Errorf("%s of %v: logs %s", tc.field, p.h.accounts[1].GetProxy().GetHost(), logs)
		}
	}
}
