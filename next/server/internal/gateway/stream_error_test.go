package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	pluginv1 "github.com/Sub2API-Devs/sup2api/sdk/gen/pluginv1"
)

// ---------------------------------------------------------------- errors inside a 200 stream (stream_error.go)

// Error events of a hub (CONTRACTS §179.3).
const (
	bannedEvent = `{"error":{"code":"account_banned","type":"account_error","message":"account suspended","appeal_url":"https://appeal.test/1"}}`
	verifyEvent = `{"error":{"code":"verification_required","type":"account_error","message":"verify the account","verify_url":"https://verify.test/1"}}`
	quotaEvent  = `{"error":{"code":"model_quota_exhausted","type":"rate_limit_error","message":"model used up","model":"gemini-2.5-pro","resets_at":1999999999}}`
	policyEvent = `{"error":{"code":"content_policy_violation","type":"invalid_request_error","message":"not allowed"}}`
)

// hubClassifier answers ClassifyError as a hub's thin plugin does: by the
// code, which counts only with the status it is answered with or, for an
// event inside a stream, none. limited are the models it blocked.
type hubClassifier struct{ limited []string }

func (h *hubClassifier) hook(in *pluginv1.ClassifyErrorRequest, out *pluginv1.ClassifyErrorResponse) {
	e := gjson.GetBytes(in.GetBodyPrefix(), "error")
	if !e.Exists() {
		e = gjson.GetBytes(in.GetBodyPrefix(), "response.error")
	}
	is := func(status int32) bool { return in.GetStatus() == status || in.GetStatus() == 0 }
	*out = pluginv1.ClassifyErrorResponse{Action: pluginv1.ClassifyErrorResponse_ACTION_FAILOVER, ClientMessage: e.Get("message").String()}
	switch code := e.Get("code").String(); {
	case (code == "account_banned" || code == "verification_required") && is(http.StatusForbidden):
		out.Reason = code
		out.AccountEffect = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN
		out.AutomaticState = &pluginv1.AccountAutomaticState{Action: pluginv1.AccountAutomaticState_ACTION_DISABLE, Reason: code,
			Release: &pluginv1.AccountAutomaticState_DurationSeconds{DurationSeconds: 365 * 24 * 3600}}
	case code == "model_quota_exhausted" && is(http.StatusTooManyRequests):
		out.Reason, out.LocalFailure = code, true
		h.limited = append(h.limited, e.Get("model").String())
	case code == "content_policy_violation" && is(http.StatusBadRequest):
		out.Action = pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT
	default:
		out.Reason, out.AccountEffect = "unavailable", pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN
	}
}

// geminiStream sends a Gemini client's streaming request.
func (e *env) geminiStream() result {
	e.accounts.serveOn(21, "gemini.generate")
	return e.post("/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
		map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}},
		map[string]string{"x-goog-api-key": testKey})
}

// requireBlocked checks which accounts are disabled, and that none cools
// down.
func requireBlocked(t *testing.T, e *env, disabled ...int64) {
	t.Helper()
	require.Len(t, e.accounts.disabled, len(disabled))
	for _, id := range disabled {
		require.Contains(t, e.accounts.disabled, id)
		require.WithinDuration(t, time.Now().Add(365*24*time.Hour), e.accounts.releases[id], time.Minute)
	}
	require.Empty(t, e.accounts.cooldowns)
}

