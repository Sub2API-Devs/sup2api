package conformance

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

// answering is a minimal platform plugin that answers for its routes: its
// upstream speaks lines of JSON ({"text":…}, {"done":true,"in":…,"out":…},
// {"error":…}) and the plugin answers OpenAI Chat Completions. It follows
// every rule, unless violate names one violation to commit.
type answering struct {
	reference
	violate string
}

func (a *answering) BuildUpstream(_ context.Context, in *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
	key := gjson.Get(in.GetAccount().GetCredentialsJson(), "api_key").String()
	return pluginsdk.NewUpstream(http.MethodPost, "https://upstream.conformance.invalid/lines").
		Header("authorization", "Bearer "+key).DefaultHeader("content-type", "application/json").
		Body(in.GetBody()).Model(pluginsdk.RequestModel(in)).Build()
}

func failover(reason string) *pluginv1.ClassifyErrorResponse {
	return &pluginv1.ClassifyErrorResponse{Action: pluginv1.ClassifyErrorResponse_ACTION_FAILOVER, Reason: reason}
}

func chatError(message string) []byte {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": "upstream_error"}})
	return b
}

func (a *answering) Answer(ctx context.Context, in *pluginv1.ExecuteRequest, up *pluginsdk.UpstreamResponse, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
	stream := in.GetMeta().GetStream()
	if up.Status/100 != 2 {
		return a.upstreamError(up, w)
	}
	if a.violate == "upstream framing" {
		_, err := io.Copy(w, up.Body)
		return &pluginsdk.AnswerDone{}, err
	}
	if a.violate == "commits before content" && stream {
		_ = w.Commit(pluginsdk.AnswerHead{})
	}
	out := &chatAnswer{w: w, stream: stream, model: in.GetMeta().GetModel(), noUsage: a.violate == "no usage"}
	lines := bufio.NewReader(&noting{r: up.Body, note: func() {
		if a.violate == "depends on the cut" && stream {
			_, _ = io.WriteString(w, ": read\n\n")
		}
	}})
	for {
		line, err := lines.ReadBytes('\n')
		var cut *pluginsdk.TransportError
		switch {
		case errors.As(err, &cut) || err == io.EOF && !out.done:
			return a.cutShort(ctx, out, w)
		case err == io.EOF:
			return &pluginsdk.AnswerDone{}, out.close()
		case err != nil:
			if a.violate == "ignores cancellation" {
				time.Sleep(cancelWait + time.Second)
			}
			return nil, err
		}
		frame := gjson.ParseBytes(line)
		if e := frame.Get("error"); e.Exists() {
			if !w.Committed() {
				return nil, pluginsdk.ClassifiedWithAnswer(failover("upstream error frame"), http.StatusBadGateway, chatError(e.String()))
			}
			return &pluginsdk.AnswerDone{}, out.fail(e.String())
		}
		if err := out.frame(frame); err != nil {
			return nil, err
		}
	}
}

func (a *answering) upstreamError(up *pluginsdk.UpstreamResponse, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
	body, _ := io.ReadAll(up.Body)
	message := gjson.GetBytes(body, "message").String()
	switch a.violate {
	case "commits an upstream error":
		_, err := w.Write(chatError(message))
		return &pluginsdk.AnswerDone{}, err
	case "error without a body":
		return nil, pluginsdk.Classified(failover("upstream error"))
	}
	return nil, pluginsdk.ClassifiedWithAnswer(failover("upstream error"), up.Status, chatError(message))
}

// cutShort ends an answer whose upstream ended before its done frame.
func (a *answering) cutShort(_ context.Context, out *chatAnswer, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
	switch {
	case !w.Committed():
		return nil, pluginsdk.Classified(failover("upstream answer cut short"))
	case a.violate == "ends a cut stream silently":
		_, err := io.WriteString(w, "data: [DONE]\n\n")
		return &pluginsdk.AnswerDone{}, err
	}
	return &pluginsdk.AnswerDone{}, out.fail("the upstream answer was cut short")
}

// noting calls note after every read that gave bytes.
type noting struct {
	r    io.Reader
	note func()
}

func (n *noting) Read(p []byte) (int, error) {
	c, err := n.r.Read(p)
	if c > 0 {
		n.note()
	}
	return c, err
}

// chatAnswer writes the frames of the upstream as an OpenAI Chat
// Completions answer: chunks of a stream as they come, or one body at the
// end.
type chatAnswer struct {
	w       pluginsdk.AnswerWriter
	stream  bool
	model   string
	noUsage bool
	text    strings.Builder
	in, out int64
	done    bool
}

