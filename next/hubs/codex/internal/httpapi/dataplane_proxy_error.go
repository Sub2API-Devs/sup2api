package httpapi

import (
	"net/http"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// isProxyFailure reports whether err, which no other rule explains, is a failure of the account's proxy.
func isProxyFailure(err error) bool {
	return !isLocalPreSendError(err) && !engine.IsAuthRejected(err) && !engine.IsTransientRefreshError(err) && bridge.IsProxyFailure(err)
}

// transportFailure describes an error on the way to the upstream. The answer leaves the proxy's address out: it reaches
// the end user.
func transportFailure(err error) *hubcore.HubError {
	if isProxyFailure(err) {
		return &hubcore.HubError{HTTPStatus: http.StatusBadGateway, Type: hubcore.TypeUpstream, Code: hubcore.CodeProxyError,
			Message: "The account's proxy could not reach the upstream / 账号代理无法连接上游"}
	}
	return &hubcore.HubError{HTTPStatus: http.StatusBadGateway, Type: hubcore.TypeUpstream, Code: hubcore.CodeUpstreamBadGateway,
		Message: "Upstream transport failed / 上游传输连接失败"}
}

// correctProxyHTML403 turns the 403 page or challenge of a proxy or edge gateway on the way into 502 proxy_error:
// callers read a 403 as a verdict on the account. It reports whether res was replaced.
func correctProxyHTML403(res *engine.UpstreamHTTPResult, bodyPrefix []byte) bool {
	if !hubcore.IsProxyChallenge403(res.StatusCode, res.Headers, bodyPrefix) {
		return false
	}
	_ = res.Close()
	proxyErr := hubcore.NewProxyHTML403Error("", 0)
	res.StatusCode = proxyErr.HTTPStatus
	res.Headers = http.Header{"Content-Type": {"application/json; charset=utf-8"}}
	res.Body = nil
	res.BodyBytes = proxyErr.Envelope()
	return true
}
