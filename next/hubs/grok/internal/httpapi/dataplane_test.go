package httpapi_test

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/tidwall/gjson"
)

const responsesBody = `{"model":"grok-4.6","input":"hi","stream":true}`

func TestForwardLooksLikeTheOfficialClient(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	r := e.want(e.do("POST", "/v1/responses", acc.key, responsesBody, "Connection", "X-Hop", "X-Hop", "1", "X-Forwarded-For", "10.1.2.3"), 200)
	if !strings.Contains(string(r.Body), `"delta":"pong"`) || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("answer = %v %s", r.Header, r.Body)
	}
	got := e.xai.last(t, "/v1/responses")
	for name, want := range map[string]string{
		"Authorization": "Bearer at-1", "User-Agent": "grok-shell/1.0.45 (linux; x86_64)", "X-Grok-Client-Version": "1.0.45",
		"X-Grok-Client-Identifier": "grok-shell", "X-Xai-Token-Auth": "xai-grok-cli", "X-Grok-User-Id": "user-1",
		"Accept": "text/event-stream", "X-Grok-Model-Override": "grok-4.6",
	} {
		if v := got.Header.Get(name); v != want {
			t.Errorf("%s = %q, want %q", name, v, want)
		}
	}
	for name := range got.Header {
		if strings.HasPrefix(name, "X-Forwarded") || strings.HasPrefix(name, "X-Hop") || strings.HasPrefix(name, "X-Grok-Hub") {
			t.Errorf("%s reached xAI", name)
		}
	}
	conv := got.Header.Get("X-Grok-Conv-Id")
	if len(conv) != 36 || conv[14] != '7' || got.Header.Get("X-Grok-Session-Id") != conv || got.Header.Get("X-Grok-Turn-Idx") != "1" ||
		gjson.GetBytes(got.Body, "prompt_cache_key").String() != conv {
		t.Errorf("conversation: %v %s", got.Header, got.Body)
	}
	if got.Header.Get("X-Grok-Agent-Id")[14] != '5' {
		t.Errorf("agent = %s", got.Header.Get("X-Grok-Agent-Id"))
	}
	e.want(e.do("POST", "/v1/responses", acc.key, responsesBody), 200)
	if again := e.xai.last(t, "/v1/responses").Header; again.Get("X-Grok-Conv-Id") != conv || again.Get("X-Grok-Turn-Idx") != "2" {
		t.Errorf("second turn: %v", again)
	}
	if gjson.GetBytes(got.Body, "store").Raw != "false" || gjson.GetBytes(got.Body, "include.0").String() != "reasoning.encrypted_content" {
		t.Errorf("body = %s", got.Body)
	}

	e.xai.on("/v1/chat/completions", sse(`{"id":"c","choices":[]}`, `[DONE]`))
	e.want(e.do("POST", "/v1/chat/completions", acc.key, `{"model":"m","messages":[],"stream":true}`), 200)
	if got := e.xai.last(t, "/v1/chat/completions"); !gjson.GetBytes(got.Body, "stream_options.include_usage").Bool() {
		t.Errorf("chat body = %s", got.Body)
	}
	e.want(e.do("POST", "/v1/responses", acc.key, `not json`), 400)
}

func TestDataplaneAuthentication(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	other := e.importAccount(map[string]any{"user_id": "user-2", "email": "b@example.com"})
	const header = "X-Grok-Hub-Account-Id"
	e.wantError(e.do("GET", "/v1/models", "", ""), 401, "unauthorized")
	e.want(e.do("GET", "/v1/models", "gkh_ak_unknown", ""), 401)
	e.wantError(e.do("GET", "/v1/models", e.admin, ""), 403, "account_key_required")
	e.wantError(e.do("GET", "/v1/models", acc.key, "", header, fmt.Sprint(other.id)), 403, "cross_account_denied")
	e.wantError(e.do("GET", "/v1/models", e.admin, "", header, "999"), 404, "account_not_found")
	e.xai.on("/v1/models", answer(200, `{"data":[{"id":"grok-4.6"}]}`, "Set-Cookie", "cf=1; Path=/; Max-Age=600"))
	r := e.want(e.do("GET", "/v1/models", e.admin, "", header, fmt.Sprint(acc.id)), 200)
	if r.get("data.0.id").String() != "grok-4.6" || r.Header.Get("Set-Cookie") != "" {
		t.Errorf("models = %v %s", r.Header, r.Body)
	}
	// The official client has no cookie jar.
	e.want(e.do("GET", "/v1/models", acc.key, "", "Cookie", "mine=1"), 200)
	if got := e.xai.last(t, "/v1/models").Header.Values("Cookie"); got != nil {
		t.Errorf("cookies = %q", got)
	}
}

