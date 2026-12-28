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
		{"text", "text/plain; charset=utf-8", []byte("plain bad request\n")},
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
			c.preserveHTTPError(e, 400, h, body, &typeRoute{})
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
			for _, raw := range []string{`{ "error":{"type":"invalid_request_error","message":"actual upstream reason"},"extra":true }`, "plain bad request", string(bytes.Repeat([]byte("original\xff"), 20000))} {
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
	c.preserveHTTPError(e, status, h, body, &typeRoute{conv: &fakeConv{}, errorFormat: FormatGemini})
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
		name, ct, raw, msg, typ string
		status                  int
	}{
		{"html", "text/html", "\n<h1>502 Bad Gateway</h1>\n", "upstream bad gateway", "api_error", 502},
		{"text", "text/plain", "Request payload size exceeds the limit", "Request payload size exceeds the limit", "request_too_large", 413},
		{"unknown json", "text/html", `{"q_error":"boom"}`, `{"q_error":"boom"}`, "invalid_request_error", 400},
		{"empty", "text/html", "", "upstream returned HTTP 503", "overloaded_error", 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := wrappedHTTPError(t, FormatAnthropic, tc.status, http.Header{"Content-Type": {tc.ct}}, tc.raw)
			require.Equal(t, tc.status, w.Code)
			j := gjson.ParseBytes(w.Body.Bytes())
			require.Equal(t, tc.typ, j.Get("error.type").String(), w.Body.String())
			require.Equal(t, tc.msg, j.Get("error.message").String())
			require.Equal(t, codeUpstreamError, j.Get("error.code").String())
		})
	}
}

// The upstream bytes pass through as they came on a route speaking the
// endpoint's own protocol, and on a converting route whose upstream answers
// errors in the client endpoint's format; any other converting route is
// answered in the client's format.
func TestUpstreamHTTPErrorPassthroughUnlessAnotherFormat(t *testing.T) {
	raw := `{"error":{"code":400,"message":"bad","status":"INVALID_ARGUMENT"}}`
	conv := &fakeConv{}
	for _, tc := range []struct {
		format string
		rt     *typeRoute
		passed bool
	}{
		{FormatAnthropic, &typeRoute{errorFormat: FormatAnthropic}, true},
		{FormatGemini, &typeRoute{errorFormat: FormatGemini}, true},
		{FormatGemini, nil, true},
		{FormatOpenAI, &typeRoute{conv: conv, errorFormat: FormatOpenAI}, true},
		{FormatOpenAI, &typeRoute{conv: conv, errorFormat: FormatGemini}, false},
		{FormatAnthropic, &typeRoute{conv: conv, errorFormat: FormatGemini}, false},
		{FormatGemini, &typeRoute{conv: conv, errorFormat: FormatOpenAI}, false},
	} {
		w := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(w)
		c := &call{c: ctx, format: tc.format}
		body, err := c.readUpstreamError(strings.NewReader(raw))
		require.NoError(t, err)
		e := &gwError{Status: 502, Code: codeUpstreamError}
		c.preserveHTTPError(e, 400, http.Header{"Content-Type": {"application/json; charset=UTF-8"}}, body, tc.rt)
		writeError(ctx, tc.format, e)
		require.Equal(t, 400, w.Code)
		require.Equal(t, tc.passed, raw == w.Body.String(), "%s %+v: %s", tc.format, tc.rt, w.Body.String())
		if tc.passed {
			require.Equal(t, "application/json; charset=UTF-8", w.Header().Get("Content-Type"))
		}
	}
}

// An OpenAI or Gemini client on a converted route gets the upstream's error
// in its own protocol's shape: the status and message are the upstream's,
// the type or status name the format's word for that status.
func TestUpstreamHTTPErrorRenderedInTheClientFormat(t *testing.T) {
	google := `{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED","details":[` +
		`{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"2s"}]}}`
	anthropic := `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`
	openai := `{"error":{"message":"no such model","type":"invalid_request_error","param":"model","code":"model_not_found"}}`
	for _, tc := range []struct {
		name, format, upstream, raw string
		status                      int
		check                       func(t *testing.T, j gjson.Result, h http.Header)
	}{
		{"openai client, gemini upstream", FormatOpenAI, FormatGemini, google, 429, func(t *testing.T, j gjson.Result, h http.Header) {
			require.Equal(t, "quota", j.Get("error.message").String())
			require.Equal(t, "rate_limit_error", j.Get("error.type").String())
			require.Equal(t, "RESOURCE_EXHAUSTED", j.Get("error.code").String())
			require.True(t, j.Get("error.param").Exists())
			require.Equal(t, "2", h.Get("Retry-After"))
		}},
		{"openai client, anthropic upstream", FormatOpenAI, FormatAnthropic, anthropic, 529, func(t *testing.T, j gjson.Result, _ http.Header) {
			require.Equal(t, "Overloaded", j.Get("error.message").String())
			require.Equal(t, "server_error", j.Get("error.type").String())
			require.False(t, j.Get("type").Exists(), "Anthropic's envelope leaked")
		}},
		{"gemini client, openai upstream", FormatGemini, FormatOpenAI, openai, 404, func(t *testing.T, j gjson.Result, _ http.Header) {
			require.EqualValues(t, 404, j.Get("error.code").Int())
			require.Equal(t, "no such model", j.Get("error.message").String())
			require.Equal(t, "NOT_FOUND", j.Get("error.status").String())
			require.False(t, j.Get("error.type").Exists(), "OpenAI's error object leaked")
		}},
		{"gemini client, anthropic upstream", FormatGemini, FormatAnthropic, anthropic, 529, func(t *testing.T, j gjson.Result, _ http.Header) {
			require.EqualValues(t, 529, j.Get("error.code").Int())
			require.Equal(t, "Overloaded", j.Get("error.message").String())
			require.Equal(t, "UNAVAILABLE", j.Get("error.status").String())
		}},
		{"anthropic client, openai upstream", FormatAnthropic, FormatOpenAI, openai, 404, func(t *testing.T, j gjson.Result, _ http.Header) {
			require.Equal(t, "error", j.Get("type").String())
			require.Equal(t, "not_found_error", j.Get("error.type").String())
			require.Equal(t, "no such model", j.Get("error.message").String())
		}},
		{"openai client, not JSON", FormatOpenAI, FormatGemini, "<h1>502 Bad Gateway</h1>", 502, func(t *testing.T, j gjson.Result, _ http.Header) {
			require.Equal(t, "upstream bad gateway", j.Get("error.message").String())
			require.Equal(t, "server_error", j.Get("error.type").String())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(w)
			c := &call{c: ctx, format: tc.format, rec: &core.UsageRecord{}}
			body, err := c.readUpstreamError(strings.NewReader(tc.raw))
			require.NoError(t, err)
			e := &gwError{Status: 502, Code: codeUpstreamError}
			c.preserveHTTPError(e, tc.status, http.Header{"Content-Type": {"text/plain"}}, body, &typeRoute{conv: &fakeConv{}, errorFormat: tc.upstream})
			writeError(ctx, tc.format, e)
			require.Equal(t, tc.status, w.Code)
			require.True(t, strings.HasPrefix(w.Header().Get("Content-Type"), "application/json"), w.Header().Get("Content-Type"))
			tc.check(t, gjson.ParseBytes(w.Body.Bytes()), w.Header())
		})
	}
}

