package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// Keep only the classification prefix in memory. Larger HTTP error responses
// are spooled privately and removed when the call finishes, including retries.
type upstreamErrorBody struct {
	prefix []byte
	file   *os.File
}

func (c *call) readUpstreamError(r io.Reader) (*upstreamErrorBody, error) {
	prefix, err := io.ReadAll(io.LimitReader(r, maxErrorBody+1))
	if err != nil {
		return nil, err
	}
	b := &upstreamErrorBody{prefix: prefix}
	if len(prefix) <= maxErrorBody {
		return b, nil
	}
	f, err := os.CreateTemp("", "sub2api-http-error-*")
	if err != nil {
		return nil, err
	}
	c.errorBodies = append(c.errorBodies, f)
	if _, err = io.Copy(f, io.MultiReader(bytes.NewReader(prefix), r)); err != nil {
		return nil, err
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	b.file, b.prefix = f, prefix[:maxErrorBody]
	return b, nil
}

func (c *call) closeErrorBodies() {
	for _, f := range c.errorBodies {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}
	c.errorBodies = nil
}

// Classification controls retries/account state, never the upstream HTTP body.
// The reply keeps the upstream status unless the plugin named another
// (replyStatus). The log message is independent of rendering; parsing it
// cannot rewrite bytes.
//
// converted says the route speaks another protocol than the endpoint. An
// Anthropic client then gets the upstream error in Anthropic's envelope
// (wrapAnthropicHTTPError): the SDKs and Claude Code read error.type to decide
// on retries and backoff, and cannot read another API's body. Every other
// case passes the body through verbatim. Either way the attempt was already
// classified on the upstream status and body, so wrapping changes no retry,
// failover or account decision.
func (c *call) preserveHTTPError(e *gwError, status int, h http.Header, body *upstreamErrorBody, converted bool) {
	if e == nil || body == nil {
		return
	}
	e.Status = replyStatus(e.PluginStatus, status)
	e.Headers = core.ProviderHeaders(h)
	e.Message = upstreamErrorMessage(body.prefix)
	if c.rec != nil {
		c.rec.ErrorMessage = truncateUTF8(e.Message, 1000)
	}
	if converted && strings.EqualFold(c.format, FormatAnthropic) {
		wrapAnthropicHTTPError(e, body.prefix)
		return
	}
	e.RawResponse = true
	e.Raw, e.RawFile = body.prefix, body.file
	e.ContentType = h.Get("Content-Type")
}

// wrapAnthropicHTTPError renders the upstream error raw (another protocol's
// HTTP error body) as {"type":"error","error":{type,message,code}}. The
// message is the upstream's own message, or the whole body (trimmed) when no
// message can be read from it; the type follows the HTTP status, or Google's
// status name when the body carries one; the code is Google's status name
// unless the plugin named a code. A Google RetryInfo delay becomes
// Retry-After when the upstream sent none.
func wrapAnthropicHTTPError(e *gwError, raw []byte) {
	g := readGoogleError(raw)
	e.Raw, e.RawFile, e.RawResponse, e.ContentType = nil, nil, false, ""
	e.Type = anthropicType(e.Status)
	if t, ok := anthropicTypeOfGoogleStatus[g.status]; ok {
		e.Type = t
	}
	if g.status != "" && e.Code == codeUpstreamError {
		e.Code = g.status
	}
	e.Message = g.message
	if e.Message == "" {
		e.Message = strings.ToValidUTF8(strings.TrimSpace(string(raw)), "\uFFFD")
	}
	if e.Message == "" {
		e.Message = "upstream returned HTTP " + itoa(int64(e.Status))
	}
	if g.retryAfter > 0 && e.Headers.Get("Retry-After") == "" {
		if e.Headers == nil {
			e.Headers = http.Header{}
		}
		e.Headers.Set("Retry-After", strconv.FormatInt(g.retryAfter, 10))
	}
}

// anthropicTypeOfGoogleStatus is the Anthropic error type of a Google
// error's status name, which outranks the HTTP status it came with.
var anthropicTypeOfGoogleStatus = map[string]string{
	"INVALID_ARGUMENT":    "invalid_request_error",
	"FAILED_PRECONDITION": "invalid_request_error",
	"OUT_OF_RANGE":        "invalid_request_error",
	"UNAUTHENTICATED":     "authentication_error",
	"PERMISSION_DENIED":   "permission_error",
	"NOT_FOUND":           "not_found_error",
	"RESOURCE_EXHAUSTED":  "rate_limit_error",
	"INTERNAL":            "api_error",
	"UNKNOWN":             "api_error",
	"DEADLINE_EXCEEDED":   "api_error",
	"UNAVAILABLE":         "overloaded_error",
}

// googleStatusRe is the shape of a google.rpc.Code name (INVALID_ARGUMENT),
// the only status read from an error body; it is also a valid client code.
var googleStatusRe = regexp.MustCompile(`^[A-Z][A-Z_]{0,63}$`)

// googleError is what wrapAnthropicHTTPError reads from a Google API error
// body: {"error":{"code","message","status","details":[...]}}, or a list of
// them as streamGenerateContent sometimes answers.
type googleError struct {
	status     string
	message    string // the error's own message, "" when the body has none
	retryAfter int64  // seconds, from a RetryInfo detail; 0 when none
}

func readGoogleError(raw []byte) googleError {
	var out googleError
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return out
	}
	if list, ok := v.([]any); ok && len(list) > 0 {
		v = list[0]
	}
	switch t := v.(type) {
	case string:
		out.message = t
	case map[string]any:
		detail, _ := t["error"].(map[string]any)
		if detail == nil {
			// {"message"} or {"error":"..."}: no Google status or details
			out.message, _ = t["message"].(string)
			if out.message == "" {
				out.message, _ = t["error"].(string)
			}
			return out
		}
		out.message, _ = detail["message"].(string)
		if s, _ := detail["status"].(string); googleStatusRe.MatchString(s) {
			out.status = s
		}
		details, _ := detail["details"].([]any)
		for _, d := range details {
			m, _ := d.(map[string]any)
			if at, _ := m["@type"].(string); !strings.HasSuffix(at, "google.rpc.RetryInfo") {
				continue
			}
			if s, _ := m["retryDelay"].(string); s != "" {
				if d, err := time.ParseDuration(s); err == nil && d > 0 {
					out.retryAfter = int64(math.Ceil(d.Seconds()))
				}
			}
		}
	}
	return out
}

func upstreamErrorMessage(raw []byte) (message string) {
	// PostgreSQL text rejects NUL/invalid UTF-8. Escape only the diagnostic
	// representation; the HTTP response still uses the untouched raw body.
	defer func() {
		message = strings.ToValidUTF8(strings.ReplaceAll(message, "\x00", `\x00`), "\uFFFD")
	}()
	var v any
	if json.Unmarshal(raw, &v) == nil {
		if s, ok := v.(string); ok {
			return s
		}
		if obj, ok := v.(map[string]any); ok {
			if detail, ok := obj["error"].(map[string]any); ok {
				if s, ok := detail["message"].(string); ok {
					return s
				}
			}
			if s, ok := obj["message"].(string); ok {
				return s
			}
			if s, ok := obj["error"].(string); ok {
				return s
			}
		}
	}
	return string(raw)
}
