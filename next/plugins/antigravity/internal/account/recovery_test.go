package account

import (
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

func TestQuotaRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		clears     bool
	}{
		{"room in both windows", `{"windows":[{"key":"5h","used_percent":10},{"key":"7d","used_percent":99.9}]}`, true},
		{"one window known", `{"windows":[{"key":"7d","used_percent":0}]}`, true},
		{"not blocked", `{"windows":[{"key":"7d","used_percent":20}],"preflight_blocked":false}`, true},
		{"blocked by the hub", `{"windows":[{"key":"7d","used_percent":20}],"preflight_blocked":true}`, false},
		{"one window used up", `{"windows":[{"key":"5h","used_percent":10},{"key":"7d","used_percent":100}]}`, false},
		{"no window known", `{"windows":[{"key":"5h"}]}`, false},
		{"no windows", `{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := ParseQuotaResponse(&pluginv1.ParseQuotaResponseRequest{Status: http.StatusOK, Body: []byte(tc.body)}).Result
			st := res.GetAutomaticState()
			if (st != nil) != tc.clears {
				t.Fatalf("automatic state = %v, want clear: %v", st, tc.clears)
			}
			if st != nil && (st.GetAction() != pluginv1.AccountAutomaticState_ACTION_CLEAR || st.GetClearReasonPrefix() != subhubclient.ReasonAccountQuota) {
				t.Fatalf("automatic state = %v", st)
			}
		})
	}
}

// Google wants a verification but the hub got no page for it: the account still
// shows its issue, also when nothing else is known of it.
func TestIssueWithoutVerifyURL(t *testing.T) {
	s, h := newFixture(t)
	h.accounts[1] = &pluginv1.Account{Id: 1, Type: TypeOAuth, CredentialsJson: `{"account_api_key":"agh_ak_50","remote_account_id":50}`}
	h.hub = func(hubCall) (int32, string) {
		return 200, `{"data":{"by_id":{"50":{"id":50,"status":"error","status_reason":"Verification_Required: VALIDATION_REQUIRED"}}}}`
	}
	resp, err := s.HandleIssueSummary(t.Context(), routeRequest(`{"account_ids":[1]}`))
	mustOK(t, resp, err)
	if code := gjson.GetBytes(resp.GetBody(), "data.accounts.1.code").Str; code != subhubclient.CodeVerificationRequired {
		t.Fatalf("issue summary = %s", resp.GetBody())
	}
}

func TestProbeLiftsOnlyIssues(t *testing.T) {
	for reason, want := range map[string]string{
		subhubclient.ReasonVerificationRequired: "active",
		subhubclient.ReasonAccountBanned:        "active",
		subhubclient.ReasonAccountQuota:         "auto_disabled",
		subhubclient.ReasonAuthRejected:         "auto_disabled",
		subhubclient.ReasonCredentialRejected:   "auto_disabled",
	} {
		s, h := newFixture(t)
		h.saved(t, s, 1, 50, "agh_ak_50", reason+": x")
		h.hub = func(hubCall) (int32, string) { return 200, `{"data":{"ok":true}}` }
		resp, err := s.HandleIssueProbe(t.Context(), routeRequest(`{"account_id":1}`))
		mustOK(t, resp, err)
		if got := h.status(1); got != want {
			t.Errorf("%s: status = %q, want %q", reason, got, want)
		}
		for _, prefix := range h.cleared {
			if !slices.Contains(issueReasons, prefix) {
				t.Errorf("%s: the probe cleared %q", reason, prefix)
			}
		}
	}
}

// Only the submitted fields reach the hub, which merges them: a setting left
// out, require_proxy above all, keeps its value.
func TestPutHubSettingsPartial(t *testing.T) {
	s, h := newFixture(t)
	remote := map[string]any{"require_proxy": true, "block_shared_egress": true, "max_active_sessions": 0}
	h.hub = func(c hubCall) (int32, string) {
		if c.method != http.MethodPut || c.path != "/api/v1/settings" {
			t.Errorf("unexpected hub call %+v", c)
		}
		maps.Copy(remote, c.body)
		return 200, `{"data":{"max_active_sessions":16,"require_proxy":true,"block_shared_egress":true}}`
	}
	resp, err := s.HandlePutHubSettings(t.Context(), routeRequest(`{"max_active_sessions":16,"high_risk_proxy_hosts":[" ISP.test "],"unknown":1}`))
	mustOK(t, resp, err)
	want := map[string]any{"max_active_sessions": 16.0, "high_risk_proxy_hosts": []any{"isp.test"}}
	if got := h.calls[0].body; !reflect.DeepEqual(got, want) {
		t.Fatalf("sent %v, want %v", got, want)
	}
	got := gjson.GetBytes(resp.GetBody(), "data.settings")
	if remote["require_proxy"] != true || !got.Get("require_proxy").Bool() || !got.Get("block_shared_egress").Bool() {
		t.Fatalf("remote %v, answer %s", remote, resp.GetBody())
	}

	h.calls = nil
	for _, body := range []string{`{}`, `[]`, `{"unknown":1}`, `{"require_proxy":null}`, `{"require_proxy":"yes"}`, `{"session_recycle_turns":10}`} {
		resp, err := s.HandlePutHubSettings(t.Context(), routeRequest(body))
		if err != nil || resp.GetStatus() != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, %v; want 400", body, resp.GetStatus(), err)
		}
	}
	if len(h.calls) != 0 {
		t.Fatalf("invalid settings reached the hub: %+v", h.calls)
	}
}
