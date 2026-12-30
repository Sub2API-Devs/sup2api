package moderation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

// What the tests of cached content (oversized texts, URL images, post jobs)
// share: an upstream that keeps what it was sent, request bodies and flows.

// sentLog is a fakeMod that keeps the body of every call, whatever the path.
type sentLog struct {
	url    string
	mu     sync.Mutex
	bodies []string
}

func newSentLog(t *testing.T) *sentLog {
	t.Helper()
	next := newFakeMod(t).srv.Config.Handler
	l := &sentLog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		l.mu.Lock()
		l.bodies = append(l.bodies, string(body))
		l.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	l.url = srv.URL
	return l
}

// take returns the calls since the last take.
func (l *sentLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.bodies
	l.bodies = nil
	return out
}

// wantSent takes the calls and checks their number; with one call its body
// holds every text of with and none of without.
func (l *sentLog) wantSent(t *testing.T, what string, n int, with, without []string) {
	t.Helper()
	got := l.take()
	if len(got) != n {
		t.Fatalf("%s: %d upstream calls, want %d", what, len(got), n)
	}
	if n != 1 {
		return
	}
	for _, s := range with {
		if !strings.Contains(got[0], s) {
			t.Fatalf("%s: the call lacks %q: %.400s", what, s, got[0])
		}
	}
	for _, s := range without {
		if strings.Contains(got[0], s) {
			t.Fatalf("%s: the call holds %q again: %.400s", what, s, got[0])
		}
	}
}

func textBlock(s string) any { return map[string]any{"type": "text", "text": s} }

func imageBlock(data string) any {
	return map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": data}}
}

func urlImageBlock(url string) any {
	return map[string]any{"type": "image", "source": map[string]any{"type": "url", "url": url}}
}

// systemRequest is an anthropic request of a system prompt ("" = none) and one
// user message.
func systemRequest(t *testing.T, system string, content ...any) string {
	t.Helper()
	body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": content}}}
	if system != "" {
		body["system"] = system
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// numberedLines is a text of at least n characters of which every line is
// different; prefix starts each line.
func numberedLines(prefix string, n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "%s line %06d of a long harmless document\n", prefix, i)
	}
	return b.String()
}

// The groups of the flows urlFlows publishes.
const (
	groupBlind      = 20 // Jev without images
	groupJev        = 21 // Jev with images: takes none by URL
	groupJevThenLLM = 22 // Jev with images, then an LLM without: mixed
	groupOpenAI     = 23 // the OpenAI auditor, which takes URL images
	groupOpenAIJev  = 24 // the OpenAI auditor and Jev without images: mixed
)

// urlFlows publishes a flow for each way to treat images, by group.
func urlFlows(t *testing.T, h *pluginsdktest.Harness, base string) {
	t.Helper()
	channels := map[string]int64{}
	openAI := newAuditor(t, h, base, AuditorOpenAI, channels)
	jev := newAuditor(t, h, base, AuditorTypeSafe, channels)
	blind := decodeData[AuditorView](t, h.Do("POST", "/auditors", nil, map[string]any{"name": "blind", "type": AuditorTypeSafe,
		"channel_id": channels[ChannelTypeSafe], "config": map[string]any{"review_images": false}})).ID
	llm := newFakeProto(t, ProtocolAnthropic, func(int, protoReq) (int, scriptTurn) {
		return 200, verdictCall(`{"q1":true,"q2":false,"reason":"confirmed"}`)
	})
	lc := decodeData[ChannelView](t, h.Do("POST", "/channels", nil, map[string]any{"type": ChannelLLM, "protocol": ProtocolAnthropic, "name": "l",
		"base_url": llm.srv.URL, "model": "m1", "api_key": "k2"}))
	reviewer := existingLLMQ(t, h, map[string]any{"name": "q", "type": AuditorLLMQuestions, "channel_id": lc.ID,
		"config": map[string]any{"questions": llmqQuestions(), "review_images": false}}).ID
	publishFlow(t, h, Spec{Stages: []Stage{stageOf(false, blind)}}, groupBlind)
	publishFlow(t, h, Spec{Stages: []Stage{stageOf(false, jev)}}, groupJev)
	publishFlow(t, h, Spec{Stages: []Stage{stageOf(false, jev), stageOf(false, reviewer)}}, groupJevThenLLM)
	publishFlow(t, h, Spec{Stages: []Stage{stageOf(false, openAI)}}, groupOpenAI)
	publishFlow(t, h, Spec{Stages: []Stage{stageOf(false, openAI, blind)}}, groupOpenAIJev)
}