func TestMediaPassesThrough(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	audio := bytes.Repeat([]byte{0, 0xff, '\n', 0x80, 'd'}, 20_000)
	for _, prefix := range []string{"/v1", "/grok/v1"} {
		e.xai.on("/v1/tts", answer(200, string(audio), "Content-Type", "audio/mpeg"))
		r := e.want(e.do("POST", prefix+"/tts", acc.key, `{"text":"hi","voice_id":"eve"}`), 200)
		if !bytes.Equal(r.Body, audio) || r.Header.Get("Content-Type") != "audio/mpeg" || r.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("tts: %d bytes, headers %v", len(r.Body), r.Header)
		}
		e.xai.on("/v1/tts", answer(400, `{"error":{"message":"unknown voice"}}`))
		e.wantError(e.do("POST", prefix+"/tts", acc.key, `{}`), 400, "invalid_request")

		multipart := "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.wav\"\r\n\r\n" + string(audio[:999]) + "\r\n--b--\r\n"
		e.xai.on("/v1/stt", answer(200, `{"text":"hello"}`))
		e.want(e.do("POST", prefix+"/stt", acc.key, multipart, "Content-Type", "multipart/form-data; boundary=b"), 200)
		if got := e.xai.last(t, "/v1/stt"); string(got.Body) != multipart || got.Header.Get("Content-Type") != "multipart/form-data; boundary=b" {
			t.Error("the form changed on its way")
		}
		e.want(e.do("POST", prefix+"/stt", acc.key, `{"url":"https://example.com/a.wav"}`), 200)

		for _, action := range []string{"/videos/generations", "/videos/edits", "/videos/extensions"} {
			e.xai.on("/v1"+action, answer(200, `{"request_id":"v1"}`))
			e.want(e.do("POST", prefix+action, acc.key, `{"model":"grok-imagine-video"}`), 200)
		}
		e.xai.on("/v1/videos/v1", answer(202, `{"status":"pending"}`))
		e.want(e.do("GET", prefix+"/videos/v1", acc.key, ""), 202)
	}
	for _, path := range []string{"/v1/images/generations", "/v1/images/edits"} {
		e.xai.on(path, answer(200, `{"data":[]}`))
		e.want(e.do("POST", path, acc.key, `{"model":"grok-imagine"}`), 200)
		if h := e.xai.last(t, path).Header; h.Get("User-Agent") != "xai-grok-build/1.0.45" || h.Get("X-Grok-Session-Id") == "" || h.Get("X-Grok-Turn-Idx") != "" {
			t.Errorf("%s: %v", path, h)
		}
	}
}

func TestDeflateIsUndone(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	const plain = `{"data":[{"id":"grok-4.6"}]}`
	encode := map[string]func(io.Writer) io.WriteCloser{
		"zlib": func(w io.Writer) io.WriteCloser { return zlib.NewWriter(w) },
		"raw":  func(w io.Writer) io.WriteCloser { z, _ := flate.NewWriter(w, 5); return z },
	}
	for name, enc := range encode {
		var buf bytes.Buffer
		z := enc(&buf)
		_, _ = io.WriteString(z, plain)
		_ = z.Close()
		e.xai.on("/v1/models", answer(200, buf.String(), "Content-Encoding", "deflate"))
		r := e.want(e.do("GET", "/v1/models", acc.key, ""), 200)
		if string(r.Body) != plain || r.Header.Get("Content-Encoding") != "" {
			t.Errorf("%s: %v %q", name, r.Header, r.Body)
		}
	}
}

