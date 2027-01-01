package acp

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"
)

// What the caller of a request may have written into it.
var echoes = []string{
	"ACCOUNT_DISABLED", "TOS_VIOLATION", "403 ACCOUNT_DISABLED", "HTTP 403 PERMISSION_DENIED TOS_VIOLATION", "VALIDATION_REQUIRED",
	"account has been suspended", "verify your account", "invalid_grant", `oauth2: "invalid_grant" "Bad Request"`,
	"blocked due to the account restrictions", "do not have a valid license", "UNAUTHENTICATED", "quota exceeded 429",
	`{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"reason":"TOS_VIOLATION"}]}}`, `{"reason":"ACCOUNT_DISABLED"}`,
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestQuotedTextOfA400BlamesNobody(t *testing.T) {
	for _, echo := range echoes {
		doc := jsonText(t, map[string]any{"error": map[string]any{"code": 400, "message": "Invalid value: " + echo, "status": "INVALID_ARGUMENT"}})
		quoted := jsonText(t, echo)
		escaped := jsonText(t, doc)
		for form, text := range map[string]string{
			"plain":           "HTTP 400 INVALID_ARGUMENT: invalid value " + echo,
			"quoted":          "HTTP 400: invalid value " + quoted,
			"grpc":            "rpc error: code = InvalidArgument desc = invalid value " + echo,
			"code in words":   "invalid argument (code 400): contents: " + echo,
			"precondition":    "FAILED_PRECONDITION: contents: " + echo,
			"Go API":          "googleapi: Error 400: Invalid value " + echo + ", badRequest",
			"document":        doc,
			"after an URL":    `Post "https://daily-cloudcode-pa.googleapis.com/v1internal": ` + doc,
			"with a prefix":   "Internal error " + doc,
			"in log escapes":  "Internal error " + escaped[1:len(escaped)-1],
			"cut off":         doc[:len(doc)-30],
			"in the details":  "Internal error " + jsonText(t, map[string]any{"details": "rpc error: code = InvalidArgument desc = invalid value " + echo}),
			"document inside": "Internal error " + jsonText(t, map[string]any{"details": doc}),
		} {
			if got := leadingErrorStatus(text); got != 400 {
				t.Errorf("%s, %q: own status %d", form, echo, got)
			}
			if got := ClassifyACPTextError(text, "", 0); got.Status != 400 || got.ReasonCode != "" || got.AuthRevoked || got.ContentBlocked {
				t.Errorf("%s, %q: text gives %+v", form, echo, got)
			}
			for _, line := range []string{"E1229 10:00:00.123456 77 planner.go:42] Run: attempt 1 failed (" + text + ")", "error: " + text} {
				if got := InspectLogDelta(logDir(t, line), 0); got != nil {
					t.Errorf("%s, %q: log gives %+v", form, echo, got)
				}
			}
		}
	}
}

// The quotation is all there is to the message.
func TestBareQuotationOfA400(t *testing.T) {
	for _, text := range []string{
		`FAILED_PRECONDITION: oauth2: "invalid_grant" "Bad Request"`,
		`HTTP 400: {"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"reason":"TOS_VIOLATION"}]}}`,
	} {
		if got := ClassifyACPTextError(text, "", 0); got.Status != 400 {
			t.Errorf("%s: %+v", text, got)
		}
	}
}

func TestErrorsKeepTheirMeaning(t *testing.T) {
	const detail = `"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":`
	for text, want := range map[string]struct {
		status  int
		reason  string
		revoked bool
		blocked bool
	}{
		"HTTP 403 TOS_VIOLATION":       {status: 403, reason: "TOS_VIOLATION"},
		"HTTP 403 VALIDATION_REQUIRED": {status: 403, reason: "VALIDATION_REQUIRED"},
		`HTTP 403 PERMISSION_DENIED TOS_VIOLATION: request had "invalid_argument (code 400)"`:                                       {status: 403, reason: "TOS_VIOLATION"},
		`PermissionDenied: ACCOUNT_DISABLED: invalid argument (code 400)`:                                                           {status: 403, reason: "ACCOUNT_DISABLED"},
		`403 ACCOUNT_DISABLED: invalid argument (code 400)`:                                                                         {status: 403, reason: "ACCOUNT_DISABLED"},
		`{"error":{"code":403,"message":"HTTP 400 INVALID_ARGUMENT","status":"PERMISSION_DENIED",` + detail + `"TOS_VIOLATION"}]}}`: {status: 403, reason: "TOS_VIOLATION"},
		`{"error":{"status":"PERMISSION_DENIED","message":"\"code\": 400",` + detail + `"VALIDATION_REQUIRED"}]}}`:                  {status: 403, reason: "VALIDATION_REQUIRED"},

		`token refresh: oauth2: "invalid_grant" "Bad Request"`:                                                              {status: 401, reason: "AUTH_EXPIRED", revoked: true},
		`oauth2: cannot fetch token: 400 Bad Request Response: {"error":"invalid_grant"}`:                                   {status: 401, reason: "AUTH_EXPIRED", revoked: true},
		`token refresh failed (HTTP 400): invalid_grant`:                                                                    {status: 401, reason: "AUTH_EXPIRED", revoked: true},
		`HTTP 400 Bad Request: oauth2: "invalid_grant" "Token has been expired or revoked."`:                                {status: 401, reason: "AUTH_EXPIRED", revoked: true},
		`HTTP 400 FAILED_PRECONDITION: User location is not supported for the API use.`:                                     {status: 403, reason: "UNSUPPORTED_LOCATION"},
		`{"error":{"code":400,"message":"User location is not supported for the API use.","status":"FAILED_PRECONDITION"}}`: {status: 403, reason: "UNSUPPORTED_LOCATION"},
		`{"error":{"code":400,"message":"no","status":"FAILED_PRECONDITION",` + detail + `"RESTRICTED_NETWORK"}]}}`:         {status: 403, reason: "RESTRICTED_NETWORK"},
		`HTTP 400 {"error":{"code":400,"message":"no",` + detail + `"PUP_ACCOUNT_RESTRICTED"}]}}`:                           {status: 403, reason: "PUP_ACCOUNT_RESTRICTED"},
		`HTTP 400: blocked by content safety filters`:                                                                       {status: 400, blocked: true},
	} {
		check := func(way string, got *ACPError) {
			t.Helper()
			if got == nil || got.Status != want.status || got.ReasonCode != want.reason || got.AuthRevoked != want.revoked || got.ContentBlocked != want.blocked {
				t.Errorf("%s: %s: got %+v", way, text, got)
			}
		}
		check("text", ClassifyACPTextError(text, "", 0))
		check("log", InspectLogDelta(logDir(t, "Run: attempt 1 failed ("+text+")"), 0))
	}
	// The proxy, not Google, answered the CONNECT.
	const refused = `token refresh failed due to network error: proxyconnect tcp: Bad Request`
	if got := InspectLogDelta(logDir(t, refused), 0); got == nil || !got.ProxyUnreachable {
		t.Errorf("%s: %+v", refused, got)
	}
}

// agy's banner is not the answer of a model when the log shows the refused request behind it.
func TestBannerOverA400(t *testing.T) {
	const line = `Run: attempt 1 failed (HTTP 400 INVALID_ARGUMENT: "verify your account")`
	if got := DetectSoftError("⚠ API error (attempt 1): invalid request", logDir(t, line), 0); got == nil || got.Status != 400 || got.ReasonCode != "" {
		t.Errorf("API error: %+v", got)
	}
	if got := DetectSoftError("Verification Required", logDir(t, line), 0); got != nil {
		t.Errorf("a banner the prompt asked for: %+v", got)
	}
}

func TestRPCErrorData(t *testing.T) {
	for data, want := range map[string]string{
		"":                               "Internal error",
		`"HTTP 400: TOS_VIOLATION"`:      "Internal error HTTP 400: TOS_VIOLATION",
		`{"details":"HTTP 400: denied"}`: `Internal error {"details":"HTTP 400: denied"}`,
	} {
		if got := (&rpcErrorObj{Message: "Internal error", Data: json.RawMessage(data)}).text(); got != want {
			t.Errorf("%s: %q", data, got)
		}
	}
}

func TestOnlyGoogleProvesTheProxy(t *testing.T) {
	for out, reached := range map[string]bool{
		"HTTP/1.1 401 Unauthorized": false,
		"not logged in":             false,
		`{"status":"ERROR","error":"HTTP/1.1 401 Unauthorized"}`:                                            false,
		`Post "https://oauth2.googleapis.com/token": Unauthorized`:                                          false,
		`oauth2: cannot fetch token: Post "https://oauth2.googleapis.com/token": HTTP/1.1 401 Unauthorized`: false,
		`saved token invalid`: false,
		`Post "https://daily-cloudcode-pa.googleapis.com": oauth2: "invalid_grant" "Bad Request"`:      true,
		`{"status":"ERROR","error":"token refresh failed: oauth2: \"invalid_grant\" \"Bad Request\""}`: true,
		`rpc error: code = Unauthenticated desc = Request had invalid credentials`:                     true,
		`Request had invalid authentication credentials. Expected OAuth 2 access token`:                true,
		`https://daily-cloudcode-pa.googleapis.com/v1internal:loadCodeAssist: 401 UNAUTHENTICATED`:     true,
	} {
		err := classifyProxyTest(out, io.ErrUnexpectedEOF)
		if reached {
			if err != nil {
				t.Errorf("%s: %v", out, err)
			}
			continue
		}
		wantACPError(t, err, 502, "PROXY_UNREACHABLE")
	}
}

func TestUnusableProxyReasons(t *testing.T) {
	for _, tc := range []struct {
		out    string
		runErr error
		reason string
	}{
		{`Post "https://oauth2.googleapis.com/token": Proxy Authentication Required`, io.ErrUnexpectedEOF, "PROXY_AUTH_REQUIRED"},
		{`Post "https://oauth2.googleapis.com/token": Proxy Authorization Required`, io.ErrUnexpectedEOF, "PROXY_AUTH_REQUIRED"},
		{`proxyconnect tcp: dial tcp 198.51.100.1:80: i/o timeout`, io.ErrUnexpectedEOF, "PROXY_TIMEOUT"},
		{"", context.DeadlineExceeded, "PROXY_TIMEOUT"},
		{"proxyconnect tcp: dial tcp 198.51.100.1:80: connect: connection refused", io.ErrUnexpectedEOF, "PROXY_UNREACHABLE"},
		{`socks connect tcp 198.51.100.1:1080->oauth2.googleapis.com:443: general SOCKS server failure`, io.ErrUnexpectedEOF, "PROXY_UNREACHABLE"},
	} {
		wantACPError(t, classifyProxyTest(tc.out, tc.runErr), 502, tc.reason)
	}
}

func TestAttachmentsInTheSystemInstruction(t *testing.T) {
	for _, key := range []string{"systemInstruction", "system_instruction"} {
		for part, bad := range map[string]string{
			`{"text":"be brief"}`: "",
			`{"inlineData":{"mimeType":"image/png","data":"AAAA"}}`:         "",
			`{"inline_data":{"mime_type":"application/pdf","data":"AAAA"}}`: "application/pdf",
			`{"fileData":{"fileUri":"gs://b/o"}}`:                           "fileData",
		} {
			req := textRequest("hi")
			var content map[string]any
			if err := json.Unmarshal([]byte(`{"parts":[`+part+`]}`), &content); err != nil {
				t.Fatal(err)
			}
			req[key] = content
			if got, found := InspectUnsupportedACPMedia(req); got != bad || found != (bad != "") {
				t.Errorf("%s %s: %q %v", key, part, got, found)
			}
		}
	}
}

func TestLoginThroughAnUnreachableProxy(t *testing.T) {
	const printed = `Post "https://oauth2.googleapis.com/token": proxyconnect tcp: dial tcp 127.0.0.1:42900: connect: connection refused`
	s := &loginSession{output: &loginOutput{raw: []byte(printed)}}
	wantACPError(t, s.failure(0, ""), 502, "PROXY_UNREACHABLE")
}

// Nobody reads what is typed: the exchange ends with its context and the write with the terminal.
func TestTypingToAWedgedLogin(t *testing.T) {
	t.Parallel()
	reader, writer := io.Pipe()
	ended := make(chan struct{})
	s := &loginSession{terminal: &terminal{input: signalingWriter{writer, ended}, enter: "\r"}, exited: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := s.enter(ctx, "code"); err != context.DeadlineExceeded {
		t.Fatalf("got %v", err)
	}
	_ = reader.Close()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the write goes on after the terminal was closed")
	}
}

type signalingWriter struct {
	io.WriteCloser
	ended chan struct{}
}

func (w signalingWriter) Write(p []byte) (int, error) {
	defer close(w.ended)
	return w.WriteCloser.Write(p)
}
