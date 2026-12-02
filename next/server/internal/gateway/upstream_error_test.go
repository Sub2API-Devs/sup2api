package gateway

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestUpstreamHTTPErrorVerbatim(t *testing.T) {
	for _, tc := range []struct {
		name, ct string
		body     []byte
	}{
		{"json", "application/problem+json", []byte("{ \"error\": {\"type\":\"invalid_request_error\",\"message\":\"actual upstream reason\"} }\n")},
		{"html", "text/html; charset=utf-8", []byte("<h1>bad request</h1>\n")},
		{"empty", "", []byte{}},
		{"binary", "application/octet-stream", []byte{0xff, 0x00, 0x80, 0x0a}},
		{"large", "text/plain", bytes.Repeat([]byte("original\x00\xff"), 20000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(w)
			c := &call{c: ctx, rec: &core.UsageRecord{ErrorMessage: "inferred reason"}}
			defer c.closeErrorBodies()
			body, err := c.readUpstreamError(bytes.NewReader(tc.body))
			require.NoError(t, err)
			e := &gwError{Status: 502, Message: "wrapper", Code: "plugin_override"}
			h := http.Header{"Retry-After": {"7"}}
			if tc.ct != "" {
				h.Set("Content-Type", tc.ct)
			}
			c.preserveHTTPError(e, 400, h, body, false)
			writeError(ctx, FormatAnthropic, e)
			require.Equal(t, 400, w.Code)
			require.True(t, bytes.Equal(tc.body, w.Body.Bytes()), "upstream bytes changed")
			require.Equal(t, tc.ct, w.Header().Get("Content-Type"))
			require.Equal(t, "7", w.Header().Get("Retry-After"))
			if tc.name == "json" {
				require.Equal(t, "actual upstream reason", c.rec.ErrorMessage)
			}
			require.True(t, utf8.ValidString(c.rec.ErrorMessage))
			require.False(t, strings.ContainsRune(c.rec.ErrorMessage, 0))
			if body.file != nil {
				path := body.file.Name()
				c.closeErrorBodies()
				_, err = os.Stat(path)
				require.True(t, os.IsNotExist(err))
			}
		})
	}
}

type failedErrorRead struct{}

func (failedErrorRead) Read([]byte) (int, error) { return 0, errors.New("broken connection") }

func TestUpstreamHTTPErrorReadFailureDoesNotBecomeCompleteBody(t *testing.T) {
	c := &call{}
	defer c.closeErrorBodies()
	b, err := c.readUpstreamError(io.MultiReader(bytes.NewReader(bytes.Repeat([]byte("x"), maxErrorBody+10)), failedErrorRead{}))
	require.Error(t, err)
	require.Nil(t, b)
}

func TestUpstreamHTTPErrorPipelinePreservesBodyAndLogMessage(t *testing.T) {
	for _, policy := range []bool{false, true} {
		t.Run(map[bool]string{false: "plugin", true: "policy"}[policy], func(t *testing.T) {
			e := newEnv(t)
			if policy {
				p := simpleTestPolicy()
				p.RetryEnabled = false
				e.setFailurePolicy(p)
			}
			for _, raw := range []string{`{ "error":{"type":"invalid_request_error","message":"actual upstream reason"},"extra":true }`, "<h1>bad request</h1>", string(bytes.Repeat([]byte("original\xff"), 20000))} {
				e.up.set("acc-1", &upstreamRule{status: 400, body: raw})
				r := e.messages(body(testModel, false))
				require.Equal(t, 400, r.status)
				require.Equal(t, raw, string(r.body))
				require.Equal(t, truncateUTF8(upstreamErrorMessage([]byte(raw)), 1000), e.record().ErrorMessage)
			}
		})
	}
}

// wrappedHTTPError renders raw, an upstream error answer of status on a
// converted route, to a client of format.
func wrappedHTTPError(t *testing.T, format string, status int, h http.Header, raw string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)
	c := &call{c: ctx, format: format, rec: &core.UsageRecord{}}
	defer c.closeErrorBodies()
	body, err := c.readUpstreamError(strings.NewReader(raw))
	require.NoError(t, err)
	e := &gwError{Status: 502, Code: codeUpstreamError, Message: "upstream returned HTTP " + itoa(int64(status))}
	c.preserveHTTPError(e, status, h, body, true)
	writeError(ctx, format, e)
	require.Equal(t, upstreamErrorMessage([]byte(raw)), c.rec.ErrorMessage)
	return w
}

