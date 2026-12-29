package hubcore

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Standard error.code values. A caller decides what to do from the HTTP status, Retry-After and these codes alone;
// there is no private verdict header.
const (
	CodeInvalidRequest           = "invalid_request"
	CodeContentPolicyViolation   = "content_policy_violation"
	CodeUpstreamAuthRejected     = "upstream_auth_rejected"
	CodeTokenRevoked             = "token_revoked"
	CodeInvalidAPIKey            = "invalid_api_key"
	CodeAccountBanned            = "account_banned"
	CodeVerificationRequired     = "verification_required"
	CodeAccountNotFound          = "account_not_found"
	CodeLocalCapacity            = "local_capacity"
	CodeLocalWSCapacity          = "local_ws_capacity"
	CodeAccountQuotaExhausted    = "account_quota_exhausted"
	CodeModelQuotaExhausted      = "model_quota_exhausted"
	CodeRateLimited              = "rate_limited"
	CodeProxyError               = "proxy_error"
	CodeUpstreamBadGateway       = "upstream_bad_gateway"
	CodeUpstreamUnavailable      = "upstream_unavailable"
	CodeLocalBridgeUnavailable   = "local_bridge_unavailable"
	CodeUpstreamRefreshTransient = "upstream_refresh_transient"
	CodeServerIsOverloaded       = "server_is_overloaded"
)

// Standard error.type values.
const (
	TypeInvalidRequest = "invalid_request_error"
	TypeAccount        = "account_error"
	TypeRateLimit      = "rate_limit_error"
	TypeUpstream       = "upstream_error"
	TypeServer         = "server_error"
)

// HubError is one failure in the standard contract: an HTTP status, an optional Retry-After, and the JSON error
// object used alike by HTTP answers, in-stream SSE errors and WebSocket error frames.
//
// The JSON fields are declared in alphabetical order, so the document is byte for byte what the map-built envelopes of
// deployed Hubs look like. Keep the order when adding one.
type HubError struct {
	HTTPStatus    int    `json:"-"`
	RetryAfterSec int    `json:"-"`                    // written as Retry-After when positive
	AppealURL     string `json:"appeal_url,omitempty"` // where a ban can be appealed
	Code          string `json:"code"`
	Message       string `json:"message"`
	Model         string `json:"model,omitempty"`      // the exhausted model of model_quota_exhausted
	Param         string `json:"param,omitempty"`      // the offending parameter of invalid_request
	Type          string `json:"type,omitempty"`       // empty for management API errors
	VerifyURL     string `json:"verify_url,omitempty"` // where the account owner completes verification
}

// Error implements error.
func (e *HubError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("%d %s: %s", e.HTTPStatus, e.Code, e.Message)
}

// Envelope returns the {"error": {...}} JSON document of e.
func (e *HubError) Envelope() []byte {
	raw, _ := json.Marshal(map[string]*HubError{"error": e})
	return raw
}

// RetryAfterSeconds converts a wait to whole Retry-After seconds, rounding up; a past or zero wait gives 0.
func RetryAfterSeconds(wait time.Duration) int {
	if wait <= 0 {
		return 0
	}
	return int((wait + time.Second - 1) / time.Second)
}

// IsClientFaultStatus reports whether an upstream status blames the caller's request (parameters, size, media type
// or content). Such answers say nothing about the account and must never be stored as its last_error.
func IsClientFaultStatus(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed,
		http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}

const htmlSniffBytes = 4 << 10

// IsProxyHTML403 recognizes a 403 whose body is an HTML page. Upstream APIs answer in JSON, so such a page comes
// from a proxy or edge gateway on the way and is no verdict on the account.
func IsProxyHTML403(status int, contentType string, body []byte) bool {
	if status != http.StatusForbidden {
		return false
	}
	head := body[:min(len(body), htmlSniffBytes)]
	head = bytes.ToLower(bytes.TrimSpace(bytes.TrimPrefix(head, []byte("\xef\xbb\xbf"))))
	if bytes.HasPrefix(head, []byte("<!doctype html")) || bytes.HasPrefix(head, []byte("<html")) {
		return true
	}
	media, _, _ := strings.Cut(contentType, ";")
	media = strings.ToLower(strings.TrimSpace(media))
	isHTML := media == "text/html" || media == "application/xhtml+xml"
	// Comments or an XML prolog may come before the document element.
	return isHTML && bytes.HasPrefix(head, []byte("<")) && bytes.Contains(head, []byte("<html"))
}

// NewProxyHTML403Error is the corrected answer for IsProxyHTML403: 502 proxy_error. An empty message uses the
// standard wording; retryAfterSec <= 0 leaves Retry-After out.
func NewProxyHTML403Error(message string, retryAfterSec int) *HubError {
	return &HubError{
		HTTPStatus:    http.StatusBadGateway,
		RetryAfterSec: max(retryAfterSec, 0),
		Message: cmp.Or(strings.TrimSpace(message),
			"The proxy gateway answered with an HTML 403 page / 代理网关返回了 HTML 403 页面"),
		Type: TypeUpstream,
		Code: CodeProxyError,
	}
}
