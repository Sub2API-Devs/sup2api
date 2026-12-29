package httpapi

import (
	"net/http"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// correctProxyHTML403 turns a 403 HTML page, which only a proxy or edge gateway on the way sends, into 502 proxy_error:
// callers read a 403 as a verdict on the account. It reports whether res was replaced.
func correctProxyHTML403(res *engine.UpstreamHTTPResult, bodyPrefix []byte) bool {
	if !hubcore.IsProxyHTML403(res.StatusCode, res.Headers.Get("Content-Type"), bodyPrefix) {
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
