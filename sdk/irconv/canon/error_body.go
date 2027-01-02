package canon

import (
	"encoding/json"
	"net/http"
	"strings"
)

// ErrorStatus is the HTTP status an upstream error stands for, the one
// rule of every place that must turn an error without a usable status into
// an HTTP answer (an error event of a stream never carries one): 502 for a
// reply to retry and for an error whose code blames the account
// (AccountErrorCode) - another account may answer; its own status when it
// is an HTTP error status; else the status its type names (errorTypeStatus);
// else 500. An error is so not taken for a failure of the upstream when its
// type says the request was at fault, and the other way round.
func ErrorStatus(e *UpstreamError) int {
	switch {
	case e.Retryable:
		return http.StatusBadGateway
	case e.Status >= 400 && e.Status <= 599:
		return e.Status
	case AccountErrorCode(e.Code):
		return http.StatusBadGateway
	}
	if status, ok := errorTypeStatus[e.Type]; ok {
		return status
	}
	if status, ok := errorTypeStatus[e.Code]; ok {
		return status
	}
	return http.StatusInternalServerError
}

// openAIErrorTypes are the error types OpenAI answers with.
var openAIErrorTypes = map[string]bool{
	"invalid_request_error": true, "authentication_error": true, "permission_error": true, "not_found_error": true,
	"rate_limit_error": true, "insufficient_quota": true, "server_error": true,
}

// openAIStatusTypes are the OpenAI error types of HTTP statuses.
var openAIStatusTypes = map[int]string{
	400: "invalid_request_error", 401: "authentication_error", 402: "insufficient_quota", 403: "permission_error",
	404: "not_found_error", 413: "invalid_request_error", 429: "rate_limit_error",
}

// openAIErrorType is the OpenAI error type of an upstream error: an OpenAI
// type as it is, else the type of its status (ErrorStatus), as an error
// answered over HTTP gets it.
func openAIErrorType(e *UpstreamError) string {
	if openAIErrorTypes[e.Type] {
		return e.Type
	}
	if t, ok := openAIStatusTypes[ErrorStatus(e)]; ok {
		return t
	}
	return "server_error"
}

// StatusOverloaded is the status Anthropic answers an overloaded_error
// with.
const StatusOverloaded = 529

// errorTypeStatus is the HTTP status an error type stands for, in the words
// of the three error formats: the status the API answers such an error with
// over HTTP.
var errorTypeStatus = map[string]int{
	"invalid_request_error": http.StatusBadRequest,
	"authentication_error":  http.StatusUnauthorized,
	"invalid_api_key":       http.StatusUnauthorized,
	"billing_error":         http.StatusPaymentRequired,
	"permission_error":      http.StatusForbidden,
	"not_found_error":       http.StatusNotFound,
	"request_too_large":     http.StatusRequestEntityTooLarge,
	"rate_limit_error":      http.StatusTooManyRequests,
	"rate_limit_exceeded":   http.StatusTooManyRequests,
	"insufficient_quota":    http.StatusTooManyRequests,
	"api_error":             http.StatusInternalServerError,
	"server_error":          http.StatusInternalServerError,
	"timeout_error":         http.StatusGatewayTimeout,
	"overloaded_error":      StatusOverloaded,

	"INVALID_ARGUMENT":    http.StatusBadRequest,
	"FAILED_PRECONDITION": http.StatusBadRequest,
	"OUT_OF_RANGE":        http.StatusBadRequest,
	"UNAUTHENTICATED":     http.StatusUnauthorized,
	"PERMISSION_DENIED":   http.StatusForbidden,
	"NOT_FOUND":           http.StatusNotFound,
	"RESOURCE_EXHAUSTED":  http.StatusTooManyRequests,
	"INTERNAL":            http.StatusInternalServerError,
	"UNAVAILABLE":         http.StatusServiceUnavailable,
	"DEADLINE_EXCEEDED":   http.StatusGatewayTimeout,
}

// accountErrorCodes are error codes OpenAI sends with the type
// invalid_request_error that blame the credential or the account, not the
// request (over HTTP they come with a 401 or 403).
var accountErrorCodes = map[string]bool{
	"invalid_api_key": true, "account_deactivated": true, "invalid_organization": true,
	"organization_deactivated": true, "unsupported_country_region_territory": true,
}

// AccountErrorCode reports whether an error code blames the credential or
// the account rather than the request: such an error is another account's
// to answer, whatever its type says.
func AccountErrorCode(code string) bool { return accountErrorCodes[code] }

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
