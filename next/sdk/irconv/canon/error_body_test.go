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
			`{"error":{"code":null,"message":"boom","type":"server_error"}}`},
		{ProtocolResponses, UpstreamError{Message: "boom"}, 500,
			`{"error":{"code":null,"message":"boom","type":"server_error"}}`},
		// Another protocol's type in OpenAI's words, as its status says (t18 D28).
		{ProtocolChat, UpstreamError{Type: "overloaded_error", Message: "busy"}, 529,
			`{"error":{"code":null,"message":"busy","type":"server_error"}}`},
		{ProtocolChat, UpstreamError{Status: 503, Type: "UNAVAILABLE", Message: "busy"}, 503,
			`{"error":{"code":null,"message":"busy","type":"server_error"}}`},
		{ProtocolAnthropic, UpstreamError{Type: "rate_limit_exceeded", Code: "rate_limit_exceeded", Message: "slow"}, 429,
			`{"error":{"message":"slow","type":"rate_limit_error"},"type":"error"}`},
		{ProtocolGemini, UpstreamError{Type: "rate_limit_error", Message: "slow"}, 429,
			`{"error":{"code":429,"message":"slow","status":"RESOURCE_EXHAUSTED"}}`},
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

// ErrorStatus is the one rule for an error without a usable status: its own
// status first, the account's codes and replies to retry a 502 for another
// account, then what the type stands for in any of the three formats, and
// 500 when nothing says.
func TestErrorStatus(t *testing.T) {
	for name, tc := range map[string]struct {
		err  UpstreamError
		want int
	}{
		"own status":            {UpstreamError{Status: 418, Type: "rate_limit_error"}, 418},
		"not an HTTP error":     {UpstreamError{Status: 200, Type: "rate_limit_error"}, 429},
		"retryable":             {UpstreamError{Status: 503, Retryable: true}, 502},
		"anthropic overloaded":  {UpstreamError{Type: "overloaded_error"}, 529},
		"anthropic request":     {UpstreamError{Type: "invalid_request_error"}, 400},
		"openai rate limit":     {UpstreamError{Type: "rate_limit_exceeded"}, 429},
		"openai quota":          {UpstreamError{Type: "insufficient_quota"}, 429},
		"openai server":         {UpstreamError{Type: "server_error"}, 500},
		"google precondition":   {UpstreamError{Type: "FAILED_PRECONDITION"}, 400},
		"google exhausted":      {UpstreamError{Type: "RESOURCE_EXHAUSTED"}, 429},
		"google unavailable":    {UpstreamError{Type: "UNAVAILABLE"}, 503},
		"account's key":         {UpstreamError{Type: "invalid_request_error", Code: "invalid_api_key"}, 502},
		"account deactivated":   {UpstreamError{Type: "invalid_request_error", Code: "account_deactivated"}, 502},
		"request's code":        {UpstreamError{Type: "invalid_request_error", Code: "context_length_exceeded"}, 400},
		"account's, own status": {UpstreamError{Status: 401, Code: "invalid_api_key"}, 401},
		"unknown type":          {UpstreamError{Type: "something_new"}, 500},
		"nothing":               {UpstreamError{}, 500},
	} {
		if got := ErrorStatus(&tc.err); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}

// An OpenAI error keeps its code in the error body: it is what tells the
// account's fault from the request's.
func TestErrorBodyCarriesTheCode(t *testing.T) {
	status, body, ok := ErrorBody(ProtocolResponses, &UpstreamError{Type: "invalid_request_error", Code: "account_deactivated", Message: "gone"})
	if want := `{"error":{"code":"account_deactivated","message":"gone","type":"invalid_request_error"}}`; !ok || status != 502 || string(body) != want {
		t.Fatalf("%d %s", status, body)
	}
	_, body, _ = ErrorBody(ProtocolResponses, &UpstreamError{Status: 429, Message: "slow"})
	if want := `{"error":{"code":null,"message":"slow","type":"rate_limit_error"}}`; string(body) != want {
		t.Fatalf("an error without a code has the type of its status: %s", body)
	}
}