func TestUpstreamHTTPErrorGoogleWrappedForAnthropic(t *testing.T) {
	google := func(code int, status, msg string) string {
		return `{"error":{"code":` + itoa(int64(code)) + `,"message":"` + msg + `","status":"` + status + `"}}`
	}
	for _, tc := range []struct {
		name, raw, typ, code string
		status               int
	}{
		{"400", google(400, "INVALID_ARGUMENT", "bad image"), "invalid_request_error", "INVALID_ARGUMENT", 400},
		{"401", google(401, "UNAUTHENTICATED", "key"), "authentication_error", "UNAUTHENTICATED", 401},
		{"403", google(403, "PERMISSION_DENIED", "denied"), "permission_error", "PERMISSION_DENIED", 403},
		{"404", google(404, "NOT_FOUND", "no model"), "not_found_error", "NOT_FOUND", 404},
		{"413", `{"error":{"code":413,"message":"too big"}}`, "request_too_large", codeUpstreamError, 413},
		{"429", google(429, "RESOURCE_EXHAUSTED", "quota"), "rate_limit_error", "RESOURCE_EXHAUSTED", 429},
		{"500", google(500, "INTERNAL", "oops"), "api_error", "INTERNAL", 500},
		{"503", google(503, "UNAVAILABLE", "overloaded"), "overloaded_error", "UNAVAILABLE", 503},
		{"529", `{"error":{"message":"busy"}}`, "overloaded_error", codeUpstreamError, 529},
		// Google's status outranks the HTTP status it came with.
		{"status wins", google(400, "RESOURCE_EXHAUSTED", "quota"), "rate_limit_error", "RESOURCE_EXHAUSTED", 400},
		// streamGenerateContent answers a list of errors.
		{"list", "[" + google(400, "INVALID_ARGUMENT", "listed") + "]", "invalid_request_error", "INVALID_ARGUMENT", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := wrappedHTTPError(t, FormatAnthropic, tc.status, http.Header{"Content-Type": {"application/json; charset=UTF-8"}}, tc.raw)
			require.Equal(t, tc.status, w.Code)
			require.True(t, strings.HasPrefix(w.Header().Get("Content-Type"), "application/json"))
			j := gjson.ParseBytes(w.Body.Bytes())
			require.Equal(t, "error", j.Get("type").String(), w.Body.String())
			require.Equal(t, tc.typ, j.Get("error.type").String())
			require.Equal(t, tc.code, j.Get("error.code").String())
			require.Equal(t, gjson.Get(strings.Trim(tc.raw, "[]"), "error.message").String(), j.Get("error.message").String())
		})
	}
}

func TestUpstreamHTTPErrorGoogleRetryInfoBecomesRetryAfter(t *testing.T) {
	raw := `{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED","details":[` +
		`{"@type":"type.googleapis.com/google.rpc.QuotaFailure"},` +
		`{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"12.5s"}]}}`
	w := wrappedHTTPError(t, FormatAnthropic, 429, http.Header{}, raw)
	require.Equal(t, "13", w.Header().Get("Retry-After"))
	// The upstream's own Retry-After stands.
	w = wrappedHTTPError(t, FormatAnthropic, 429, http.Header{"Retry-After": {"3"}}, raw)
	require.Equal(t, "3", w.Header().Get("Retry-After"))
}

func TestUpstreamHTTPErrorNonJSONWrappedForAnthropic(t *testing.T) {
	for _, tc := range []struct {
		name, raw, msg, typ string
		status              int
	}{
		{"html", "\n<h1>502 Bad Gateway</h1>\n", "<h1>502 Bad Gateway</h1>", "api_error", 502},
		{"text", "Request payload size exceeds the limit", "Request payload size exceeds the limit", "request_too_large", 413},
		{"unknown json", `{"q_error":"boom"}`, `{"q_error":"boom"}`, "invalid_request_error", 400},
		{"empty", "", "upstream returned HTTP 503", "overloaded_error", 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := wrappedHTTPError(t, FormatAnthropic, tc.status, http.Header{"Content-Type": {"text/html"}}, tc.raw)
			require.Equal(t, tc.status, w.Code)
			j := gjson.ParseBytes(w.Body.Bytes())
			require.Equal(t, tc.typ, j.Get("error.type").String(), w.Body.String())
			require.Equal(t, tc.msg, j.Get("error.message").String())
			require.Equal(t, codeUpstreamError, j.Get("error.code").String())
		})
	}
}

// Only an Anthropic client on a converted route is answered with a wrapped
// error: another endpoint format, or a route speaking the endpoint's own
// protocol, gets the upstream bytes as they came.
func TestUpstreamHTTPErrorPassthroughUnlessAnthropicConverted(t *testing.T) {
	raw := `{"error":{"code":400,"message":"bad","status":"INVALID_ARGUMENT"}}`
	for _, tc := range []struct {
		format    string
		converted bool
	}{{FormatAnthropic, false}, {FormatOpenAI, true}, {FormatGemini, true}, {FormatGemini, false}} {
		w := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(w)
		c := &call{c: ctx, format: tc.format}
		body, err := c.readUpstreamError(strings.NewReader(raw))
		require.NoError(t, err)
		e := &gwError{Status: 502, Code: codeUpstreamError}
		c.preserveHTTPError(e, 400, http.Header{"Content-Type": {"application/json; charset=UTF-8"}}, body, tc.converted)
		writeError(ctx, tc.format, e)
		require.Equal(t, 400, w.Code)
		require.Equal(t, raw, w.Body.String(), "%s converted=%v", tc.format, tc.converted)
		require.Equal(t, "application/json; charset=UTF-8", w.Header().Get("Content-Type"))
	}
}