func TestErrorContract(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	for _, tc := range []struct {
		name    string
		answer  http.HandlerFunc
		status  int
		code    string
		account string // status of the account afterwards
		noted   bool   // recorded as its last error
	}{
		{"html 403", answer(403, "<html></html>", "Content-Type", "text/html"), 502, "proxy_error", "active", true},
		{"challenge 403", answer(403, `{"error":{"code":"account_banned"}}`, "Cf-Mitigated", "challenge"), 502, "proxy_error", "active", true},
		{"restricted network", answer(403, `{"error":"RESTRICTED_NETWORK"}`), 502, "proxy_error", "active", true},
		{"json 403", answer(403, `{"error":"Content violates usage guidelines."}`), 400, "content_policy_violation", "active", false},
		{"bad request", answer(400, `{"error":{"message":"bad field","param":"input"}}`), 400, "invalid_request", "active", false},
		{"unprocessable", answer(422, `{"error":"no"}`), 422, "invalid_request", "active", false},
		{"rate limit", answer(429, `{"error":"slow down"}`), 429, "rate_limited", "active", true},
		{"credits", answer(429, `{"error":{"code":"insufficient_quota","message":"out of credits"}}`), 429, "account_quota_exhausted", "rate_limited", true},
		{"payment", answer(402, `{"error":"pay"}`), 429, "account_quota_exhausted", "rate_limited", true},
		{"spending limit", answer(403, `{"code":"personal-team-blocked:spending-limit","error":"limit"}`), 429, "account_quota_exhausted", "rate_limited", true},
		{"model quota", answer(429, `{"error":{"code":"model_quota_exhausted","message":"used up"}}`), 429, "model_quota_exhausted", "active", true},
		{"banned", answer(403, `{"error":{"code":"account_suspended","message":"bye","appeal_url":"https://x.ai/appeal"}}`), 403, "account_banned", "error", true},
		{"verification", answer(403, `{"error":{"code":"verification_required","message":"verify","verify_url":"https://x.ai/verify"}}`), 403, "verification_required", "error", true},
		{"server error", answer(500, `oops`), 502, "upstream_bad_gateway", "active", true},
	} {
		// Whatever the account's status is, the call goes out, and a success makes it active again.
		e.xai.on("/v1/models", answer(200, `{}`))
		e.want(e.do("GET", "/v1/models", acc.key, ""), 200)
		if status, last := e.status(acc.id); status != "active" || last != "" {
			t.Fatalf("before %s: status %s, last error %q", tc.name, status, last)
		}
		e.xai.on("/v1/responses", tc.answer)
		r := e.do("POST", "/v1/responses", acc.key, responsesBody, "X-Grok-Hub-Upstream-Model", "Alias/Grok")
		if r.Status != tc.status || r.get("error.code").String() != tc.code || len(r.Body) >= 4096 {
			t.Errorf("%s: %d %s", tc.name, r.Status, r.Body)
			continue
		}
		status, last := e.status(acc.id)
		if status != tc.account || (last != "") != tc.noted {
			t.Errorf("%s: account status %s, last error %q", tc.name, status, last)
		}
		switch tc.code {
		case "rate_limited":
			if r.Header.Get("Retry-After") != "15" {
				t.Errorf("%s: Retry-After %q", tc.name, r.Header.Get("Retry-After"))
			}
		case "model_quota_exhausted":
			if r.get("error.model").String() != "Alias/Grok" {
				t.Errorf("model = %s", r.Body)
			}
		case "account_banned":
			if r.get("error.appeal_url").String() != "https://x.ai/appeal" {
				t.Errorf("appeal = %s", r.Body)
			}
		case "verification_required":
			if r.get("error.verify_url").String() != "https://x.ai/verify" {
				t.Errorf("verify = %s", r.Body)
			}
		}
	}
}

