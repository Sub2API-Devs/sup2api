package subhubclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Standard error codes of a hub's failed answers; Classifier says what each
// means for the account.
const (
	CodeInvalidRequest           = "invalid_request"
	CodeContentPolicyViolation   = "content_policy_violation"
	CodeUpstreamAuthRejected     = "upstream_auth_rejected"
	CodeTokenRevoked             = "token_revoked"
	CodeInvalidAPIKey            = "invalid_api_key"
	CodeAccountBanned            = "account_banned"
	CodeVerificationRequired     = "verification_required"
	CodeAccountNotFound          = "account_not_found"
	CodeAccountKeyRequired       = "account_key_required"
	CodeCrossAccountDenied       = "cross_account_denied"
	CodeLocalCapacity            = "local_capacity"
	CodeLocalWSCapacity          = "local_ws_capacity"
	CodeWebSocketDisabled        = "websocket_disabled"
	CodeAccountQuotaExhausted    = "account_quota_exhausted"
	CodeModelQuotaExhausted      = "model_quota_exhausted"
	CodeRateLimited              = "rate_limited"
	CodeProxyError               = "proxy_error"
	CodeUpstreamBadGateway       = "upstream_bad_gateway"
	CodeUpstreamUnavailable      = "upstream_unavailable"
	CodeLocalBridgeUnavailable   = "local_bridge_unavailable"
	CodeUpstreamRefreshTransient = "upstream_refresh_transient"
	CodeServerOverloaded         = "server_is_overloaded"
)

// maxRecovery bounds every recovery time read from an answer. The core
// accepts a timed disable of at most 366 days.
const maxRecovery = 365 * 24 * time.Hour

// StandardError is the error of a hub's answer. Fields the body does not have
// are zero.
type StandardError struct {
	Message         string
	Type            string
	Code            string
	Model           string // the model a per-model limit is about
	VerifyURL       string // where the account's owner verifies it
	AppealURL       string // where a ban is appealed
	ResetsAt        int64  // unix seconds
	ResetsInSeconds float64
}

type jsonObject map[string]json.RawMessage

func parseObject(raw []byte) jsonObject {
	var o jsonObject
	if json.Unmarshal(raw, &o) != nil {
		return nil
	}
	return o
}

// text is the string at key, or the digits of a number.
func (o jsonObject) text(key string) string {
	raw := bytes.TrimSpace(o[key])
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

func (o jsonObject) number(key string) float64 {
	n, err := strconv.ParseFloat(o.text(key), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0
	}
	return n
}

// maxUnixSeconds is past any time in seconds (year 5138): more are
// milliseconds.
const maxUnixSeconds = 1e11

// unix is the time at key, given in unix seconds, milliseconds or RFC 3339.
func (o jsonObject) unix(key string) int64 {
	if t, err := time.Parse(time.RFC3339, o.text(key)); err == nil {
		return t.Unix()
	}
	n := o.number(key)
	if n > maxUnixSeconds {
		n /= 1000
	}
	if n <= 0 || n > maxUnixSeconds {
		return 0
	}
	return int64(n)
}

func (o jsonObject) int(key string) int64 {
	n, err := strconv.ParseInt(o.text(key), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func (o jsonObject) standardError() StandardError {
	return StandardError{
		Message:         o.text("message"),
		Type:            o.text("type"),
		Code:            o.text("code"),
		Model:           o.text("model"),
		VerifyURL:       o.text("verify_url"),
		AppealURL:       o.text("appeal_url"),
		ResetsAt:        o.unix("resets_at"),
		ResetsInSeconds: o.number("resets_in_seconds"),
	}
}

// ParseStandardError reads the error of an answer or of a stream's error
// frame: {"error": {...}}, {"response": {"error": {...}}}, {"detail": ...} or
// the fields at the top level; error and detail may be plain strings. A body
// that is not a JSON object has none.
func ParseStandardError(body []byte) StandardError {
	root := parseObject(body)
	if root == nil {
		return StandardError{}
	}
	for _, o := range []struct {
		in  jsonObject
		key string
	}{{root, "error"}, {parseObject(root["response"]), "error"}, {root, "detail"}} {
		if e := parseObject(o.in[o.key]); e != nil {
			return e.standardError()
		}
		if msg := o.in.text(o.key); msg != "" {
			return StandardError{Message: msg}
		}
	}
	return root.standardError()
}

// ParseRetryAfter reads the Retry-After header (any case), in seconds or as an
// HTTP date, bounded to 365 days; false when it is missing, malformed or not
// in the future.
func ParseRetryAfter(headers map[string]string, now time.Time) (time.Duration, bool) {
	v := lookupHeader(headers, "Retry-After")
	if v == "" {
		return 0, false
	}
	secs, err := strconv.ParseUint(v, 10, 64)
	if err == nil || errors.Is(err, strconv.ErrRange) {
		return clampRecovery(time.Duration(min(secs, uint64(maxRecovery/time.Second))) * time.Second)
	}
	for _, parse := range []func(string) (time.Time, error){
		http.ParseTime,
		func(s string) (time.Time, error) { return time.Parse(time.RFC1123Z, s) },
	} {
		if t, err := parse(v); err == nil {
			return clampRecovery(t.Sub(now))
		}
	}
	return 0, false
}

func clampRecovery(d time.Duration) (time.Duration, bool) {
	return min(d, maxRecovery), d > 0
}

// recovery is how long until the limit an answer reports is over: Retry-After
// first, then what the body says.
func recovery(headers map[string]string, e StandardError, now time.Time) (time.Duration, bool) {
	if d, ok := ParseRetryAfter(headers, now); ok {
		return d, true
	}
	if e.ResetsAt > 0 {
		secs := min(e.ResetsAt-now.Unix(), int64(maxRecovery/time.Second))
		if d, ok := clampRecovery(time.Duration(secs) * time.Second); ok {
			return d, true
		}
	}
	secs := min(e.ResetsInSeconds, maxRecovery.Seconds())
	return clampRecovery(time.Duration(secs * float64(time.Second)))
}

func lookupHeader(headers map[string]string, name string) string {
	for k, v := range headers {
		if strings.EqualFold(k, name) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
