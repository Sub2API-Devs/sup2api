package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// ---------------------------------------------------------------- holding a converted answer until content (CONVERT-MATRIX §9.5)

// Gemini answers, as a stream (SSE data lines) or whole.
const (
	gemMalformed = `{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL","index":0}],"usageMetadata":{"promptTokenCount":10,"totalTokenCount":10},"responseId":"bad"}`
	gemEmpty     = `{"candidates":[{"content":{"role":"model","parts":[{"text":""}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":10,"totalTokenCount":10},"responseId":"empty"}`
	gemText      = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"index":0}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11},"responseId":"r1"}`
	gemStop      = `{"candidates":[{"content":{"role":"model","parts":[{"text":" world"}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12},"responseId":"r1"}`
	gemWhole     = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hello world"}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12},"responseId":"r1"}`
)

// gemScript is a Gemini upstream that answers its calls in turn with the
// chunks of script (a stream) or its first chunk (whole); once the script
// is used up it answers gemText + gemStop, or gemWhole.
type gemScript struct {
	srv    *httptest.Server
	mu     sync.Mutex
	script [][]string
	keys   []string
}

func newGemScript(t *testing.T, script ...[]string) *gemScript {
	g := &gemScript{script: script}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		g.mu.Lock()
		g.keys = append(g.keys, r.Header.Get("x-api-key"))
		chunks := []string{gemText, gemStop}
		if len(g.script) > 0 {
			chunks, g.script = g.script[0], g.script[1:]
		}
		g.mu.Unlock()
		if !strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			w.Header().Set("Content-Type", "application/json")
			if len(chunks) == 2 && chunks[0] == gemText {
				chunks = []string{gemWhole}
			}
			_, _ = io.WriteString(w, chunks[0])
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range chunks {
			sseData(w, "", c)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *gemScript) calls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.keys...)
}

// gemHeadEnv is an Anthropic client on two Gemini accounts (21, 22) through
// the real converters.
func gemHeadEnv(t *testing.T, script ...[]string) (*env, *gemScript, *fakePlatform) {
	g := newGemScript(t, script...)
	e, gp := gemEnvAt(t, g.srv.URL)
	return e, g, gp
}

// gemEnvAt is gemHeadEnv on the Gemini upstream at base.
func gemEnvAt(t *testing.T, base string) (*env, *fakePlatform) {
	gp := &fakePlatform{route: func(in *pluginv1.ExecuteRequest) string {
		m := in.GetMeta()
		if m.GetUpstreamEndpoint() == "stream_generate_content" {
			return base + "/v1beta/models/" + m.GetModel() + ":streamGenerateContent?alt=sse"
		}
		return base + "/v1beta/models/" + m.GetModel() + ":generateContent"
	}}
	e := newEnv(t, func(e *env) {
		e.conv = convert.Default()
		e.addAccountType("gemini", "apikey", gp, manifest.AccountPlatform{Platform: "gemini", Answer: manifest.AnswerPassthrough})
		e.accounts.addTyped(testGroup, 21, 99, "gem-21", "gemini", "apikey")
		e.accounts.addTyped(testGroup, 22, 99, "gem-22", "gemini", "apikey")
		e.accounts.groups[testGroup] = []int64{21, 22}
		e.accounts.serveOn(21, "anthropic.messages")
		e.accounts.serveOn(22, "anthropic.messages")
		e.pricer.rules["gemini-2.5-pro"] = &core.PriceRule{ID: 10, Model: "gemini-2.5-pro", Mode: "visual"}
	})
	return e, gp
}

func gemBody(stream bool) map[string]any { return body("gemini-2.5-pro", stream) }

// The failure of a reply Gemini ended without an answer, before any
// content, moves the request to the other account; the client sees only
// the answer that worked.
func TestConvertedHeadFailsOver(t *testing.T) {
	for name, fail := range map[string]string{"malformed": gemMalformed, "empty": gemEmpty} {
		t.Run(name+"/stream", func(t *testing.T) {
			e, g, gp := gemHeadEnv(t, []string{fail})
			r := e.messages(gemBody(true))
			out := string(r.body)
			if r.status != 200 || strings.Contains(out, "event: error") || strings.Count(out, "event: message_start") != 1 ||
				!strings.Contains(out, `"text":"hello"`) || !strings.Contains(out, "event: message_stop") {
				t.Fatalf("stream %d %s", r.status, out)
			}
			assertFailedOver(t, e, g, gp, true)
		})
		t.Run(name+"/whole", func(t *testing.T) {
			e, g, gp := gemHeadEnv(t, []string{fail})
			r := e.messages(gemBody(false))
			if r.status != 200 || r.json().Get("content.0.text").String() != "hello world" {
				t.Fatalf("whole %d %s", r.status, r.body)
			}
			assertFailedOver(t, e, g, gp, false)
		})
	}
}

func assertFailedOver(t *testing.T, e *env, g *gemScript, gp *fakePlatform, stream bool) {
	t.Helper()
	if calls := g.calls(); len(calls) != 2 || calls[0] == calls[1] {
		t.Fatalf("upstream calls %v", calls)
	}
	if len(gp.classify) != 1 || gp.classify[0].GetStatus() != http.StatusBadGateway ||
		gjson.GetBytes(gp.classify[0].GetBodyPrefix(), "error.status").String() != "UNAVAILABLE" {
		t.Fatalf("classify %+v", gp.classify)
	}
	rec := e.record()
	if !rec.Success || rec.Stream != stream || rec.AttemptTrail == nil || len(rec.AttemptTrail.Steps) != 2 ||
		rec.AttemptTrail.Steps[0].Status != http.StatusBadGateway {
		t.Fatalf("record %+v trail %+v", rec, rec.AttemptTrail)
	}
}

// A failure after content has gone out stays in the stream: an error
// event, no other attempt, the request recorded failed.
func TestConvertedHeadLaterFailureStaysInStream(t *testing.T) {
	e, g, gp := gemHeadEnv(t, []string{gemText, gemMalformed})
	r := e.messages(gemBody(true))
	out := string(r.body)
	if r.status != 200 || !strings.Contains(out, `"text":"hello"`) || !strings.Contains(out, "event: error") ||
		!strings.Contains(out, `"type":"api_error"`) || strings.Contains(out, "message_stop") {
		t.Fatalf("stream %d %s", r.status, out)
	}
	if len(g.calls()) != 1 || len(gp.classify) != 0 {
		t.Fatalf("calls %v classify %d", g.calls(), len(gp.classify))
	}
	rec := e.record()
	if rec.Success || rec.ErrorType != errTypeUpstream || !strings.Contains(rec.ErrorMessage, "MALFORMED_FUNCTION_CALL") {
		t.Fatalf("record %+v", rec)
	}
}

// Reasoning is content: a reply that failed after it started thinking is
// not retried.
func TestConvertedHeadReasoningIsContent(t *testing.T) {
	thought := `{"candidates":[{"content":{"role":"model","parts":[{"text":"hmm","thought":true}]},"index":0}],"responseId":"r1"}`
	e, g, _ := gemHeadEnv(t, []string{thought, gemMalformed})
	r := e.messages(gemBody(true))
	if out := string(r.body); r.status != 200 || !strings.Contains(out, `"thinking":"hmm"`) || !strings.Contains(out, "event: error") {
		t.Fatalf("stream %d %s", r.status, out)
	}
	if len(g.calls()) != 1 {
		t.Fatalf("calls %v", g.calls())
	}
	e.record()
}

// With every account failing the same way the client gets an HTTP 502 in
// Anthropic's envelope, stream or not.
func TestConvertedHeadExhaustedAnthropicError(t *testing.T) {
	for _, stream := range []bool{true, false} {
		e, g, _ := gemHeadEnv(t, []string{gemMalformed}, []string{gemEmpty})
		r := e.messages(gemBody(stream))
		j := r.json()
		if r.status != http.StatusBadGateway || !strings.HasPrefix(r.header.Get("Content-Type"), "application/json") ||
			j.Get("type").String() != "error" || j.Get("error.type").String() != "overloaded_error" ||
			!strings.Contains(j.Get("error.message").String(), "empty reply") {
			t.Fatalf("stream=%v: %d %s", stream, r.status, r.body)
		}
		if len(g.calls()) != 2 {
			t.Fatalf("calls %v", g.calls())
		}
		rec := e.record()
		if rec.Success || rec.StatusCode != http.StatusBadGateway || rec.ErrorType != errTypeUpstream {
			t.Fatalf("record %+v", rec)
		}
	}
}

// A stream that ends before any content is a failure too; an error the
// upstream sent before content keeps its status for the plugin.
func TestConvertedHeadCutAndErrorEvent(t *testing.T) {
	e, g, gp := gemHeadEnv(t, []string{}, []string{`{"error":{"code":429,"message":"slow down","status":"RESOURCE_EXHAUSTED"}}`})
	r := e.messages(gemBody(true))
	j := r.json()
	if r.status != 429 || j.Get("error.type").String() != "rate_limit_error" || j.Get("error.message").String() != "slow down" {
		t.Fatalf("response %d %s", r.status, r.body)
	}
	if len(g.calls()) != 2 || len(gp.classify) != 2 || gp.classify[0].GetStatus() != 502 || gp.classify[1].GetStatus() != 429 {
		t.Fatalf("calls %v classify %+v", g.calls(), gp.classify)
	}
	e.record()
}

func TestFailedAnswer(t *testing.T) {
	for _, c := range []struct {
		format string
		in     convert.UpstreamError
		status int
		body   string
	}{
		{FormatGemini, convert.UpstreamError{Status: 502, Message: "m", Retryable: true}, 502, `{"error":{"code":502,"message":"m","status":"UNAVAILABLE"}}`},
		{FormatGemini, convert.UpstreamError{Message: "cut", Retryable: true}, 502, `{"error":{"code":502,"message":"cut","status":"UNAVAILABLE"}}`},
		{FormatGemini, convert.UpstreamError{Status: 400, Type: "INVALID_ARGUMENT", Message: "bad"}, 400, `{"error":{"code":400,"message":"bad","status":"INVALID_ARGUMENT"}}`},
		{FormatGemini, convert.UpstreamError{Type: "api_error", Message: "x"}, 500, `{"error":{"code":500,"message":"x"}}`},
		// The other formats: the upstream's error answer in its own shape.
		{FormatOpenAI, convert.UpstreamError{Status: 429, Type: "insufficient_quota", Message: "q"}, 429, `{"error":{"code":null,"message":"q","param":null,"type":"insufficient_quota"}}`},
		{FormatOpenAI, convert.UpstreamError{Message: "cut", Retryable: true}, 502, `{"error":{"code":null,"message":"cut","param":null,"type":"server_error"}}`},
		{FormatAnthropic, convert.UpstreamError{Message: "cut", Retryable: true}, 502, `{"error":{"message":"cut","type":"overloaded_error"},"type":"error"}`},
		{FormatAnthropic, convert.UpstreamError{Status: 429, Message: "slow"}, 429, `{"error":{"message":"slow","type":"rate_limit_error"},"type":"error"}`},
		// An error event carries its type and no status: the type is kept
		// and names the status the plugin classifies.
		{FormatAnthropic, convert.UpstreamError{Type: "overloaded_error", Message: "busy"}, 529, `{"error":{"message":"busy","type":"overloaded_error"},"type":"error"}`},
		{FormatAnthropic, convert.UpstreamError{Type: "rate_limit_error", Message: "slow"}, 429, `{"error":{"message":"slow","type":"rate_limit_error"},"type":"error"}`},
		{FormatAnthropic, convert.UpstreamError{Type: "invalid_request_error", Message: "bad"}, 400, `{"error":{"message":"bad","type":"invalid_request_error"},"type":"error"}`},
		{FormatAnthropic, convert.UpstreamError{Type: "odd_error", Message: "x"}, 500, `{"error":{"message":"x","type":"odd_error"},"type":"error"}`},
		{FormatOpenAI, convert.UpstreamError{Type: "rate_limit_exceeded", Message: "slow"}, 429, `{"error":{"code":null,"message":"slow","param":null,"type":"rate_limit_exceeded"}}`},
		{FormatOpenAI, convert.UpstreamError{Type: "invalid_request_error", Message: "bad"}, 400, `{"error":{"code":null,"message":"bad","param":null,"type":"invalid_request_error"}}`},
		{FormatOpenAI, convert.UpstreamError{Type: "server_error", Message: "x"}, 500, `{"error":{"code":null,"message":"x","param":null,"type":"server_error"}}`},
		{FormatGemini, convert.UpstreamError{Type: "RESOURCE_EXHAUSTED", Message: "q"}, 429, `{"error":{"code":429,"message":"q","status":"RESOURCE_EXHAUSTED"}}`},
		{"", convert.UpstreamError{Status: 404, Message: "gone"}, 404, `{"error":{"message":"gone"}}`},
	} {
		status, body := failedAnswer(c.format, &c.in)
		if status != c.status || string(body) != c.body {
			t.Errorf("%s %+v: %d %s", c.format, c.in, status, body)
		}
	}
}

// A client that hangs up while a converted JSON answer is held does not
// cancel it under "continue": the upstream answer is read to its end and the
// request pays what the upstream reported, as when forward read it.
func TestConvertedJSONHoldReadsOnAfterHangUp(t *testing.T) {
	started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-release:
			_, _ = io.WriteString(w, gemWhole)
		case <-r.Context().Done():
			close(canceled)
		}
	}))
	t.Cleanup(srv.Close)
	e, _ := gemEnvAt(t, srv.URL)
	e.balance.disconnect = core.DisconnectContinue

	raw, _ := json.Marshal(gemBody(false))
	ctx, hangUp := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.srv.URL+"/v1/messages", strings.NewReader(string(raw)))
	req.Header.Set("x-api-key", testKey)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-started
	// Nothing reaches the client before the answer is read: give the
	// gateway time to take the headers and start reading the body.
	time.Sleep(200 * time.Millisecond)
	hangUp()
	<-done
	select {
	case <-canceled:
		t.Fatal("upstream canceled although its answer is to be read on")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	rec := e.record()
	if rec.ErrorType != errTypeClientCanceled || !rec.Billable || rec.UsageExtract == core.UsageExtractPrecharge {
		t.Fatalf("record: type = %q billable = %v extract = %q", rec.ErrorType, rec.Billable, rec.UsageExtract)
	}
	if rec.Tokens.Input != 10 || rec.Tokens.Output != 2 {
		t.Fatalf("tokens %+v, want the upstream's 10 in, 2 out", rec.Tokens)
	}
}

