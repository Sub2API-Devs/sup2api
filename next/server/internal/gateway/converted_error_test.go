package gateway

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// ---------------------------------------------------------------- upstream errors on a converting route (answer.go)

// crossClients is the newEnv option of an OpenAI or Gemini client on the
// fixture's Anthropic account 1 alone, through the real converters: there
// is no other account to move to, so the client sees what the upstream
// answered.
func crossClients(e *env) {
	e.conv = convert.Default()
	e.accounts.serveOn(1, "anthropic.messages", "openai.chat", "openai.responses", "gemini.generate")
	e.accounts.groups[testGroup] = []int64{1}
}

// crossRequest is a request of protocol to the fixture, as its client
// sends it: a streaming gemini.generate one to its stream endpoint.
func (e *env) crossRequest(protocol string, stream bool) result {
	e.t.Helper()
	gen := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}}
	switch {
	case protocol == "gemini.generate" && stream:
		return e.post("/v1beta/models/"+testModel+":streamGenerateContent?alt=sse", gen, map[string]string{"x-goog-api-key": testKey})
	case protocol == "gemini.generate":
		return e.post("/v1beta/models/"+testModel+":generateContent", gen, map[string]string{"x-goog-api-key": testKey})
	}
	path, in := openAIConversionInput(protocol, stream)
	return e.post(path, in, bearer())
}

// An OpenAI or Gemini client served by an Anthropic account gets the
// upstream's HTTP error in its own protocol's shape - the upstream's status
// and message, the type or status name its SDK reads - and never Anthropic's
// envelope.
func TestConvertedHTTPErrorInTheClientProtocol(t *testing.T) {
	const overloaded = `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`
	for _, protocol := range []string{"openai.chat", "openai.responses", "gemini.generate"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%t", protocol, stream), func(t *testing.T) {
				e := newEnv(t, crossClients)
				e.up.set("acc-1", &upstreamRule{status: 429, body: overloaded})
				r := e.crossRequest(protocol, stream)
				j := r.json()
				if r.status != 429 || !strings.HasPrefix(r.header.Get("Content-Type"), "application/json") || j.Get("type").Exists() ||
					j.Get("error.message").String() != "slow down" {
					t.Fatalf("response %d %s %s", r.status, r.header.Get("Content-Type"), r.body)
				}
				if strings.HasPrefix(protocol, "gemini.") {
					if j.Get("error.code").Int() != 429 || j.Get("error.status").String() != "RESOURCE_EXHAUSTED" || j.Get("error.type").Exists() {
						t.Fatalf("not Google's error: %s", r.body)
					}
				} else if j.Get("error.type").String() != "rate_limit_error" || !j.Get("error.param").Exists() || !j.Get("error.code").Exists() {
					t.Fatalf("not OpenAI's error: %s", r.body)
				}
				rec := e.record()
				if rec.Success || rec.StatusCode != 429 || rec.ErrorType != errTypeUpstream || rec.ErrorMessage != "slow down" {
					t.Fatalf("record %+v", rec)
				}
			})
		}
	}
}

// ---------------------------------------------------------------- holding the head of every converted answer (convert_head.go)

// failingAnthropic is an Anthropic upstream whose first answer is head, a
// 200 stream that fails before any content; the answers after it are whole.
func failingAnthropic(t *testing.T, head string) (*httptest.Server, *atomic.Int32) {
	calls := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if calls.Add(1) > 1 {
			conversionFixture(w, true, "end_turn", false)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"x\",\"content\":[]}}\n\n")
		_, _ = io.WriteString(w, head)
	}))
	t.Cleanup(srv.Close)
	return srv, calls
}