// An error event after the answer started, on a route without conversion: the
// plugin is asked with status 0 and the event whole, and what it says about
// the account is applied with and without a failure policy. The request is not
// retried and the client keeps the bytes it got.
func TestStreamErrorClassifiedByPlugin(t *testing.T) {
	for _, tc := range []struct {
		name, event string
		disabled    []int64
		limited     []string
	}{
		{name: "banned", event: bannedEvent, disabled: []int64{21}},
		{name: "verification", event: verifyEvent, disabled: []int64{21}},
		{name: "model quota", event: quotaEvent, limited: []string{"gemini-2.5-pro"}},
		{name: "content policy", event: policyEvent},
	} {
		for _, policy := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: "/plugin", true: "/policy"}[policy], func(t *testing.T) {
				e, g, gp := gemHeadEnv(t, []string{gemText, tc.event})
				if policy {
					e.setFailurePolicy(testFailurePolicy())
				}
				hub := &hubClassifier{}
				gp.classifyHook = hub.hook
				r := e.geminiStream()
				require.Equal(t, 200, r.status, string(r.body))
				require.Contains(t, string(r.body), `"text":"hello"`)
				require.Contains(t, string(r.body), tc.event)
				rec := e.record()
				require.False(t, rec.Success)
				require.Equal(t, "upstream stream error: "+gjson.Get(tc.event, "error.message").String(), rec.ErrorMessage)
				require.Len(t, g.calls(), 1)
				require.Len(t, gp.classify, 1)
				in := gp.classify[0]
				require.Zero(t, in.GetStatus())
				require.Empty(t, in.GetTransportError())
				require.Equal(t, tc.event, string(in.GetBodyPrefix()))
				require.EqualValues(t, 21, in.GetMeta().GetAccountId())
				requireBlocked(t, e, tc.disabled...)
				require.Equal(t, tc.limited, hub.limited)
				if policy && len(tc.disabled) > 0 {
					require.Equal(t, "disabled_by_plugin", gjson.Get(rec.FailurePolicy, "0.account_result").String(), rec.FailurePolicy)
				}
			})
		}
	}
}

// A response.failed is no error event of the record's (usagerules), but it is
// no answer either: the plugin classifies it and the request failed.
func TestStreamResponseFailedClassifiedByPlugin(t *testing.T) {
	for _, policy := range []bool{false, true} {
		e, plat, up := headEnv(t, 0, nil)
		if policy {
			e.setFailurePolicy(testFailurePolicy())
		}
		plat.classifyHook = (&hubClassifier{}).hook
		up.terminal, up.errEvent = "event", map[string]any{"type": "response.failed", "response": map[string]any{
			"id": "resp_1", "status": "failed", "error": map[string]any{"code": "account_banned", "message": "suspended"}}}
		r := e.responses(true)
		require.Equal(t, 200, r.status)
		require.Contains(t, string(r.body), "event: response.failed")
		rec := e.record()
		require.False(t, rec.Success)
		require.Equal(t, errTypeUpstream, rec.ErrorType)
		require.Equal(t, "account_banned", rec.ErrorMessage)
		require.Equal(t, 1, up.count())
		require.Len(t, plat.classify, 1)
		require.Zero(t, plat.classify[0].GetStatus())
		require.Equal(t, "suspended", gjson.GetBytes(plat.classify[0].GetBodyPrefix(), "response.error.message").String())
		requireBlocked(t, e, 10)
	}
}

// A plugin that takes status 0 for a broken connection cools the account down
// for an upstream's own trouble, but not for an event that rejects the
// request.
func TestStreamErrorOfTheRequestCoolsNothing(t *testing.T) {
	for event, cooled := range map[string]bool{
		`{"error":{"code":503,"message":"busy","status":"UNAVAILABLE"}}`:                              true,
		`{"error":{"type":"invalid_request_error","code":"invalid_api_key","message":"bad key"}}`:     true,
		`{"error":{"type":"invalid_request_error","code":"upstream_auth_rejected","message":"gone"}}`: true,
		`{"error":{"type":"invalid_request_error","code":"context_length","message":"too long"}}`:     false,
		policyEvent: false,
	} {
		e, _, gp := gemHeadEnv(t, []string{gemText, event})
		require.Equal(t, 200, e.geminiStream().status)
		e.record()
		require.Len(t, gp.classify, 1, event)
		require.Equal(t, cooled, slices.Contains(e.accounts.cooldowns, 21), event)
	}
}

