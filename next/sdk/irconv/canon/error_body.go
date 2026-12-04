package canon

import (
	"encoding/json"
	"net/http"
	"strings"
)

// ErrorStatus is the HTTP status an upstream error answers with: its own
// when it is an HTTP error status, else the status its type names (an
// Anthropic error type or a Google RPC status name, as errorKinds), else
// 502. An error without a status is so not taken for a failure of the
// upstream when its type says the request was at fault.
func ErrorStatus(e *UpstreamError) int {
	if e.Status >= 400 && e.Status <= 599 {
		return e.Status
	}
	for _, status := range []int{400, 401, 403, 404, 429, 500, 503} {
		kinds := errorKinds[status]
		if e.Type == kinds[0] || strings.ToUpper(e.Type) == kinds[1] {
			return status
		}
	}
	return http.StatusBadGateway
}

// ErrorBody is an upstream error as the error answer of a built-in
// protocol: the HTTP status (ErrorStatus) and the JSON body in the shape of
// the protocol's platform. ok is false for a protocol that is not built
// in.
func ErrorBody(protocol string, e *UpstreamError) (status int, body []byte, ok bool) {
	if _, ok := builtinProtocols[protocol]; !ok {
		return 0, nil, false
	}
	status = ErrorStatus(e)
	var v any
	switch PlatformOf(protocol) {
	case PlatformAnthropic:
		v = jmap{"type": "error", "error": jmap{"type": anthropicErrorType(e), "message": e.Message}}
	case PlatformGemini:
		kind := e.Type
		if kind == "" || strings.ToUpper(kind) != kind {
			kind = errorKind(status, 1, "INTERNAL")
		}
		v = jmap{"error": jmap{"code": status, "message": e.Message, "status": kind}}
	default:
		v = jmap{"error": openAIError(e)}
	}
	body, _ = json.Marshal(v)
	return status, body, true
}
