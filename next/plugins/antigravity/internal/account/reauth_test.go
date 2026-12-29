package account

import (
	"net/http"
	"slices"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

func mustOK(t *testing.T, resp *pluginv1.HTTPResponse, err error) {
	t.Helper()
	if err != nil || resp.GetStatus() != http.StatusOK {
		t.Fatalf("answer = %d %s, %v", resp.GetStatus(), resp.GetBody(), err)
	}
}

// Checking or importing another hub account in the dialog of a saved account
// must not rebind it before it is saved: deleting it would delete the other one.
func TestUnsavedAuthorizationKeepsBinding(t *testing.T) {
	s, h := newFixture(t)
	h.saved(t, s, 1, 50, "agh_ak_50", subhubclient.ReasonAuthRejected+": x")
	h.hub = func(c hubCall) (int32, string) {
		switch c.path {
		case "/api/v1/account/self":
			return 200, `{"data":{"account_id":60,"email":"b@example.com","status":"active"}}`
		case "/api/v1/accounts/import":
			return 200, `{"data":{"account_api_key":"agh_ak_60","account":{"id":60,"email":"b@example.com","status":"active"}}}`
		case "/api/v1/accounts/50":
			return 200, `{"data":{"deleted":true}}`
		}
		t.Errorf("unexpected hub call %s %s", c.method, c.path)
		return 404, `{}`
	}

	mustNotChange(t, h, func() {
		resp, err := s.HandleKeyVerify(t.Context(), routeRequest(`{"account_id":1,"account_api_key":"agh_ak_60"}`))
		mustOK(t, resp, err)
		resp, err = s.HandleTokenImport(t.Context(), routeRequest(`{"account_id":1,"raw_input":"1//x"}`))
		mustOK(t, resp, err)
	})

	// The dialog is cancelled and the account deleted: only #50 goes.
	if _, err := s.OnEvents(t.Context(), []*pluginv1.Event{accountEvent(9, subhubclient.EventAccountDeleted, 1)}); err != nil {
		t.Fatal(err)
	}
	if last := h.calls[len(h.calls)-1]; last.method != http.MethodDelete || last.path != "/api/v1/accounts/50" {
		t.Fatalf("last hub call = %+v, want DELETE of #50", last)
	}
}

// Even for the account's own key, checking it only reads.
func TestKeyVerifyOnlyReads(t *testing.T) {
	s, h := newFixture(t)
	h.saved(t, s, 1, 50, "agh_ak_50", subhubclient.ReasonAuthRejected+": x")
	h.hub = func(hubCall) (int32, string) {
		return 200, `{"data":{"account_id":50,"email":"new@example.com","status":"active"}}`
	}
	mustNotChange(t, h, func() {
		resp, err := s.HandleKeyVerify(t.Context(), routeRequest(`{"account_id":1,"account_api_key":"agh_ak_50"}`))
		mustOK(t, resp, err)
	})
}

func TestReauthorizingSameRemoteAccount(t *testing.T) {
	for _, tc := range []struct {
		name, reason, account string
		wantStatus, wantIssue string
	}{
		{"auth rejected", subhubclient.ReasonAuthRejected, `"status":"active"`, "active", ""},
		{"verification", subhubclient.ReasonVerificationRequired, `"status":"Active"`, "active", ""},
		{"credential rejected", subhubclient.ReasonCredentialRejected, `"status":"active"`, "active", ""},
		{"banned", subhubclient.ReasonAccountBanned, `"status":"active"`, "active", ""},
		{"used-up quota stays", subhubclient.ReasonAccountQuota, `"status":"active"`, "auto_disabled", ""},
		{"still to verify", subhubclient.ReasonVerificationRequired, `"status":"error","verify_url":"https://accounts.google.com/new"`, "auto_disabled", "https://accounts.google.com/new"},
		{"still to verify, no page", subhubclient.ReasonVerificationRequired, `"status":"error","status_reason":"verification_required: x"`, "auto_disabled", "none"},
		{"active with a ban code", subhubclient.ReasonAccountBanned, `"status":"active","ban_code":"TOS_VIOLATION"`, "auto_disabled", "none"},
		{"not active", subhubclient.ReasonAuthRejected, `"status":"auth_expired"`, "auto_disabled", "https://accounts.google.com/old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, h := newFixture(t)
			h.saved(t, s, 1, 50, "agh_ak_50", tc.reason+": x")
			h.hub = func(hubCall) (int32, string) {
				return 200, `{"data":{"account_api_key":"agh_ak_50","account":{"id":50,"email":"new@example.com",` + tc.account + `}}}`
			}
			resp, err := s.HandleTokenImport(t.Context(), routeRequest(`{"account_id":1,"raw_input":"1//x"}`))
			mustOK(t, resp, err)

			if got := h.status(1); got != tc.wantStatus {
				t.Errorf("status = %q, want %q", got, tc.wantStatus)
			}
			if slices.Contains(h.cleared, subhubclient.ReasonAccountQuota) {
				t.Error("cleared a used-up quota")
			}
			if sum := s.peekCachedSummary(t.Context(), 1); sum.Email != "new@example.com" {
				t.Errorf("summary = %+v, want the hub's", sum)
			}
			issue, has, _ := s.hub.Issues.GetIssue(t.Context(), 1)
			if has != (tc.wantIssue != "") || has && tc.wantIssue != "none" && issue.VerifyURL != tc.wantIssue {
				t.Errorf("issue = %+v (%v), want %q", issue, has, tc.wantIssue)
			}
			if tc.wantIssue == "" {
				if blocked, _, _ := s.hub.Gate.Check(t.Context(), 1, "gemini-x", testNow.Unix()); blocked {
					t.Error("the model cooldown is still there")
				}
			}
		})
	}
}

// Another hub may have an account with the same id: its key tells.
func TestReauthorizingSameIDUnderAnotherKey(t *testing.T) {
	s, h := newFixture(t)
	h.saved(t, s, 1, 50, "agh_ak_50", subhubclient.ReasonAuthRejected+": x")
	h.hub = func(hubCall) (int32, string) {
		return 200, `{"data":{"account_api_key":"agh_ak_other","account":{"id":50,"status":"active"}}}`
	}
	mustNotChange(t, h, func() {
		resp, err := s.HandleTokenImport(t.Context(), routeRequest(`{"account_id":1,"raw_input":"1//x"}`))
		mustOK(t, resp, err)
	})
}

func TestAccountScopeFailsClosed(t *testing.T) {
	s, h := newFixture(t)
	h.saved(t, s, 1, 50, "agh_ak_50", "")
	h.scopeErr = errUnimplemented
	resp, err := s.HandleKeyVerify(t.Context(), routeRequest(`{"account_id":1,"account_api_key":"agh_ak_60"}`))
	if err != nil || resp.GetStatus() != http.StatusServiceUnavailable {
		t.Fatalf("answer = %d %s, %v; want 503", resp.GetStatus(), resp.GetBody(), err)
	}
	if len(h.calls) != 0 {
		t.Fatalf("the hub was called: %+v", h.calls)
	}
}
