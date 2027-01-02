package gateway

import (
	"context"
	"net/http"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/sdk/gen/pluginv1"
)

// Errors an upstream sends inside a 200 stream after its answer started. The
// client has its status and the first bytes, so nothing is retried and no
// header changes: the error only tells about the account (CONTRACTS §69,
// §179.3).

// settleStreamError handles the error event a relayed stream (read into u)
// carried, once the answer is written; err is how the relay ended. The event
// is logged as sent, then the plugin classifies it. The caller leaves out a
// stream cut because the client went: what the upstream or the plugin says
// then is no fault of the account.
func (c *call) settleStreamError(ctx context.Context, rt *typeRoute, acct *pluginv1.Account, header http.Header, u *usageAcc, err error) {
	if u.StreamErrorEvent != "" || len(u.StreamErrorData) > 0 {
		c.warnStreamError(ctx, rt, acct.GetId(), u.StreamErrorEvent, u.StreamErrorData)
	}
	if len(u.StreamErrorData) == 0 {
		if u.StreamError != "" {
			c.recordStreamFailure(ctx, acct.GetId(), u.StreamError)
		}
		return
	}
	cls := c.classifyStreamError(ctx, rt, acct, header, u.StreamErrorData, u.StreamError)
	if u.StreamError == "" && err == nil && c.rec.Success {
		// A response.failed: relayed whole, but no answer.
		c.rec.Success = false
		c.rec.ErrorType = errTypeUpstream
		c.rec.ErrorMessage = truncateUTF8(firstNonEmpty(cls.GetReason(), "upstream stream failed"), 1000)
	}
}

// classifyStreamError asks the plugin what error event data means and applies
// what it says about the account. The event has no HTTP status, which the
// plugin sees as status 0 with a body and no transport error. text is the
// event as the failure policy matches it, "" for a response.failed.
func (c *call) classifyStreamError(ctx context.Context, rt *typeRoute, acct *pluginv1.Account, header http.Header, data []byte, text string) *pluginv1.ClassifyErrorResponse {
	cls := c.classifyWithPlugin(ctx, rt, acct, 0, header, data, "")
	if c.tokenCounting() {
		return cls
	}
	id := acct.GetId()
	blames := blamesAccount(cls, data)
	if c.failurePolicy != nil {
		if !cls.GetLocalFailure() && (text != "" || blames) {
			c.recordStreamFailure(ctx, id, firstNonEmpty(text, cls.GetReason()))
		}
		c.applyPluginAccountState(ctx, id, cls)
		return cls
	}
	c.applyQuotaObservation(ctx, id, cls.GetQuota())
	if blames {
		c.applyAccountEffect(ctx, acct, 0, data, "", cls)
	}
	return cls
}

// blamesAccount reports whether cls disables or cools down the account for
// error event data. A plugin that takes every status 0 for a broken
// connection (sdk classify.Policy) cools the account down whatever the event
// says; an event that rejects the request itself is not held against it.
func blamesAccount(cls *pluginv1.ClassifyErrorResponse, data []byte) bool {
	if cls.GetAutomaticState().GetAction() == pluginv1.AccountAutomaticState_ACTION_DISABLE {
		return true
	}
	return cls.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_UNSPECIFIED && !requestErrorEvent(data)
}

// requestErrorEvent reports whether an error event rejects the request
// itself: by its code when the hubs' error contract has it, else by its type
// (streamOnlyRequestError).
func requestErrorEvent(data []byte) bool {
	detail := errorDetail(data)
	if status, ok := hubErrorStatus[detail.Get("code").String()]; ok {
		return status == http.StatusBadRequest
	}
	return streamOnlyRequestError(data, detail)
}

// errorDetail is the error object of an error event: the event's own, or that
// of a response.failed; the event itself when it names code and message at
// the top.
func errorDetail(data []byte) gjson.Result {
	root := gjson.ParseBytes(data)
	for _, path := range []string{"error", "response.error"} {
		if detail := root.Get(path); detail.IsObject() {
			return detail
		}
	}
	return root
}

// hubErrorStatus is the HTTP status each code of the hubs' standard error
// contract (CONTRACTS §179.3) is answered with. An error a hub sends inside a
// 200 stream has the code and no status, and its type (account_error) names
// none. The plugins that talk to a hub are released on their own and answer
// with the same codes: TestHubErrorStatusIsTheContract pins the table.
var hubErrorStatus = map[string]int{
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
}
