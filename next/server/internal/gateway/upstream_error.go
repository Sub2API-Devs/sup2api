package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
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
// On a route speaking the endpoint's own protocol, and on a converting route
// whose upstream endpoint has the client endpoint's error format (OpenAI
// chat and Responses share one), the body passes through verbatim: it is
// already what the client reads, with every member the upstream gave. On a
// converting route with another error format the client cannot read the
// body - the SDKs read error.type or error.status to decide on retries and
// backoff - so the error is read from it with the upstream protocol's
// Reader and rendered in the endpoint's format (renderUpstreamError).
// Either way the attempt was already classified on the upstream status and
// body, so rendering changes no retry, failover or account decision.
func (c *call) preserveHTTPError(e *gwError, status int, h http.Header, body *upstreamErrorBody, rt *typeRoute) {
	if e == nil || body == nil {
		return
	}
	e.Status = replyStatus(e.PluginStatus, status)
	e.Headers = core.ProviderHeaders(h)
	e.Message = upstreamErrorMessage(body.prefix)
	if c.rec != nil {
		c.rec.ErrorMessage = truncateUTF8(e.Message, 1000)
	}
	if isHTMLUpstreamError(e.Status, h, body.prefix) {
		genericMsg := genericUpstreamErrorMessage(e.Status)
		if rt.rendersErrors(c.format) {
			renderUpstreamError(e, c.format, &convert.UpstreamError{Status: e.Status, Message: genericMsg})
			return
		}
		e.Raw, e.RawFile, e.RawResponse, e.ContentType = nil, nil, false, ""
		e.Message = genericMsg
		return
	}
	if rt.rendersErrors(c.format) {
		renderUpstreamError(e, c.format, upstreamErrorOf(c.replyContext(), rt.conv, status, body.prefix))
		return
	}
	e.RawResponse = true
	e.Raw, e.RawFile = body.prefix, body.file
	e.ContentType = h.Get("Content-Type")
}

// isHTMLUpstreamError reports whether an upstream HTTP error response is an
// HTML / markup error page (e.g. from Cloudflare, Nginx, or Caddy in front of
// a private backend host). Such pages must never be echoed verbatim or embedded
// into client JSON error messages, as they leak private reverse-proxy hostnames.
func isHTMLUpstreamError(status int, h http.Header, raw []byte) bool {
	if status < 400 {
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || json.Valid(trimmed) {
		return false
	}
	if trimmed[0] == '<' {
		return true
	}
	ct := strings.ToLower(h.Get("Content-Type"))
	return strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml")
}

func genericUpstreamErrorMessage(status int) string {
	switch status {
	case http.StatusBadGateway:
		return "upstream bad gateway"
	case http.StatusServiceUnavailable:
		return "upstream service unavailable"
	case http.StatusGatewayTimeout:
		return "upstream gateway timeout"
	default:
		if status >= 500 {
			return "upstream server error"
		}
		return "upstream returned HTTP " + itoa(int64(status))
	}
}

// rendersErrors reports whether the upstream error answers of the route are
// rendered in the client endpoint's error format instead of passed through.
func (rt *typeRoute) rendersErrors(format string) bool {
	return rt != nil && rt.conv != nil && !strings.EqualFold(rt.errorFormat, format)
}

// upstreamErrorOf reads the error of an upstream error answer: with the
// Reader of the route's upstream protocol when the conversion goes through
// the IR (a plugin's reader knows its protocol's error body), else as the
// error bodies the core knows (convert.ErrorAnswer).
func upstreamErrorOf(ctx context.Context, conv convert.Converter, status int, raw []byte) *convert.UpstreamError {
	if rep, ok := conv.(convert.Replier); ok {
		if t, err := newIRReply(ctx, rep, false, status); err == nil {
			if _, err := t.read(raw); err == nil && t.failure != nil {
				return t.failure
			}
		}
	}
	return convert.ErrorAnswer(status, raw)
}

// renderUpstreamError makes e the upstream error ue as a client of an
// endpoint with error format format reads it: writeError renders the
// envelope ({"type":"error","error":{...}}, {"error":{message,type,code}},
// Google's {"error":{code,message,status}}) from e's status, type, code and
// message, like every error the core answers itself. The message is the
// upstream's own. The type follows the HTTP status in the format's words;
// for an Anthropic client a Google status name outranks the status it came
// with. The code is the upstream's Google status name unless the plugin
// named a code. The delay the upstream asked for becomes Retry-After when
// it sent no such header.
func renderUpstreamError(e *gwError, format string, ue *convert.UpstreamError) {
	e.Raw, e.RawFile, e.RawResponse, e.ContentType = nil, nil, false, ""
	e.Message = ue.Message
	if e.Message == "" {
		e.Message = "upstream returned HTTP " + itoa(int64(e.Status))
	}
	google := ""
	if googleStatusRe.MatchString(ue.Type) {
		google = ue.Type
	}
	if google != "" && e.Code == codeUpstreamError {
		e.Code = google
	}
	if strings.EqualFold(format, FormatAnthropic) {
		e.Type = anthropicType(e.Status)
		if t, ok := anthropicTypeOfGoogleStatus[google]; ok {
			e.Type = t
		}
	}
	if ue.RetryAfter > 0 && e.Headers.Get("Retry-After") == "" {
		if e.Headers == nil {
			e.Headers = http.Header{}
		}
		e.Headers.Set("Retry-After", strconv.FormatInt(int64(math.Ceil(ue.RetryAfter.Seconds())), 10))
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