func (c *chatAnswer) chunk(delta map[string]any, finish any, usage any) error {
	doc := map[string]any{"id": "chatcmpl-lines", "object": "chat.completion.chunk", "created": 1, "model": c.model,
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
	if usage != nil {
		doc["choices"], doc["usage"] = []any{}, usage
	}
	b, _ := json.Marshal(doc)
	_, err := fmt.Fprintf(c.w, "data: %s\n\n", b)
	return err
}

func (c *chatAnswer) usage() map[string]any {
	if c.noUsage {
		return map[string]any{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0}
	}
	return map[string]any{"prompt_tokens": c.in, "completion_tokens": c.out, "total_tokens": c.in + c.out}
}

func (c *chatAnswer) frame(f gjson.Result) error {
	if f.Get("done").Bool() {
		c.done, c.in, c.out = true, f.Get("in").Int(), f.Get("out").Int()
		return nil
	}
	text := f.Get("text").String()
	c.text.WriteString(text)
	if !c.stream || text == "" {
		return nil
	}
	return c.chunk(map[string]any{"role": "assistant", "content": text}, nil, nil)
}

func (c *chatAnswer) close() error {
	if !c.stream {
		b, _ := json.Marshal(map[string]any{"id": "chatcmpl-lines", "object": "chat.completion", "created": 1, "model": c.model,
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": c.text.String()}, "finish_reason": "stop"}},
			"usage":   c.usage()})
		_, err := c.w.Write(b)
		return err
	}
	if err := errors.Join(c.chunk(map[string]any{}, "stop", nil), c.chunk(nil, nil, c.usage())); err != nil {
		return err
	}
	_, err := io.WriteString(c.w, "data: [DONE]\n\n")
	return err
}

// fail ends a committed stream with the protocol's error event.
func (c *chatAnswer) fail(message string) error {
	_, err := fmt.Fprintf(c.w, "data: %s\n\n", chatError(message))
	return err
}

const answeringManifest = `{
  "key": "conformance-answering", "version": "1.0.0", "externalServices": ["upstream.conformance.invalid"],
  "capabilities": [{"id": "platform.adapter.v1"}, {"id": "platform.answer.v1"}],
  "accountTypes": [{"id": "lines", "platforms": [{"platform": "openai", "answer": "plugin", "endpoints": ["chat_completions"], "passHeaders": []}]}]
}`

func answeringPlugin(violate string) Plugin {
	return Plugin{
		Platform:    &answering{violate: violate},
		Manifest:    []byte(answeringManifest),
		Protocols:   []string{"openai.chat"},
		Credentials: []string{"authorization"},
	}
}

func answeringCases() []Case {
	account := &pluginv1.Account{Id: 1, Type: "lines", CredentialsJson: `{"api_key":"sk-conformance-key"}`}
	ok := []byte(`{"text":"Hel"}` + "\n" + `{"text":"lo, world."}` + "\n" + `{"done":true,"in":12,"out":7}` + "\n")
	answer := &Answer{
		OK:         pluginsdktest.Upstream{Status: 200, Headers: map[string]string{"content-type": "application/x-ndjson"}, Chunks: [][]byte{ok}},
		Error:      pluginsdktest.Upstream{Status: 429, Chunks: [][]byte{[]byte(`{"message":"slow down"}`)}},
		ErrorFirst: &pluginsdktest.Upstream{Status: 200, Chunks: [][]byte{[]byte(`{"error":"overloaded"}` + "\n")}},
	}
	meta := func(stream bool) *pluginv1.RequestMeta {
		return &pluginv1.RequestMeta{Protocol: "openai.chat", Model: "m1", Stream: stream, Endpoint: "/v1/chat/completions"}
	}
	return []Case{
		{Account: account, Meta: meta(false), Body: []byte(`{"model":"m1","messages":[]}`), Answer: answer},
		{Account: account, Meta: meta(true), Body: []byte(`{"model":"m1","messages":[],"stream":true}`), Answer: answer},
	}
}

func TestAnsweringPluginPasses(t *testing.T) {
	for name, failures := range recordCases(t, answeringPlugin(""), answeringCases(), "") {
		if len(failures) > 0 {
			t.Errorf("%s: %v", name, failures)
		}
	}
}

// Every rule of an answering plugin catches the violation of it.
func TestEveryAnswerRuleCatchesItsViolation(t *testing.T) {
	undeclared := strings.Replace(answeringManifest, `"answer": "plugin", `, "", 1)
	passthrough := strings.Replace(answeringManifest, `"answer": "plugin"`, `"answer": "passthrough"`, 1)
	for _, v := range []struct{ violate, rule, manifest string }{
		{"no answer in the manifest", "13_answer_declared", undeclared},
		{"an Answerer the manifest does not declare", "13_answer_declared", passthrough},
		{"upstream framing", "14_answer_protocol", ""},
		{"no usage", "15_answer_usage", ""},
		{"commits an upstream error", "16_answer_upstream_error", ""},
		{"error without a body", "16_answer_upstream_error", ""},
		{"commits before content", "17_answer_error_first", ""},
		{"ends a cut stream silently", "18_answer_cut_upstream", ""},
		{"ignores cancellation", "19_answer_cancellation", ""},
		{"depends on the cut", "20_answer_any_cut", ""},
	} {
		t.Run(v.violate, func(t *testing.T) {
			p := answeringPlugin(v.violate)
			if v.manifest != "" {
				p.Manifest = []byte(v.manifest)
			}
			failures := recordCases(t, p, answeringCases(), v.rule)[v.rule]
			if len(failures) == 0 {
				t.Fatalf("%s did not catch %q", v.rule, v.violate)
			}
			t.Logf("%s caught it: %s", v.rule, failures[0])
		})
	}
}

// A case of an endpoint the plugin answers for needs the upstream's
// answers.
func TestAnsweredCaseNeedsAnswers(t *testing.T) {
	cases := answeringCases()
	cases[0].Answer = nil
	got := strings.Join(recordCases(t, answeringPlugin(""), cases, "none")["setup"], "\n")
	if !strings.Contains(got, "it needs Answer") {
		t.Errorf("a case without answers was accepted: %q", got)
	}
}
