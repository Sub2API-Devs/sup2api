package hubcore

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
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
	CodeServiceUnavailable       = "service_unavailable" // the Hub itself: its database, Valkey or RBAC engine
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
	// Model is the exhausted model of model_quota_exhausted: the value of the request's <Prefix>Upstream-Model
	// header as it came (without one, the body's model), never the upstream's own name for it. The caller blocks
	// the model under this name and would go on choosing the account under any other.
	Model     string `json:"model,omitempty"`
	Param     string `json:"param,omitempty"`      // the offending parameter of invalid_request
	Type      string `json:"type,omitempty"`       // empty for management API errors
	VerifyURL string `json:"verify_url,omitempty"` // where the account owner completes verification
}

// Error implements error.
func (e *HubError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("%d %s: %s", e.HTTPStatus, e.Code, e.Message)
}

// A caller's core hands its plugin only the first envelopeLimit bytes of an error body, so a longer document would
// lose the verdict. The fields together may still exceed it, most of all because JSON escapes some bytes as six.
const (
	envelopeLimit    = 4 << 10 // exclusive
	maxMessageBytes  = 1024
	maxURLBytes      = 2048
	maxModelBytes    = 256
	maxParamBytes    = 128
	maxCodeTypeBytes = 64
)

// Envelope returns the {"error": {...}} JSON document of e, always shorter than 4096 bytes: a long message is cut,
// a URL or model too long to be kept whole is left out.
func (e *HubError) Envelope() []byte {
	if e == nil {
		return marshalEnvelope(nil)
	}
	b := *e
	b.Message = clipUTF8(b.Message, maxMessageBytes)
	b.VerifyURL, b.AppealURL = dropLong(b.VerifyURL, maxURLBytes), dropLong(b.AppealURL, maxURLBytes)
	b.Model, b.Param = dropLong(b.Model, maxModelBytes), clipUTF8(b.Param, maxParamBytes)
	b.Code, b.Type = clipUTF8(b.Code, maxCodeTypeBytes), clipUTF8(b.Type, maxCodeTypeBytes)
	raw := marshalEnvelope(&b)
	for _, shrink := range []func(){
		func() { b.Message = clipUTF8(b.Message, maxMessageBytes/4) },
		b.dropSecondaryURL,
		func() { b.Message = clipUTF8(b.Message, maxMessageBytes/16) },
		func() { b.VerifyURL, b.AppealURL = "", "" },
	} {
		if len(raw) < envelopeLimit {
			break
		}
		shrink()
		raw = marshalEnvelope(&b)
	}
	return raw
}

func marshalEnvelope(e *HubError) []byte {
	raw, _ := json.Marshal(map[string]*HubError{"error": e})
	return raw
}

// dropSecondaryURL keeps the URL the code is about.
func (e *HubError) dropSecondaryURL() {
	if e.Code == CodeAccountBanned && e.AppealURL != "" {
		e.VerifyURL = ""
	} else if e.VerifyURL != "" {
		e.AppealURL = ""
	}
}

func dropLong(s string, limit int) string {
	if len(s) > limit {
		return ""
	}
	return s
}

// clipUTF8 cuts s to at most limit bytes without splitting a character.
func clipUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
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

// IsProxyChallenge403 recognizes a 403 that an edge gateway or proxy sent in place of the upstream: a challenge named
// as such in the headers, whatever its body looks like, or an HTML page (IsProxyHTML403).
func IsProxyChallenge403(status int, headers http.Header, body []byte) bool {
	if status != http.StatusForbidden {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(headers.Get("cf-mitigated")), "challenge") ||
		IsProxyHTML403(status, headers.Get("Content-Type"), body)
}

// NewModelQuotaExhaustedError is the 429 for a quota used up for one model while the account's others go on.
// upstreamModel is what HubError.Model asks for; retryAfterSec <= 0 leaves Retry-After out.
func NewModelQuotaExhaustedError(upstreamModel, message string, retryAfterSec int) *HubError {
	return &HubError{
		HTTPStatus:    http.StatusTooManyRequests,
		RetryAfterSec: max(retryAfterSec, 0),
		Message:       message,
		Type:          TypeRateLimit,
		Code:          CodeModelQuotaExhausted,
		Model:         strings.TrimSpace(upstreamModel),
	}
}

// NewProxyHTML403Error is the corrected answer for IsProxyChallenge403: 502 proxy_error. An empty message uses the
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