func TestRejectedTokenIsRefreshedOnce(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(map[string]any{"principal_type": "Team", "principal_id": "team-1"})
	e.xai.on("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer at-new" {
			answer(401, `{"error":"expired"}`)(w, r)
			return
		}
		answer(200, `{"data":[]}`)(w, r)
	})
	e.xai.on("/oauth2/token", answer(200, `{"access_token":"at-new","refresh_token":"rt-new","expires_in":21600}`))
	e.want(e.do("GET", "/v1/models", acc.key, ""), 200)
	f := form(t, e.xai.last(t, "/oauth2/token"))
	if f.Get("refresh_token") != "rt-1" || f.Get("principal_type") != "Team" || f.Get("principal_id") != "team-1" {
		t.Errorf("refresh = %v", f)
	}
	e.want(e.do("GET", "/v1/models", acc.key, ""), 200)
	if n := len(e.xai.seen("/oauth2/token")); n != 1 {
		t.Errorf("%d refreshes, want 1", n)
	}

	// The refresh itself is refused for good: the login is gone. The next call is still sent.
	e.xai.on("/v1/models", answer(401, `{"error":"revoked"}`))
	e.xai.on("/oauth2/token", answer(503, ``))
	e.wantError(e.do("GET", "/v1/models", acc.key, ""), 503, "upstream_refresh_transient")
	if status, _ := e.status(acc.id); status != "active" {
		t.Errorf("status after a transient failure = %s", status)
	}
	e.xai.on("/oauth2/token", answer(400, `{"error":"invalid_grant"}`))
	time.Sleep(10 * time.Millisecond)
	r := e.do("GET", "/v1/models", acc.key, "")
	for i := 0; i < 50 && r.get("error.code").String() == "upstream_refresh_transient"; i++ { // backoff after the failure above
		time.Sleep(200 * time.Millisecond)
		r = e.do("GET", "/v1/models", acc.key, "")
	}
	e.wantError(r, 401, "upstream_auth_rejected")
	if status, _ := e.status(acc.id); status != "auth_expired" {
		t.Errorf("status = %s", status)
	}
	e.xai.on("/v1/models", answer(200, `{}`))
	e.want(e.do("GET", "/v1/models", acc.key, ""), 200)
	if status, _ := e.status(acc.id); status != "active" {
		t.Errorf("status after a success = %s", status)
	}
}

func TestAccountTest(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	path := fmt.Sprintf("/api/v1/accounts/%d/test", acc.id)
	r := e.want(e.do("POST", path, e.admin, `{"model":"grok-4.6"}`), 200)
	if !r.get("data.ok").Bool() || r.get("data.output_text").String() != "pong" || r.get("data.input_tokens").Int() != 3 {
		t.Errorf("test = %s", r.Body)
	}
	if r.get("data.protocol").String() != "responses" {
		t.Errorf("default protocol = %s", r.Body)
	}
	conv := e.xai.last(t, "/v1/responses").Header.Get("X-Grok-Conv-Id")
	e.want(e.do("POST", path, e.admin, ``), 200)
	if again := e.xai.last(t, "/v1/responses").Header.Get("X-Grok-Conv-Id"); conv == "" || again == conv {
		t.Errorf("two tests share the conversation %q", conv)
	}
	e.xai.on("/v1/chat/completions", sse(`{"model":"grok-4.6-x","choices":[{"delta":{"content":"po"}}]}`, `{"choices":[{"delta":{"content":"ng"}}]}`,
		`{"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":2}}`, `[DONE]`))
	r = e.want(e.do("POST", path, e.admin, `{"protocol":"chat","prompt":"say pong"}`), 200)
	if !r.get("data.ok").Bool() || r.get("data.protocol").String() != "chat" || r.get("data.output_text").String() != "pong" ||
		r.get("data.response_model").String() != "grok-4.6-x" || r.get("data.input_tokens").Int() != 4 || r.get("data.output_tokens").Int() != 2 {
		t.Errorf("chat test = %s", r.Body)
	}
	if got := e.xai.last(t, "/v1/chat/completions"); gjson.GetBytes(got.Body, "messages.0.content").String() != "say pong" {
		t.Errorf("chat body = %s", got.Body)
	}
	e.xai.on("/v1/chat/completions", sse(`{"error":{"code":"insufficient_quota","message":"out of credits"}}`))
	if r = e.want(e.do("POST", path, e.admin, `{"protocol":"chat"}`), 200); r.get("data.ok").Bool() || r.get("data.error_code").String() != "account_quota_exhausted" {
		t.Errorf("failed chat test = %s", r.Body)
	}
	e.want(e.do("POST", path, e.admin, `{"protocol":"grpc"}`), 400)
	e.xai.on("/v1/responses", answer(403, "<html></html>", "Content-Type", "text/html"))
	r = e.want(e.do("POST", path, e.admin, ``), 200)
	if r.get("data.ok").Bool() || r.get("data.status_code").Int() != 502 || r.get("data.error_code").String() != "proxy_error" {
		t.Errorf("failed test = %s", r.Body)
	}
}

