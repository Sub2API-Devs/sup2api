package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/tidwall/gjson"
)

// Regression tests of the gateway defects of the survey of thread 26 (t2,
// .project-files/thread25-full/defects.md).

// cutJSONUpstream is a Gemini upstream whose first cuts answers a JSON body
// halfway (a 200 promising more than it sends); later calls answer whole.
func cutJSONUpstream(t *testing.T, cuts int) (*httptest.Server, func() int) {
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if n > cuts {
			_, _ = io.WriteString(w, gemWhole)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(gemWhole)))
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, gemWhole[:len(gemWhole)/2])
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() int {
		mu.Lock()
		defer mu.Unlock()
		return calls
	}
}

// D24: a JSON answer cut before anything was written is the attempt's
// upstream failure: another account answers.
func TestDefectD24CutJSONFailsOver(t *testing.T) {
	srv, calls := cutJSONUpstream(t, 1)
	e, _ := gemEnvAt(t, srv.URL)
	r := e.messages(gemBody(false))
	if r.status != http.StatusOK || r.json().Get("content.0.text").String() != "hello world" {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if n := calls(); n != 2 {
		t.Fatalf("upstream calls %d, want 2", n)
	}
	if rec := e.record(); !rec.Success || rec.AttemptTrail == nil || len(rec.AttemptTrail.Steps) != 2 {
		t.Fatalf("record %+v", rec)
	}
}

// D24: with every account cut, the client gets a 502 in its own error
// format, not gin's 404 page.
func TestDefectD24CutJSONEverywhere(t *testing.T) {
	srv, _ := cutJSONUpstream(t, 100)
	e, _ := gemEnvAt(t, srv.URL)
	r := e.messages(gemBody(false))
	if r.status != http.StatusBadGateway || r.json().Get("type").String() != "error" || strings.Contains(string(r.body), "404 page not found") {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if rec := e.record(); rec.Success || rec.StatusCode != http.StatusBadGateway {
		t.Fatalf("record success %v status %d", rec.Success, rec.StatusCode)
	}
}

// wrongFormUpstream is a Gemini upstream answering every call in the form
// the request did not ask for: SSE for generateContent, JSON for
// streamGenerateContent.
func wrongFormUpstream(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, gemWhole)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		sseData(w, "", gemText)
		sseData(w, "", gemStop)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// D27: the answer takes the form the client asked for, whatever form the
// upstream answered in, and its usage is read.
func TestDefectD27AnswerFormFollowsClient(t *testing.T) {
	srv := wrongFormUpstream(t)
	t.Run("whole", func(t *testing.T) {
		e, _ := gemEnvAt(t, srv.URL)
		r := e.messages(gemBody(false))
		if r.status != http.StatusOK || !strings.HasPrefix(r.header.Get("Content-Type"), "application/json") ||
			r.json().Get("content.0.text").String() != "hello world" {
			t.Fatalf("%d %s %s", r.status, r.header.Get("Content-Type"), r.body)
		}
		if rec := e.record(); !rec.Success || rec.Tokens.Input != 10 || rec.Tokens.Output != 2 {
			t.Fatalf("record %+v", rec)
		}
	})
	t.Run("stream", func(t *testing.T) {
		e, _ := gemEnvAt(t, srv.URL)
		r := e.messages(gemBody(true))
		out := string(r.body)
		if r.status != http.StatusOK || !strings.HasPrefix(r.header.Get("Content-Type"), "text/event-stream") ||
			!strings.Contains(out, "event: message_start") || !strings.Contains(out, "hello world") || !strings.Contains(out, "event: message_stop") {
			t.Fatalf("%d %s %s", r.status, r.header.Get("Content-Type"), out)
		}
		if rec := e.record(); !rec.Success || rec.Tokens.Input != 10 || rec.Tokens.Output != 2 {
			t.Fatalf("record %+v", rec)
		}
	})
}

// D25: a Responses stream cut after its first content ends for a chat
// client with the chat error chunk, not silently.
func TestDefectD25CutResponsesStreamForChat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(typ, rest string) {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q%s}\n\n", typ, typ, rest)
		}
		send("response.created", `,"response":{"id":"resp_1","model":"gpt-up","status":"in_progress"}`)
		send("response.output_item.added", `,"output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}`)
		send("response.output_text.delta", `,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"first"`)
		w.(http.Flusher).Flush()
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(srv.Close)
	e := newEnv(t, func(e *env) { e.conv = convert.Default() })
	plat := &fakePlatform{route: func(*pluginv1.ExecuteRequest) string { return srv.URL + "/v1/responses" }}
	e.addAccountType("codexlike", "chatgpt", plat, manifest.AccountPlatform{Platform: manifest.PlatformOpenAI, Answer: manifest.AnswerPassthrough, Endpoints: []string{"responses"}})
	e.accounts.addTyped(testGroup, 10, 100, "codex-10", "codexlike", "chatgpt")
	e.accounts.groups[testGroup] = []int64{10}
	e.accounts.serveOn(10, "openai.chat")
	r := e.do("/v1/chat/completions", map[string]any{"model": testModel, "stream": true,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}}},
		map[string]string{"authorization": "Bearer " + testKey, "x-api-key": ""})
	out := string(r.body)
	if r.status != http.StatusOK || !strings.Contains(out, `"first"`) || !strings.Contains(out, `data: {"error":`) || strings.Contains(out, "[DONE]") {
		t.Fatalf("%d %s", r.status, out)
	}
	if rec := e.record(); rec.Success || rec.ErrorType != errTypeUpstream {
		t.Fatalf("record success %v type %q", rec.Success, rec.ErrorType)
	}
}

// D23: a Gemini upstream that tells its usage only in its last chunk gives
// an Anthropic client a message_start with the local estimate of the
// request (the count_tokens one) instead of 0. message_delta has the
// upstream's usage, and the request is billed by it, never the estimate.
func TestDefectD23MessageStartEstimate(t *testing.T) {
	late := `{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"index":0}],"responseId":"r1"}`
	e, _, _ := gemHeadEnv(t, []string{late, gemStop})
	b := gemBody(true)
	b["messages"] = []any{map[string]any{"role": "user", "content": strings.Repeat("count these words please ", 20)}}
	r := e.messages(b)
	if r.status != http.StatusOK {
		t.Fatalf("%d %s", r.status, r.body)
	}
	var start, final string
	for _, line := range strings.Split(string(r.body), "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		switch {
		case !ok:
		case strings.Contains(data, `"type":"message_start"`):
			start = data
		case strings.Contains(data, `"type":"message_delta"`):
			final = data
		}
	}
	raw, _ := json.Marshal(b)
	in, _, _ := e.conv.Inbound("anthropic.messages")
	req, _, err := in.Parse(t.Context(), convert.ParseInput{Body: raw})
	if err != nil {
		t.Fatal(err)
	}
	want, err := estimateRequest(t.Context(), req)
	if err != nil || want <= 10 {
		t.Fatalf("estimate %d %v: the test needs one apart from the upstream's 10", want, err)
	}
	if got := gjson.Get(start, "message.usage.input_tokens").Int(); got != want {
		t.Errorf("message_start input_tokens %d, want the estimate %d: %s", got, want, start)
	}
	if got := gjson.Get(final, "usage.input_tokens").Int(); got != 10 {
		t.Errorf("message_delta input_tokens %d, want the upstream's 10: %s", got, final)
	}
	if rec := e.record(); !rec.Success || rec.Tokens.Input != 10 || rec.Tokens.Output != 2 {
		t.Fatalf("billed %+v, want the upstream's usage (10 in, 2 out)", rec.Tokens)
	}
}