// Every route converting through the IR is held, whatever its upstream; a
// native route and a transition converter's are not, and no route is on a
// task submission endpoint: its answer is the task, not content.
func TestHoldsConvertedHead(t *testing.T) {
	conv, ok := convert.Default().Resolve("anthropic.messages", "gemini.generate")
	if !ok {
		t.Fatal("no anthropic.messages -> gemini.generate converter")
	}
	chat, ok := convert.Default().Resolve("anthropic.messages", "openai.chat")
	if !ok {
		t.Fatal("no anthropic.messages -> openai.chat converter")
	}
	legacy, ok := convert.Default().Resolve("openai.images", "openai.responses")
	if !ok {
		t.Fatal("no openai.images -> openai.responses converter")
	}
	gem := &typeRoute{conv: conv, upstream: "gemini.generate"}
	submit := manifest.Endpoint{Task: &manifest.AsyncTaskEndpoint{Action: manifest.TaskActionSubmit}}
	for name, tc := range map[string]struct {
		ep   manifest.Endpoint
		rt   *typeRoute
		want bool
	}{
		"gemini":      {rt: gem, want: true},
		"chat":        {rt: &typeRoute{conv: chat, upstream: "openai.chat"}, want: true},
		"native":      {rt: &typeRoute{upstream: "gemini.generate"}},
		"transition":  {rt: &typeRoute{conv: legacy, upstream: "openai.responses"}},
		"task submit": {ep: submit, rt: gem},
	} {
		if _, got := (&call{ep: tc.ep}).holdsConvertedHead(tc.rt); got != tc.want {
			t.Errorf("%s: holds = %v, want %v", name, got, tc.want)
		}
	}
}