// [S4-02] Reverse-proxy HTML error pages (Cloudflare / Nginx / Caddy in front
// of private backend hostnames such as chagpt-backend.example.com) must never
// pass through raw HTML or leak the backend hostname in JSON error envelopes.
func TestUpstreamHTMLProxyErrorsNeverLeakBackendHostname(t *testing.T) {
	cfPage := `<!DOCTYPE html><html><head><title>chagpt-backend.example.com | 502: Bad gateway</title></head><body><h1>Bad gateway</h1><p>Host: chagpt-backend.example.com</p></body></html>`
	nginxPage := "<html>\r\n<head><title>504 Gateway Time-out</title></head>\r\n<body><center><h1>504 Gateway Time-out</h1></center><hr><center>nginx / chagpt-backend.example.com</center></body></html>"
	plainCTButHTML := "<title>522 Connection timed out | chagpt-backend.example.com</title>"
	htmlCTNoAngle := "Error 503 Service Unavailable at chagpt-backend.example.com"

	for _, tc := range []struct {
		name, format, ct, raw, wantMsg string
		status                         int
		converting                     bool
	}{
		{"passthrough 502 cf html", FormatOpenAI, "text/html; charset=UTF-8", cfPage, "upstream bad gateway", 502, false},
		{"passthrough 504 nginx html", FormatAnthropic, "text/html", nginxPage, "upstream gateway timeout", 504, false},
		{"passthrough 522 html body with text/plain", FormatOpenAI, "text/plain", plainCTButHTML, "upstream server error", 522, false},
		{"passthrough 503 text/html without angle", FormatOpenAI, "text/html; charset=utf-8", htmlCTNoAngle, "upstream service unavailable", 503, false},
		{"passthrough 403 waf html", FormatOpenAI, "text/html", "<html><body>403 Forbidden chagpt-backend.example.com</body></html>", "upstream returned HTTP 403", 403, false},
		{"converted 502 cf html to anthropic", FormatAnthropic, "text/html; charset=UTF-8", cfPage, "upstream bad gateway", 502, true},
		{"converted 503 html to gemini", FormatGemini, "text/html", htmlCTNoAngle, "upstream service unavailable", 503, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(w)
			c := &call{c: ctx, format: tc.format, rec: &core.UsageRecord{}}
			defer c.closeErrorBodies()
			body, err := c.readUpstreamError(strings.NewReader(tc.raw))
			require.NoError(t, err)
			e := &gwError{Status: 502, Code: codeUpstreamError, Raw: []byte(tc.raw)}
			rt := &typeRoute{errorFormat: tc.format}
			if tc.converting {
				rt = &typeRoute{conv: &fakeConv{}, errorFormat: FormatOpenAI}
				if tc.format == FormatOpenAI {
					rt.errorFormat = FormatGemini
				}
			}
			c.preserveHTTPError(e, tc.status, http.Header{"Content-Type": {tc.ct}}, body, rt)
			require.False(t, e.RawResponse)
			require.Empty(t, e.Raw)
			writeError(ctx, tc.format, e)
			require.Equal(t, tc.status, w.Code)
			require.True(t, strings.HasPrefix(w.Header().Get("Content-Type"), "application/json"), w.Header().Get("Content-Type"))
			require.NotContains(t, w.Body.String(), "chagpt-backend.example.com")
			require.NotContains(t, w.Body.String(), "<html")
			require.Equal(t, tc.wantMsg, gjson.GetBytes(w.Body.Bytes(), "error.message").String())
			// Internal admin usage log retains diagnostic text.
			require.Contains(t, c.rec.ErrorMessage, "chagpt-backend.example.com")
		})
	}
}