func TestCallersDoNotShareConversations(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	conversation := func(body string, header ...string) string {
		e.t.Helper()
		e.want(e.do("POST", "/v1/responses", acc.key, body, header...), 200)
		return e.xai.last(t, "/v1/responses").Header.Get("X-Grok-Conv-Id")
	}
	const seeded = `{"model":"m","input":"hi","stream":true,"prompt_cache_key":"same"}`
	alice, bob := e.caller(acc, 1, 11, false), e.caller(acc, 2, 22, false)
	a := conversation(seeded, alice...)
	if again := conversation(seeded, alice...); again != a {
		t.Error("one conversation got two IDs")
	}
	if b := conversation(seeded, bob...); b == a {
		t.Error("two callers share a conversation")
	}
	if p := conversation(seeded, e.caller(acc, 1, 11, true)...); p == a {
		t.Error("a health check used a caller's conversation")
	}
	// Claims with a bad signature count for nothing.
	forged := append([]string{}, alice...)
	forged[len(forged)-1] = strings.Repeat("0", 64)
	if f := conversation(seeded, forged...); f == a {
		t.Error("a forged caller got into a conversation")
	}

	const follow = `{"model":"m","input":"more","stream":true,"previous_response_id":"resp_1"}`
	e.xai.on("/v1/responses", sse(`{"type":"response.completed","response":{"id":"resp_1"}}`))
	a = conversation(seeded, alice...)
	if got := conversation(follow, alice...); got != a {
		t.Error("a follow-up left its conversation")
	}
	r := e.wantError(e.do("POST", "/v1/responses", acc.key, follow, bob...), 400, "invalid_request")
	if r.get("error.param").String() != "previous_response_id" {
		t.Errorf("foreign follow-up = %s", r.Body)
	}
	if r := e.do("GET", "/api/v1/overview", e.admin, ""); r.get("data.active_sessions").Int() < 2 || r.get("data.total_accounts").Int() != 1 {
		t.Errorf("overview = %s", r.Body)
	}
}

func TestBrokenAnswersAreVisible(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	breakAfter := func(contentType, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", contentType)
			_, _ = io.WriteString(w, body)
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}
	}
	e.xai.on("/v1/tts", breakAfter("audio/mpeg", "half"))
	if r := e.do("POST", "/v1/tts", acc.key, `{}`); r.Err == nil {
		t.Errorf("half an audio file looks complete: %q", r.Body)
	}
	e.xai.on("/v1/responses", breakAfter("text/event-stream", "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n"))
	r := e.do("POST", "/v1/responses", acc.key, responsesBody)
	if r.Err != nil || !strings.Contains(string(r.Body), `"type":"error"`) || !strings.Contains(string(r.Body), "upstream_bad_gateway") {
		t.Errorf("broken stream = %v %s", r.Err, r.Body)
	}
	if _, last := e.status(acc.id); last == "" {
		t.Error("the broken stream was not recorded")
	}

	e.xai.on("/v1/responses", sse(`{"type":"response.failed","response":{"id":"r","error":{"code":"insufficient_quota","message":"out of credits"}}}`))
	r = e.do("POST", "/v1/responses", acc.key, responsesBody)
	event := gjson.ParseBytes(bytes.TrimPrefix(bytes.TrimSpace(r.Body), []byte("data: ")))
	if event.Get("response.error.code").String() != "account_quota_exhausted" || event.Get("response.error.resets_in_seconds").Int() <= 0 {
		t.Errorf("failed stream = %s", r.Body)
	}
	if status, _ := e.status(acc.id); status != "rate_limited" {
		t.Errorf("status = %s", status)
	}
}

