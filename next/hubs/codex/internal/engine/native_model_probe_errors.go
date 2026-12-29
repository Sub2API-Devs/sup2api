package engine

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

var probeRateLimitErrorCodes = map[string]bool{
	"usage_limit_reached":               true,
	"rate_limit_exceeded":               true,
	"rate_limit_error":                  true,
	"insufficient_quota":                true,
	"spend_limit_reached":               true,
	"usage_not_included":                true,
	"credit_balance_exhausted":          true,
	"organization_usage_limit_exceeded": true,
	"api_key_spend_limit_exceeded":      true,
	"project_spend_limit_exceeded":      true,
	"organization_spend_limit_exceeded": true,
}

func buildHTTPFailureProbeResult(
	res *UpstreamHTTPResult,
	transport, effModel, proxyURL string,
	creds AccountCredentials,
) *TestAccountResult {
	raw := readProbeResultBytes(res, maxProbeErrorBodyBytes)
	if hubcore.IsProxyHTML403(res.StatusCode, res.Headers.Get("Content-Type"), raw) {
		return newProxyHTML403ProbeResult(transport, effModel)
	}
	code, msg := extractUpstreamErrorCodeAndText(raw)
	return &TestAccountResult{
		OK:              false,
		StatusCode:      res.StatusCode,
		Transport:       transport,
		Model:           effModel,
		ResponseModel:   strings.TrimSpace(res.UpstreamModel),
		ErrorCode:       cmp.Or(code, defaultHTTPErrorCode(res.StatusCode)),
		ErrorMessage:    clipRedactedProbeError(cmp.Or(msg, fmt.Sprintf("upstream returned HTTP %d", res.StatusCode)), proxyURL, creds),
		ResponseHeaders: res.Headers,
		ErrorBody:       clipProbeErrorBody(raw),
	}
}

// newProxyHTML403ProbeResult reports the HTML 403 page of a proxy or edge gateway as 502 proxy_error. The page and its
// headers are dropped: they say nothing about the account.
func newProxyHTML403ProbeResult(transport, effModel string) *TestAccountResult {
	proxyErr := hubcore.NewProxyHTML403Error("", 0)
	return &TestAccountResult{
		StatusCode:   proxyErr.HTTPStatus,
		Transport:    transport,
		Model:        effModel,
		ErrorCode:    proxyErr.Code,
		ErrorMessage: proxyErr.Message,
	}
}

func readProbeResultBytes(res *UpstreamHTTPResult, limit int64) []byte {
	if res == nil {
		return nil
	}
	if len(res.BodyBytes) > 0 {
		if int64(len(res.BodyBytes)) > limit {
			return bytes.Clone(res.BodyBytes[:limit])
		}
		return bytes.Clone(res.BodyBytes)
	}
	if res.Body == nil {
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(res.Body, limit))
	return raw
}

func extractUsageTokens(u gjson.Result) (inTok, outTok, reasTok int64) {
	if !u.IsObject() {
		return 0, 0, 0
	}
	return u.Get("input_tokens").Int(), u.Get("output_tokens").Int(), u.Get("output_tokens_details.reasoning_tokens").Int()
}

func extractCompletedOutputText(payload []byte) string {
	outArr := gjson.GetBytes(payload, "response.output")
	if !outArr.IsArray() {
		outArr = gjson.GetBytes(payload, "output")
	}
	if !outArr.IsArray() {
		return ""
	}
	var sb strings.Builder
	for _, item := range outArr.Array() {
		appendOutputItemText(&sb, item)
	}
	return sb.String()
}

func appendOutputItemText(dst *strings.Builder, item gjson.Result) {
	content := item.Get("content")
	if content.Type == gjson.String {
		appendBoundedString(dst, content.Str, maxProbeOutputTextCap)
		return
	}
	for _, part := range content.Array() {
		if t := part.Get("text"); t.Type == gjson.String && t.Str != "" {
			appendBoundedString(dst, t.Str, maxProbeOutputTextCap)
		}
	}
}

