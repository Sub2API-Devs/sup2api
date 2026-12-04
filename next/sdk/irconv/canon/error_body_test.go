package canon

import "testing"

func TestErrorBody(t *testing.T) {
	for _, tc := range []struct {
		protocol string
		err      UpstreamError
		status   int
		body     string
	}{
		{ProtocolAnthropic, UpstreamError{Status: 429, Type: "rate_limit_error", Message: "slow"}, 429,
			`{"error":{"message":"slow","type":"rate_limit_error"},"type":"error"}`},
		{ProtocolAnthropic, UpstreamError{Type: "invalid_request_error", Message: "bad"}, 400,
			`{"error":{"message":"bad","type":"invalid_request_error"},"type":"error"}`},
		{ProtocolAnthropic, UpstreamError{Message: "cut", Retryable: true}, 502,
			`{"error":{"message":"cut","type":"api_error"},"type":"error"}`},
		{ProtocolChat, UpstreamError{Status: 500, Type: "server_error", Message: "boom"}, 500,
			`{"error":{"code":500,"message":"boom","type":"server_error"}}`},
		{ProtocolResponses, UpstreamError{Message: "boom"}, 502,
			`{"error":{"code":null,"message":"boom","type":"upstream_error"}}`},
		{ProtocolGeminiStream, UpstreamError{Type: "RESOURCE_EXHAUSTED", Message: "quota"}, 429,
			`{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`},
		{ProtocolGemini, UpstreamError{Status: 503, Type: "overloaded_error", Message: "busy"}, 503,
			`{"error":{"code":503,"message":"busy","status":"UNAVAILABLE"}}`},
	} {
		status, body, ok := ErrorBody(tc.protocol, &tc.err)
		if !ok || status != tc.status || string(body) != tc.body {
			t.Errorf("%s %+v: %d %s %v, want %d %s", tc.protocol, tc.err, status, body, ok, tc.status, tc.body)
		}
	}
	if _, _, ok := ErrorBody("acme.chat", &UpstreamError{}); ok {
		t.Error("a protocol that is not built in has an error body")
	}
}