// An error event that comes once the client left, on a stream read on for
// billing, blames nobody: it may be the hang-up's doing.
func TestStreamErrorAfterClientLeftIsNotClassified(t *testing.T) {
	left := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		sseData(w, "", gemText)
		<-left
		sseData(w, "", bannedEvent)
	}))
	t.Cleanup(srv.Close)
	e, gp := gemEnvAt(t, srv.URL)
	e.balance.disconnect = core.DisconnectContinue
	_, hangUp := openStream(t, e, "/v1/messages", gemBody(true), nil, `"text":"hello"`)
	hangUp()
	e.clientGone()
	close(left)
	require.False(t, e.record().Success)
	require.Empty(t, gp.classify)
	requireBlocked(t, e)
}

// chatOnGemini is an OpenAI chat client on the two Gemini accounts.
func chatOnGemini(t *testing.T, script ...[]string) (*env, *gemScript, *fakePlatform) {
	e, g, gp := gemHeadEnv(t, script...)
	e.accounts.serveOn(21, "openai.chat")
	e.accounts.serveOn(22, "openai.chat")
	gp.classifyHook = (&hubClassifier{}).hook
	return e, g, gp
}

func (e *env) chatGemini(stream bool) result {
	b := chatBody(stream)
	b["model"] = "gemini-2.5-pro"
	return e.post("/v1/chat/completions", b, bearer())
}

// An upstream error before any content on a converting route reaches the
// plugin as sent, with the status its code stands for: the account is
// disabled and the other one answers.
func TestConvertedHeadErrorKeepsTheUpstreamBody(t *testing.T) {
	for _, stream := range []bool{true, false} {
		for _, event := range []string{bannedEvent, verifyEvent} {
			for _, policy := range []bool{false, true} {
				e, g, gp := chatOnGemini(t, []string{event})
				if policy {
					p := testFailurePolicy()
					p.RetryRules[0].Match.StatusCodes = "403,429,500-599"
					e.setFailurePolicy(p)
				}
				r := e.chatGemini(stream)
				require.Equal(t, 200, r.status, string(r.body))
				require.Contains(t, string(r.body), "hello")
				require.NotContains(t, string(r.body), "error")
				require.Len(t, g.calls(), 2)
				require.Len(t, gp.classify, 1)
				require.EqualValues(t, http.StatusForbidden, gp.classify[0].GetStatus())
				require.Equal(t, event, string(gp.classify[0].GetBodyPrefix()))
				requireBlocked(t, e, 21)
				require.True(t, e.record().Success)
			}
		}
	}
}

// With no account left the client reads the error in its own protocol, never
// Gemini's body.
func TestConvertedHeadErrorRenderedForTheClient(t *testing.T) {
	for _, stream := range []bool{true, false} {
		for _, policy := range []bool{false, true} {
			e, _, _ := chatOnGemini(t, []string{policyEvent})
			if policy {
				e.setFailurePolicy(testFailurePolicy())
			}
			r := e.chatGemini(stream)
			j := r.json()
			require.Equal(t, 400, r.status, string(r.body))
			require.Equal(t, "not allowed", j.Get("error.message").String())
			require.Equal(t, "invalid_request_error", j.Get("error.type").String())
			require.True(t, j.Get("error.param").Exists(), string(r.body))
			requireBlocked(t, e)
			e.record()
		}
	}
}

