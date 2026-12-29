package account

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// corePrefix is how much of a body the core passes on.
const corePrefix = 4096

// cut is a response.failed of 6 KiB as the core passes it on.
func cut(t *testing.T, errorFields string) string {
	t.Helper()
	body := `{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{` + errorFields +
		`,"message":"` + strings.Repeat("x", 6<<10) + `"}}}`
	return body[:corePrefix]
}

// The shield is found in a body cut short, whatever else the error says: the account is left for 15
// seconds and its quota read again, never disabled.
func TestShieldInBodyCutShort(t *testing.T) {
	for _, code := range []string{codeCodexUsageLimit, codeInsufficientQuota} {
		for _, st := range []int32{0, http.StatusTooManyRequests} {
			h, sc := newShieldEnv(t, 0)
			resp, err := h.svc.ClassifyError(t.Context(), hubFailureRequest(st, nil,
				cut(t, `"code":"`+code+`","type":"`+code+`","codex_hub_rate_limit_shield":"auto_reset_inflight"`)))
			if err != nil {
				t.Fatal(err)
			}
			if resp.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER || resp.GetAutomaticState() != nil ||
				resp.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN ||
				resp.GetCooldownUntilUnix() != testNow.Unix()+15 {
				t.Errorf("%s with status %d: %v", code, st, resp)
			}
			if err := h.svc.WaitAsync(t.Context()); err != nil {
				t.Fatal(err)
			}
			if sc.quotaCalls.Load() != 1 {
				t.Errorf("%s with status %d: %d quota refreshes, want 1", code, st, sc.quotaCalls.Load())
			}
		}
	}
}

func TestLimitKeepsResetTimeOfBodyCutShort(t *testing.T) {
	at := testNow.Add(3 * time.Hour).Unix()
	resetsAt := `"resets_at":` + strconv.FormatInt(at, 10)
	for name, tc := range map[string]struct {
		fields string
		until  int64
	}{
		"resets_at":         {`"type":"usage_limit_reached",` + resetsAt, at},
		"resets_in_seconds": {`"type":"usage_limit_reached","resets_in_seconds":7200`, testNow.Unix() + 7200},
		"in the past":       {`"type":"usage_limit_reached","resets_at":5`, testNow.Unix() + 3600},
		"too far":           {`"type":"usage_limit_reached","resets_in_seconds":99999999999`, testNow.Unix() + 3600},
	} {
		h := startAccountHarness(t)
		resp, err := h.svc.ClassifyError(t.Context(), hubFailureRequest(http.StatusTooManyRequests, nil, cut(t, tc.fields)))
		if err != nil {
			t.Fatal(err)
		}
		if got := resp.GetAutomaticState().GetUntilUnix(); got != tc.until {
			t.Errorf("%s: disabled until %d, want %d", name, got, tc.until)
		}
	}

	// An image limit cools down until then and leaves the account enabled.
	h := startAccountHarness(t)
	resp, err := h.svc.ClassifyError(t.Context(), hubFailureRequest(http.StatusTooManyRequests, nil,
		cut(t, `"code":"rate_limit_exceeded","limit_id":"image_gen",`+resetsAt)))
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetAutomaticState() != nil || resp.GetCooldownUntilUnix() != at || !strings.Contains(resp.GetReason(), "image_gen") {
		t.Errorf("image limit: %v", resp)
	}
}

func TestModelNotFoundSubreasonOfBodyCutShort(t *testing.T) {
	h := startAccountHarness(t)
	resp, err := h.svc.ClassifyError(t.Context(), hubFailureRequest(http.StatusBadRequest, nil,
		cut(t, `"code":"model_not_found","subreason":"model_not_in_accessible_catalog"`)))
	if err != nil || resp.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER {
		t.Errorf("%v, %v", resp, err)
	}
}

// Error frames of a stream have no status of their own.
func TestErrorFrames(t *testing.T) {
	at := testNow.Add(5 * time.Hour).Unix()
	const day = 24 * 3600
	for name, tc := range map[string]struct {
		body      string
		transport string
		toClient  bool
		status    int32
		cooldown  int64 // seconds from now
		until     int64
		disabled  int64
		reason    string
		local     bool
	}{
		"response.failed usage limit": {
			body:   `{"type":"response.failed","response":{"error":{"code":"usage_limit_reached","message":"limit","resets_at":` + strconv.FormatInt(at, 10) + `}}}`,
			status: 429, cooldown: 5 * 3600, until: at, reason: UsageLimitReason},
		"response.failed quota by type": {
			body:   `{"type":"response.failed","response":{"error":{"type":"insufficient_quota","message":"quota"}}}`,
			status: 429, cooldown: day, until: testNow.Unix() + day, reason: quotaLimitReason},
		"spend limit": {
			body:   `{"type":"error","error":{"code":"spend_limit_reached"}}`,
			status: 429, cooldown: day, until: testNow.Unix() + day, reason: spendLimitReason},
		"workspace denied": {
			body:   `{"type":"error","error":{"code":"codex_workspace_access_denied","message":"no"}}`,
			status: 403, disabled: 30 * day, reason: AccountRefusedReason},
		"policy": {
			body: `{"type":"error","error":{"code":"cyber_policy","message":"no"}}`, status: 403, toClient: true},
		"session": {
			body: `{"type":"error","error":{"code":"previous_response_not_found","message":"no"}}`, status: 400, toClient: true, local: true},
		"event: error of the hub": {
			body: `{"type":"error","error":{"code":"upstream_bad_gateway","message":"down"}}`, status: 502, cooldown: 10},
		"hub proxy": {
			body: `{"type":"error","error":{"code":"proxy_error","message":"down"}}`, status: 502, cooldown: 60, local: true},
		"hub token": {
			body: `{"type":"error","error":{"code":"token_revoked","message":"gone"}}`, status: 401, cooldown: 300, disabled: 30 * day, reason: AuthRejectedReason},
		"not reached": {transport: "connection refused", cooldown: 10, local: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := startAccountHarness(t)
			in := hubFailureRequest(0, nil, tc.body)
			in.TransportError = tc.transport
			resp, err := h.svc.ClassifyError(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			cooldown := resp.GetCooldownUntilUnix()
			if cooldown > 0 {
				cooldown -= testNow.Unix()
			}
			st := resp.GetAutomaticState()
			if got := resp.GetAction() == pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT; got != tc.toClient ||
				resp.GetClientStatus() != tc.status || cooldown != tc.cooldown || resp.GetLocalFailure() != tc.local {
				t.Errorf("got %v", resp)
			}
			if st.GetUntilUnix() != tc.until || st.GetDurationSeconds() != tc.disabled || !strings.HasPrefix(st.GetReason(), tc.reason) {
				t.Errorf("automatic state %v", st)
			}
		})
	}
}

// A usage query that works lifts what starts with AutoLimitClearPrefix.
func TestRefusedReasonIsLiftable(t *testing.T) {
	if !strings.HasPrefix(AccountRefusedReason, AutoLimitClearPrefix) || strings.HasPrefix(subhubclient.ReasonProxySyncRejected, AutoLimitClearPrefix) {
		t.Error("a usage query that works must lift the refusal and nothing about the proxy")
	}
}