// An error event before any content that blames the request is the 400 the
// upstream would have answered over HTTP, in the client's shape: the
// request does not move to another account.
func TestConvertedHeadRequestErrorStays(t *testing.T) {
	srv, calls := failingAnthropic(t, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"bad tools\"}}\n\n")
	e := newEnv(t, openAIClients, func(e *env) { e.plat.base = srv.URL })
	path, in := openAIConversionInput("openai.responses", true)
	r := e.post(path, in, bearer())
	if r.status != 400 || gjson.GetBytes(r.body, "error.type").String() != "invalid_request_error" ||
		gjson.GetBytes(r.body, "error.message").String() != "bad tools" {
		t.Fatalf("answer %d %s", r.status, r.body)
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls %d", calls.Load())
	}
	if cls := e.plat.classify; len(cls) != 1 || cls[0].GetStatus() != 400 ||
		gjson.GetBytes(cls[0].GetBodyPrefix(), "error.type").String() != "invalid_request_error" {
		t.Fatalf("classify %+v", cls)
	}
}

// The head of a converted answer is held whatever the upstream's protocol:
// an Anthropic upstream that answers 200 and then fails before any content -
// an error event, or a stream that just stops - is an upstream error
// answer, and the request moves to another account. The client sees only
// the answer that worked.
func TestConvertedHeadHeldForEveryUpstream(t *testing.T) {
	for name, tc := range map[string]struct {
		head   string
		status int32
	}{
		"error event": {"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n", 529},
		"cut":         {"", 502},
	} {
		t.Run(name, func(t *testing.T) {
			srv, calls := failingAnthropic(t, tc.head)
			e := newEnv(t, openAIClients, func(e *env) { e.plat.base = srv.URL })
			path, in := openAIConversionInput("openai.responses", true)
			r := e.post(path, in, bearer())
			out := string(r.body)
			if r.status != 200 || !strings.Contains(out, "response.completed") || strings.Contains(out, "response.failed") ||
				strings.Count(out, "event: response.created") != 1 || !strings.Contains(out, `"delta":"he"`) {
				t.Fatalf("stream %d %s", r.status, out)
			}
			if calls.Load() != 2 {
				t.Fatalf("upstream calls %d", calls.Load())
			}
			cls := e.plat.classify
			if len(cls) != 1 || cls[0].GetStatus() != tc.status || gjson.GetBytes(cls[0].GetBodyPrefix(), "type").String() != "error" {
				t.Fatalf("classify %+v", cls)
			}
			rec := e.record()
			if !rec.Success || rec.AttemptTrail == nil || len(rec.AttemptTrail.Steps) != 2 {
				t.Fatalf("record %+v trail %+v", rec, rec.AttemptTrail)
			}
		})
	}
}

// replyState judges a reply on its IR events: content is a block of any
// kind or the finish; a failure before content is the head's.
func TestReplyState(t *testing.T) {
	fail := &convert.UpstreamError{Message: "boom"}
	start, usage := convert.Delta{Op: canon.DeltaStart}, convert.Delta{Op: canon.DeltaUsage}
	block := convert.Delta{Op: convert.DeltaBlockStart, Block: &canon.Block{Kind: canon.BlockReasoning}}
	for name, tc := range map[string]struct {
		events        []convert.Delta
		cut           bool
		content, head bool
		failed        *convert.UpstreamError
	}{
		"opening only":      {events: []convert.Delta{start, usage}},
		"reasoning":         {events: []convert.Delta{start, block}, content: true},
		"finish":            {events: []convert.Delta{{Op: convert.DeltaFinish}}, content: true},
		"error first":       {events: []convert.Delta{start, {Op: convert.DeltaError, Err: fail}}, head: true, failed: fail},
		"error later":       {events: []convert.Delta{block, {Op: convert.DeltaError, Err: fail}}, content: true, failed: fail},
		"after the finish":  {events: []convert.Delta{{Op: convert.DeltaFinish}, {Op: convert.DeltaError, Err: fail}}, content: true},
		"cut":               {events: []convert.Delta{start}, cut: true, head: true, failed: &errCutReply},
		"cut after content": {events: []convert.Delta{block}, cut: true, content: true, failed: &errCutReply},
	} {
		var s replyState
		s.note(tc.events)
		if tc.cut {
			s.cut()
		}
		if s.content != tc.content || (s.headFailure() != nil) != tc.head || (s.failure == nil) != (tc.failed == nil) ||
			s.failure != nil && *s.failure != *tc.failed {
			t.Errorf("%s: %+v, head failure %v", name, s, s.headFailure())
		}
	}
}