// After content the error stays in the stream, in the client's protocol, and
// the plugin still hears of it.
func TestConvertedStreamErrorClassifiedByPlugin(t *testing.T) {
	for _, policy := range []bool{false, true} {
		e, g, gp := chatOnGemini(t, []string{gemText, bannedEvent})
		if policy {
			e.setFailurePolicy(testFailurePolicy())
		}
		r := e.chatGemini(true)
		out := string(r.body)
		require.Equal(t, 200, r.status)
		require.Contains(t, out, `"content":"hello"`)
		require.Contains(t, out, "account suspended")
		require.NotContains(t, out, "candidates")
		var failed gjson.Result
		sseEvents(r.body, func(ev convert.Event) {
			if e := gjson.GetBytes(ev.Data, "error"); e.Exists() {
				failed = e
			}
		})
		require.Equal(t, "account suspended", failed.Get("message").String(), out)
		require.True(t, failed.Get("type").Exists(), out)
		require.Len(t, g.calls(), 1)
		require.Len(t, gp.classify, 1)
		require.Zero(t, gp.classify[0].GetStatus())
		require.Equal(t, bannedEvent, string(gp.classify[0].GetBodyPrefix()))
		requireBlocked(t, e, 21)
		require.False(t, e.record().Success)
	}
}

func TestErrorBodiesOfHeldAnswers(t *testing.T) {
	for name, tc := range map[string]struct{ head, want string }{
		"none":            {"data: {\"candidates\":[]}\n\n", ""},
		"unnamed":         {"data: {\"x\":1}\n\ndata: " + bannedEvent + "\n\n", bannedEvent},
		"no blank line":   {"data: " + bannedEvent, bannedEvent},
		"last":            {"data: " + verifyEvent + "\n\ndata: " + bannedEvent + "\n\n", bannedEvent},
		"cut":             {"data: " + bannedEvent[:40], ""},
		"response.failed": {"event: response.failed\ndata: {\"response\":{\"error\":{\"code\":\"a\"}}}\n\n", `{"error":{"code":"a"}}`},
	} {
		require.Equal(t, tc.want, string(headErrorBody([]byte(tc.head))), name)
	}
	for raw, want := range map[string]string{
		bannedEvent:            bannedEvent,
		`{"candidates":[]}`:    "",
		`{"error":"text"}`:     "",
		`{"error":{"code":"a"`: "",
		`{"object":"response","error":{"code":"a"},"output":[]}`: `{"error":{"code":"a"}}`,
	} {
		require.Equal(t, want, string(wholeErrorBody([]byte(raw))), raw)
	}
}

// hubErrorStatus is a contract with plugins released on their own
// (CONTRACTS §179.3): a code that changes its status here, or goes away,
// misjudges the errors of plugins that are already installed.
func TestHubErrorStatusIsTheContract(t *testing.T) {
	require.Equal(t, map[string]int{
		"invalid_request":            http.StatusBadRequest,
		"content_policy_violation":   http.StatusBadRequest,
		"upstream_auth_rejected":     http.StatusUnauthorized,
		"token_revoked":              http.StatusUnauthorized,
		"invalid_api_key":            http.StatusUnauthorized,
		"account_banned":             http.StatusForbidden,
		"verification_required":      http.StatusForbidden,
		"account_key_required":       http.StatusForbidden,
		"cross_account_denied":       http.StatusForbidden,
		"account_not_found":          http.StatusNotFound,
		"local_capacity":             http.StatusServiceUnavailable,
		"local_ws_capacity":          http.StatusUpgradeRequired,
		"websocket_disabled":         http.StatusUpgradeRequired,
		"account_quota_exhausted":    http.StatusTooManyRequests,
		"model_quota_exhausted":      http.StatusTooManyRequests,
		"rate_limited":               http.StatusTooManyRequests,
		"proxy_error":                http.StatusBadGateway,
		"upstream_bad_gateway":       http.StatusBadGateway,
		"upstream_unavailable":       http.StatusServiceUnavailable,
		"local_bridge_unavailable":   http.StatusServiceUnavailable,
		"upstream_refresh_transient": http.StatusServiceUnavailable,
		"account_load_failed":        http.StatusServiceUnavailable,
		"service_unavailable":        http.StatusServiceUnavailable,
		"proxy_sync_rejected":        http.StatusServiceUnavailable,
		"server_is_overloaded":       statusOverloaded,
	}, hubErrorStatus)
}