func appendBoundedString(dst *strings.Builder, chunk string, maxBytes int) {
	if chunk == "" || dst.Len() >= maxBytes {
		return
	}
	rem := maxBytes - dst.Len()
	if len(chunk) > rem {
		chunk = chunk[:rem]
	}
	dst.WriteString(chunk)
}

func extractUpstreamErrorCodeAndText(raw []byte) (string, string) {
	if len(raw) == 0 || !gjson.ValidBytes(raw) {
		return "", strings.TrimSpace(string(raw))
	}
	var code string
	for _, path := range []string{"error.code", "response.error.code", "detail.code", "code", "error.type", "response.error.type"} {
		if v := gjson.GetBytes(raw, path); v.Type == gjson.String && strings.TrimSpace(v.Str) != "" {
			code = strings.TrimSpace(v.Str)
			break
		}
	}
	if code == "" {
		if v := gjson.GetBytes(raw, "error"); v.Type == gjson.String && !strings.Contains(strings.TrimSpace(v.Str), " ") {
			code = strings.TrimSpace(v.Str)
		}
	}
	for _, path := range []string{"error.message", "response.error.message", "detail.message", "error_description", "detail", "message"} {
		if v := gjson.GetBytes(raw, path); v.Type == gjson.String && strings.TrimSpace(v.Str) != "" {
			return code, strings.TrimSpace(v.Str)
		}
	}
	if errObj := gjson.GetBytes(raw, "error"); errObj.Exists() && errObj.Type != gjson.Null {
		return code, strings.TrimSpace(errObj.String())
	}
	return code, ""
}

func extractEventErrorStatus(payload []byte, code string) int {
	for _, path := range []string{"status", "error.status", "response.error.status", "http_status"} {
		if st := int(gjson.GetBytes(payload, path).Int()); st >= 400 && st <= 599 {
			return st
		}
	}
	lower := strings.ToLower(strings.TrimSpace(code))
	if probeRateLimitErrorCodes[lower] {
		return http.StatusTooManyRequests
	}
	switch lower {
	case "invalid_api_key", "token_expired", "unauthorized", "upstream_auth_rejected":
		return http.StatusUnauthorized
	case "model_not_found", "invalid_model", "unsupported_model", "invalid_request_error":
		return http.StatusBadRequest
	default:
		return 0
	}
}

func extractEventErrorHeaders(payload []byte) http.Header {
	hdrs := parseWSErrorHeaders(payload)
	if len(hdrs) == 0 {
		return nil
	}
	return hdrs
}

func wrapEventErrorBody(payload []byte) []byte {
	if gjson.GetBytes(payload, "error").IsObject() {
		return clipProbeErrorBody(payload)
	}
	if respErr := gjson.GetBytes(payload, "response.error"); respErr.IsObject() {
		if wrapped, err := sjson.SetRawBytes([]byte("{}"), "error", []byte(respErr.Raw)); err == nil {
			return clipProbeErrorBody(wrapped)
		}
	}
	return clipProbeErrorBody(payload)
}

func clipProbeErrorBody(raw []byte) []byte {
	if len(raw) == 0 {
		return nil
	}
	if len(raw) > maxProbeErrorBodyBytes {
		return bytes.Clone(raw[:maxProbeErrorBodyBytes])
	}
	return bytes.Clone(raw)
}

func clipRedactedProbeError(msg, proxyURL string, creds AccountCredentials) string {
	clean := strings.TrimSpace(RedactRuntimeSecrets(msg, proxyURL, creds))
	return textutil.Clip(clean, maxProbeErrorSnippet)
}

func defaultHTTPErrorCode(statusCode int) string {
	switch statusCode {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusUnauthorized:
		return "upstream_auth_rejected"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusUpgradeRequired:
		return "upgrade_required"
	case http.StatusTooManyRequests:
		return "rate_limit_exceeded"
	default:
		if statusCode >= 500 {
			return "upstream_server_error"
		}
		return "upstream_error"
	}
}
