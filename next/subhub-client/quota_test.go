package subhubclient

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestMergeWindows(t *testing.T) {
	got := MergeWindows([]*pluginv1.QuotaWindow{
		{Key: "5h", UtilizationUnknown: true}, {Key: "5h", Utilization: 20, ResetsAtUnix: 9}, {Key: "5h", Utilization: 10, ResetsAtUnix: 99},
		{Key: "x", Utilization: 5, ResetsAtUnix: 1}, {Key: "x", Utilization: 5, ResetsAtUnix: 2},
	}, "5h", "7d")
	if len(got) != 3 || got[0].GetUtilization() != 20 || got[1].GetResetsAtUnix() != 2 || got[2].GetKey() != "7d" || !got[2].GetUtilizationUnknown() {
		t.Errorf("windows %v", got)
	}
}

func TestUsageAndProbeRequests(t *testing.T) {
	r := UsageRequest(testHub, "gkh_ak_1")
	if r.GetMethod() != "GET" || r.GetUrl() != testHub+HubAccountUsagePath || r.GetHeaders()["authorization"] != "Bearer gkh_ak_1" {
		t.Errorf("usage request %v", r)
	}
	hs := ProbeHeaders(newID, "gkh_adm_1", "gkh_ak_1", "proto", "m", "text/event-stream")
	for name, want := range map[string]string{
		"authorization": "Bearer gkh_ak_1", "accept": "text/event-stream", "x-grok-hub-is-probe": "1",
		"x-grok-hub-client-protocol": "proto", "x-grok-hub-upstream-model": "m",
	} {
		if hs[name] != want {
			t.Errorf("%s = %q, want %q (of %v)", name, hs[name], want, hs)
		}
	}
	if len(hs) <= 6 {
		t.Errorf("not signed: %v", hs)
	}
}

func TestParseOAuthCallback(t *testing.T) {
	for _, tc := range []struct {
		in, code, state, err string
		bare                 bool
	}{
		{in: "http://127.0.0.1:1455/auth/callback?code=abc&scope=openid+profile&state=s1", code: "abc", state: "s1"},
		{in: "  \"http://127.0.0.1:1455/auth/callback?code=abc&amp;state=s1\"\n", code: "abc", state: "s1"},
		{in: "127.0.0.1:1455/auth/callback?state=s1&code=a%2Fb", code: "a/b", state: "s1"},
		{in: "?code=abc&state=s1", code: "abc", state: "s1"},
		{in: "code=abc&state=s1&code=second", code: "abc", state: "s1"},
		{in: "http://127.0.0.1:1455/auth/callback#code=abc&state=s1", code: "abc", state: "s1"},
		{in: "http://127.0.0.1:1455/auth/callback?code=abc&state=s1#frag", code: "abc", state: "s1"},
		{in: "<http://127.0.0.1:1455/auth/callback?error=access_denied&state=s1>", state: "s1", err: "access_denied"},
		{in: " 4/0abc-def ", code: "4/0abc-def", bare: true},
	} {
		cb, err := ParseOAuthCallback(tc.in, tc.bare)
		if err != nil || cb.Code != tc.code || cb.State != tc.state || cb.Error != tc.err {
			t.Errorf("%q = %+v, %v", tc.in, cb, err)
		}
	}
	for _, in := range []string{"", "   ", "http://127.0.0.1:1455/auth/callback", "http://127.0.0.1:1455/auth/callback?state=s1", "hello world", "%zz=1", "4/0abc"} {
		if _, err := ParseOAuthCallback(in, false); err == nil {
			t.Errorf("%q: want an error", in)
		}
	}
	if _, err := ParseOAuthCallback("hello world", true); err == nil {
		t.Error("a sentence passed for a code")
	}
}

func TestOAuthCallbackRefusal(t *testing.T) {
	if r := (OAuthCallback{Code: "c"}).Refusal(); r != nil {
		t.Errorf("a code was refused: %v", r)
	}
	var codes []string
	for _, e := range []string{"access_denied", "server_error"} {
		code, _ := decodeError(t, OAuthCallback{Error: e, ErrorDescription: "d"}.Refusal())
		codes = append(codes, code)
	}
	if !slices.Equal(codes, []string{"access_denied", "authorization_failed"}) {
		t.Errorf("codes %q", codes)
	}
}

func TestRemoteSettingsCachePeek(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var fetches atomic.Int32
		c := NewRemoteSettingsCache(func(context.Context) (int32, error) {
			time.Sleep(time.Second)
			return fetches.Add(1), nil
		})
		if _, ok := c.Peek(); ok {
			t.Error("settings nobody read")
		}
		synctest.Wait()
		c.Store(50)
		time.Sleep(remoteSettingsTTL)
		for range 5 { // expired: used on at once, read again once
			if v, ok := c.Peek(); v != 50 || !ok {
				t.Errorf("Peek = %v, %v", v, ok)
			}
		}
		time.Sleep(2 * time.Second)
		if v, _ := c.Peek(); v != 1 || fetches.Load() != 1 {
			t.Errorf("Peek = %v after %d fetches", v, fetches.Load())
		}
	})
}

// An upstream issue does not cover up that the proxy was refused.
func TestUpstreamIssueLeavesARefusedProxy(t *testing.T) {
	h := newFakeHost()
	s := NewAccountIssueStore(h.fn(), "")
	for _, code := range []string{CodeAccountBanned, CodeProxySyncRejected, CodeVerificationRequired} {
		save := s.SaveUpstreamIssue
		if code == CodeProxySyncRejected {
			save = s.SaveIssue
		}
		if err := save(t.Context(), 1, AccountIssue{Code: code}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteUpstreamIssue(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if issue, _, _ := s.GetIssue(t.Context(), 1); issue.Code != CodeProxySyncRejected {
		t.Errorf("issue %+v", issue)
	}
}