func TestConcurrentCallsShareOneRefresh(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	var refreshes atomic.Int32
	e.xai.on("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer at-new" {
			answer(401, `{}`)(w, r)
			return
		}
		answer(200, `{}`)(w, r)
	})
	e.xai.on("/oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		refreshes.Add(1)
		answer(200, `{"access_token":"at-new","refresh_token":"rt-new","expires_in":21600}`)(w, r)
	})
	results := make(chan int, 8)
	for range cap(results) {
		go func() {
			req, _ := http.NewRequest("GET", e.http.URL+"/v1/models", nil)
			req.Header.Set("Authorization", "Bearer "+acc.key)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				results <- 0
				return
			}
			_ = resp.Body.Close()
			results <- resp.StatusCode
		}()
	}
	for range cap(results) {
		if status := <-results; status != 200 {
			t.Errorf("status = %d", status)
		}
	}
	if n := refreshes.Load(); n != 1 {
		t.Errorf("%d refreshes, want 1", n)
	}
}

func TestEarlyRefreshRefusalKeepsAWorkingLogin(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(map[string]any{"expires_at": time.Now().Add(2 * time.Minute).Unix()})
	e.xai.on("/oauth2/token", answer(400, `{"error":"invalid_grant"}`))
	headers := func() http.Header {
		e.want(e.do("POST", "/v1/responses", acc.key, responsesBody), 200)
		return e.xai.last(t, "/v1/responses").Header
	}
	first := headers()
	if len(e.xai.seen("/oauth2/token")) == 0 {
		t.Fatal("an expiring token was not refreshed")
	}
	if again := headers(); first.Get("Authorization") != "Bearer at-1" || again.Get("X-Grok-Conv-Id") != first.Get("X-Grok-Conv-Id") {
		t.Error("a refusal before the expiry cost the account its session")
	}
}

func TestAnotherProxyIsAnotherClient(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	ids := func() (string, string) {
		e.want(e.do("POST", "/v1/responses", acc.key, responsesBody), 200)
		h := e.xai.last(t, "/v1/responses").Header
		return h.Get("X-Grok-Conv-Id"), h.Get("X-Grok-Session-Id")
	}
	conv, session := ids()
	path := fmt.Sprintf("/api/v1/accounts/%d", acc.id)
	e.want(e.do("PATCH", path, e.admin, `{"name":"only a name"}`), 200)
	if c, s := ids(); c != conv || s != session {
		t.Error("a new name reset the sessions")
	}
	for _, change := range []string{`{"client_version":"1.0.50"}`, `{"client_identifier":"grok-tui"}`, `{"user_agent":"x/1"}`, `{"base_url":"` + e.xai.URL + `/v1"}`} {
		e.want(e.do("PATCH", path, e.admin, change), 200)
		c, s := ids()
		if c == conv || s == session {
			t.Errorf("%s kept the sessions", change)
		}
		conv, session = c, s
	}
	e.want(e.do("PATCH", path, e.admin, `{"proxy_url":"http://127.0.0.1:9"}`), 200)
	e.want(e.do("PATCH", path, e.admin, `{"clear_proxy":true}`), 200)
	if c, s := ids(); c == conv || s == session {
		t.Error("the sessions of the old exit are still in use")
	}
}

// The weekly billing answer is the one with the window the account waits for: a round without it must not replace that
// window with the calendar month.
func TestTheQuotaWindowOutlivesAFailedBillingQuery(t *testing.T) {
	e := newEnv(t)
	weekly := time.Now().Add(3 * 24 * time.Hour).UTC()
	month := `{"config":{"monthlyLimit":{"val":15000},"used":{"val":1200},"billingPeriodEnd":"` + time.Now().Add(22*24*time.Hour).UTC().Format(time.RFC3339) + `"}}`
	var weeklyDown atomic.Bool
	e.xai.on("/v1/billing", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Query().Get("format") != "credits":
			answer(200, month)(w, r)
		case weeklyDown.Load():
			answer(503, `{}`)(w, r)
		default:
			answer(200, `{"config":{"currentPeriod":{"type":"PERIOD_TYPE_WEEKLY","end":"`+weekly.Format(time.RFC3339)+`"},"creditUsagePercent":50}}`)(w, r)
		}
	})
	acc := e.importAccount(nil)
	weeklyDown.Store(true)
	e.want(e.do("GET", "/api/v1/account/usage", acc.key, ""), 503)
	e.queryMonth(acc.id) // the month alone is readable
	for _, refusal := range []http.HandlerFunc{answer(402, `{"error":"pay"}`), answer(429, `{"code":"personal-team-blocked:spending-limit","error":"limit"}`)} {
		e.xai.on("/v1/responses", refusal)
		r := e.wantError(e.do("POST", "/v1/responses", acc.key, responsesBody), 429, "account_quota_exhausted")
		seconds, _ := strconv.Atoi(r.Header.Get("Retry-After"))
		if left := time.Until(weekly).Seconds(); float64(seconds) < left-60 || float64(seconds) > left+60 {
			t.Errorf("Retry-After = %d s, want about %.0f", seconds, left)
		}
	}
}

func TestBrotliStream(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	const events = "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\"}}\n\n"
	var buf bytes.Buffer
	z := brotli.NewWriter(&buf)
	_, _ = io.WriteString(z, events)
	_ = z.Close()
	e.xai.on("/v1/responses", answer(200, buf.String(), "Content-Type", "text/event-stream", "Content-Encoding", "br"))
	if r := e.want(e.do("POST", "/v1/responses", acc.key, responsesBody), 200); string(r.Body) != events || r.Header.Get("Content-Encoding") != "" {
		t.Errorf("answer = %v %q", r.Header, r.Body)
	}
}

// Every event must come out as soon as it was sent, not when the stream ends.
func TestBrotliIsDecodedAsItArrives(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	const created = "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n"
	const completed = "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\"}}\n\n"
	received := make(chan struct{})
	e.xai.on("/v1/responses", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Encoding", "br")
		z := brotli.NewWriter(w)
		_, _ = io.WriteString(z, created)
		_ = z.Flush()
		w.(http.Flusher).Flush()
		select {
		case <-received:
		case <-time.After(10 * time.Second):
			t.Error("the first event did not arrive before the second was sent")
		}
		_, _ = io.WriteString(z, completed)
		_ = z.Close()
	})
	req, err := http.NewRequestWithContext(t.Context(), "POST", e.http.URL+"/v1/responses", strings.NewReader(responsesBody))
	must(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+acc.key)
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	defer resp.Body.Close()
	first := make([]byte, len(created))
	_, err = io.ReadFull(resp.Body, first)
	must(t, err)
	close(received)
	rest, err := io.ReadAll(resp.Body)
	must(t, err)
	if string(first) != created || string(rest) != completed {
		t.Errorf("events = %q, %q", first, rest)
	}
}

// The first billing query of a login makes the one request the official client makes.
func TestTheFirstBillingQueryIsTheOfficialOne(t *testing.T) {
	e := newEnv(t)
	e.xai.on("/v1/billing", answer(200, `{"config":{"creditUsagePercent":5}}`))
	acc := e.importAccount(nil)
	if seen := e.xai.seen("/v1/billing"); len(seen) != 1 || seen[0].Path != "/v1/billing?format=credits" {
		t.Errorf("billing requests = %+v", seen)
	}
	if r := e.want(e.do("GET", fmt.Sprintf("/api/v1/accounts/%d", acc.id), e.admin, ""), 200); r.get("data.quota_used_percent").String() != "5" {
		t.Errorf("account = %s", r.Body)
	}
}
