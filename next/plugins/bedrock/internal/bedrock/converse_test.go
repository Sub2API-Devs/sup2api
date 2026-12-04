package bedrock

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/awseventstream"
	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

// update rewrites the golden files of testdata/converse with what the
// plugin writes now.
var update = flag.Bool("update", false, "rewrite the golden files")

const testNova = "amazon.nova-pro-v1:0"

// golden compares got with testdata/converse/name.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", "converse", name)
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs (go test -update rewrites it):\n%s", name, got)
	}
}

// Every Bedrock id the manifest maps a Claude name to goes through
// InvokeModel, behind any inference profile prefix an account can choose,
// and so does every ARN, whatever it names; any other id goes through
// Converse.
func TestUsesConverse(t *testing.T) {
	m, err := os.ReadFile("../../manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string]bool{}
	for _, typ := range gjson.GetBytes(m, "accountTypes").Array() {
		mapping := typ.Get("defaultModelMapping").Map()
		if len(mapping) != 19 {
			t.Fatalf("%s maps %d models by default, want 19", typ.Get("id"), len(mapping))
		}
		for _, target := range mapping {
			targets[target.String()] = true
		}
	}
	invoke := []string{
		DefaultTestModel, testARN,
		"arn:aws:bedrock:us-east-1:123456789012:provisioned-model/abcdef123456",
		"arn:aws:bedrock:us-east-1:123456789012:imported-model/amazon-nova-finetune",
		"arn:aws:bedrock:us-west-2:123456789012:inference-profile/us.amazon.nova-pro-v1:0",
		"arn:aws-us-gov:bedrock:us-gov-west-1:123456789012:application-inference-profile/x",
		"us-gov.anthropic.claude-haiku-4-5-20251001-v1:0",
	}
	for target := range targets {
		for _, prefix := range ProfilePrefixes {
			id, err := account{prefix: prefix}.modelID(target)
			if err != nil {
				t.Fatal(err)
			}
			invoke = append(invoke, id)
		}
	}
	for _, id := range invoke {
		if usesConverse(id) {
			t.Errorf("%s goes through Converse, want InvokeModel", id)
		}
	}
	for _, id := range []string{
		testNova, "us.amazon.nova-pro-v1:0", "global.amazon.nova-2-lite-v1:0", "apac.amazon.nova-lite-v1:0", "us-gov.amazon.nova-pro-v1:0",
		"meta.llama3-70b-instruct-v1:0", "us.meta.llama4-maverick-17b-instruct-v1:0", "mistral.mistral-large-2407-v1:0",
		"us.deepseek.r1-v1:0", "cohere.command-r-plus-v1:0", "ai21.jamba-1-5-large-v1:0", "openai.gpt-oss-120b-1:0",
		"nova-pro", "claude-haiku-4-5",
	} {
		if !usesConverse(id) {
			t.Errorf("%s goes through InvokeModel, want Converse", id)
		}
	}
}

func TestModelVendor(t *testing.T) {
	for id, want := range map[string]string{
		testNova: "amazon", "us.amazon.nova-pro-v1:0": "amazon", "us-gov.amazon.nova-pro-v1:0": "amazon", "global.cohere.command-r-v1:0": "cohere",
		"mistral.mistral-large-2407-v1:0": "mistral", "nova-pro": "", "us.nova": "",
	} {
		if got := modelVendor(id); got != want {
			t.Errorf("modelVendor(%s) = %q, want %q", id, got, want)
		}
	}
}

// The Converse request of a Messages request, by model family: testdata
// name.request.json gives name.converse.json.
func TestConverseRequestGolden(t *testing.T) {
	inputs, err := filepath.Glob("testdata/converse/*.request.json")
	if err != nil || len(inputs) == 0 {
		t.Fatalf("no request samples: %v", err)
	}
	for _, input := range inputs {
		name := strings.TrimSuffix(filepath.Base(input), ".request.json")
		t.Run(name, func(t *testing.T) {
			body, err := os.ReadFile(input)
			if err != nil {
				t.Fatal(err)
			}
			model := gjson.GetBytes(body, "model").String()
			stream := gjson.GetBytes(body, "stream").Bool()
			up := build(t, executeRequest(stored(TypeAPIKey, apiKeyCreds, settingsOf("us-east-1", NoProfilePrefix)), model, stream, string(body)))
			if want := "https://bedrock-runtime.us-east-1.amazonaws.com" + conversePath(model, stream); up.GetUrl() != want || up.GetUpstreamModel() != model {
				t.Fatalf("request = %s (model %s), want %s", up.GetUrl(), up.GetUpstreamModel(), want)
			}
			var doc bytes.Buffer
			if err := json.Indent(&doc, up.GetBody(), "", "  "); err != nil {
				t.Fatal(err)
			}
			doc.WriteByte('\n')
			golden(t, name+".converse.json", doc.Bytes())
		})
	}
}

// converseAttempt runs one attempt of body for model on an API key account
// with the upstream answering up.
func converseAttempt(t *testing.T, model string, stream bool, body string, up pluginsdktest.Upstream) *pluginsdktest.StreamExecution {
	t.Helper()
	h := startPlugin(t, newTestPlugin(Endpoints{}))
	in := executeRequest(stored(TypeAPIKey, apiKeyCreds, settingsOf("us-east-1", NoProfilePrefix)), model, stream, body)
	in.Meta.RequestId = "req-1"
	ex := h.ExecuteStream(context.Background(), in, up)
	if ex.Err != nil {
		t.Fatalf("ExecuteStream: %v", ex.Err)
	}
	return ex
}

func novaBody(stream bool, content string) string {
	return `{"model":"` + testNova + `","max_tokens":64,"stream":` + mustJSON(stream) + `,"messages":[{"role":"user","content":` + content + `}]}`
}

// What Converse cannot carry is refused before anything is sent, as an
// invalid_request_error of the messages protocol: the plugin fetches no
// URL, and these models run no tool of Anthropic's.
func TestConverseRejects(t *testing.T) {
	const tool = `,"tools":[%s]}`
	withTool := func(def string) string {
		return strings.TrimSuffix(novaBody(false, `"hi"`), "}") + fmt.Sprintf(tool, def)
	}
	for name, tc := range map[string]struct{ body, want string }{
		"image by URL":      {novaBody(false, `[{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]`), "messages[0].content[0]: this model takes an image as base64 content only"},
		"document by URL":   {novaBody(false, `[{"type":"document","source":{"type":"url","url":"https://example.com/a.pdf"}}]`), "messages[0].content[0]: this model takes a document as base64 content only"},
		"image in a result": {novaBody(false, `[{"type":"tool_result","tool_use_id":"t","content":[{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]}]`), "as base64 content only"},
		"image type":        {novaBody(false, `[{"type":"image","source":{"type":"base64","media_type":"image/tiff","data":"aGVsbG8="}}]`), `takes no image of type "image/tiff"`},
		"document type":     {novaBody(false, `[{"type":"document","source":{"type":"base64","media_type":"application/zip","data":"aGVsbG8="}}]`), `takes no document of type "application/zip"`},
		"web search":        {withTool(`{"type":"web_search_20250305","name":"web_search"}`), "tools[0]: this model does not support the tool"},
		"bash":              {withTool(`{"name":"f","input_schema":{}},{"type":"bash_20250124","name":"bash"}`), "tools[1]: this model does not support the tool"},
		"not a request":     {`{"model":"` + testNova + `","messages":"hi"}`, "messages"},
	} {
		ex := converseAttempt(t, testNova, false, tc.body, pluginsdktest.Upstream{})
		cls := refused(t, ex)
		e := gjson.GetBytes(ex.Failed.GetBody(), "error")
		if ex.Request != nil || ex.Failed.GetStatus() != http.StatusBadRequest || cls.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT ||
			cls.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_UNSPECIFIED || e.Get("type").String() != "invalid_request_error" || !strings.Contains(e.Get("message").String(), tc.want) {
			t.Errorf("%s: request %v, %d %s, classified %v", name, ex.Request != nil, ex.Failed.GetStatus(), ex.Failed.GetBody(), cls)
		}
	}
}

// converseFrame is one event of a ConverseStream answer: the event's own
// structure as the payload, its name in ":event-type".
func converseFrame(event, payload string) []byte {
	return mustFrame(nil, []awseventstream.Header{
		{Name: awseventstream.HeaderEventType, Value: event},
		{Name: awseventstream.HeaderContentType, Value: "application/json"},
		{Name: awseventstream.HeaderMessageType, Value: awseventstream.MessageTypeEvent},
	}, payload)
}

// converseFrames are the frames of testdata/converse/name: a line each,
// the event's name and its payload.
func converseFrames(t *testing.T, name string) [][]byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "converse", name))
	if err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		event, payload, ok := strings.Cut(line, " ")
		if !ok {
			t.Fatalf("%s: line %q is not \"<event> <payload>\"", name, line)
		}
		out = append(out, converseFrame(event, payload))
	}
	return out
}

func converseStreamOf(frames ...[]byte) pluginsdktest.Upstream {
	return pluginsdktest.Upstream{Status: http.StatusOK, Headers: map[string]string{"content-type": awseventstream.ContentType},
		Chunks: pluginsdktest.Chunked(bytes.Join(frames, nil), 61)}
}

func converseJSONOf(t *testing.T, name string) pluginsdktest.Upstream {
	t.Helper()
	doc, err := os.ReadFile(filepath.Join("testdata", "converse", name))
	if err != nil {
		t.Fatal(err)
	}
	return pluginsdktest.Upstream{Status: http.StatusOK, Headers: map[string]string{"content-type": "application/json"}, Chunks: pluginsdktest.Chunked(doc, 61)}
}

// The messages answer of a Converse answer: a stream event by event, a
// body as one message. The same answer reads the same in both forms.
func TestConverseAnswerGolden(t *testing.T) {
	ex := converseAttempt(t, testNova, true, novaBody(true, `"weather?"`), converseStreamOf(converseFrames(t, "answer.stream.events")...))
	if !ex.Committed || ex.Done == nil || ex.Head.GetContentType() != "text/event-stream" {
		t.Fatalf("stream: committed %v, done %v, head %v\n%s", ex.Committed, ex.Done, ex.Head, ex.Body)
	}
	golden(t, "answer.stream.sse", ex.Body)

	ex = converseAttempt(t, testNova, false, novaBody(false, `"weather?"`), converseJSONOf(t, "answer.body.json"))
	if !ex.Committed || ex.Done == nil || ex.Head.GetContentType() != "application/json" {
		t.Fatalf("body: committed %v, done %v, head %v\n%s", ex.Committed, ex.Done, ex.Head, ex.Body)
	}
	golden(t, "answer.body.messages.json", append(ex.Body, '\n'))

	body := gjson.ParseBytes(ex.Body)
	for _, path := range []string{"content.#", "content.0.type", "content.1.text", "content.2.name", "content.2.input.city", "stop_reason", "usage.input_tokens", "usage.cache_read_input_tokens", "usage.cache_creation_input_tokens", "usage.output_tokens", "model", "id"} {
		if !body.Get(path).Exists() {
			t.Errorf("the body has no %s: %s", path, ex.Body)
		}
	}
}

// readMessages reads a messages answer with the SDK's reader and writes it
// back as one body.
func readMessages(t *testing.T, stream bool, answer []byte) []byte {
	t.Helper()
	out, ok := irconv.BuiltinOutbound(ProtocolMessages)
	if !ok {
		t.Fatal("no built-in messages protocol")
	}
	ctx := &irconv.Context{Context: context.Background(), Protocol: ProtocolMessages}
	r, err := out.NewReader(ctx, irconv.ReadOpen{Stream: stream})
	if err != nil {
		t.Fatal(err)
	}
	w, err := messages.NewWriter(ctx, irconv.WriteOpen{})
	if err != nil {
		t.Fatal(err)
	}
	var doc []byte
	write := func(events []*irv1.Event, err error) {
		if err != nil {
			t.Fatalf("read the answer back: %v\n%s", err, answer)
		}
		b, err := w.Write(events)
		if err != nil {
			t.Fatal(err)
		}
		doc = append(doc, b...)
	}
	write(r.Feed(answer))
	write(r.Close())
	tail, err := w.Close()
	if err != nil {
		t.Fatal(err)
	}
	return append(doc, tail...)
}

// The usage of Converse counts the cached tokens apart from the input
// (AWS user guide, "Prompt caching"), as the messages protocol does: the
// client, and the core's billing, read Converse's numbers as they are. The
// tokens written to the cache are the 5 minute cache's unless cacheDetails
// says otherwise.
func TestConverseUsage(t *testing.T) {
	for name, tc := range map[string]struct {
		usage                            string
		input, read, write, hour, output int64
	}{
		"no cache":      {`{"inputTokens":25,"outputTokens":7,"totalTokens":32}`, 25, 0, 0, 0, 7},
		"cache read":    {`{"inputTokens":5,"outputTokens":7,"totalTokens":112,"cacheReadInputTokens":100}`, 5, 100, 0, 0, 7},
		"cache write":   {`{"inputTokens":5,"outputTokens":7,"cacheReadInputTokens":100,"cacheWriteInputTokens":40}`, 5, 100, 40, 0, 7},
		"one hour":      {`{"inputTokens":5,"outputTokens":7,"cacheWriteInputTokens":40,"cacheDetails":[{"ttl":"1h","inputTokens":30},{"ttl":"5m","inputTokens":10}]}`, 5, 0, 40, 30, 7},
		"details alone": {`{"inputTokens":5,"outputTokens":7,"cacheWriteInputTokens":10,"cacheDetails":[{"ttl":"1h","inputTokens":30}]}`, 5, 0, 10, 10, 7},
	} {
		answer := `{"output":{"message":{"role":"assistant","content":[{"text":"pong"}]}},"stopReason":"end_turn","usage":` + tc.usage + `}`
		for _, stream := range []bool{false, true} {
			up := pluginsdktest.Upstream{Status: http.StatusOK, Headers: map[string]string{"content-type": "application/json"}, Chunks: [][]byte{[]byte(answer)}}
			if stream {
				up = converseStreamOf(converseFrame(eventMessageStart, `{"role":"assistant"}`), converseFrame(eventBlockDelta, `{"contentBlockIndex":0,"delta":{"text":"pong"}}`),
					converseFrame(eventBlockStop, `{"contentBlockIndex":0}`), converseFrame(eventMessageStop, `{"stopReason":"end_turn"}`),
					converseFrame(eventMetadata, `{"usage":`+tc.usage+`,"metrics":{"latencyMs":12}}`))
			}
			ex := converseAttempt(t, testNova, stream, novaBody(stream, `"ping"`), up)
			if !ex.Committed || ex.Done == nil {
				t.Fatalf("%s: committed %v, done %v", name, ex.Committed, ex.Done)
			}
			u := gjson.GetBytes(readMessages(t, stream, ex.Body), "usage")
			got := []int64{u.Get("input_tokens").Int(), u.Get("cache_read_input_tokens").Int(), u.Get("cache_creation_input_tokens").Int(),
				u.Get("cache_creation.ephemeral_1h_input_tokens").Int(), u.Get("output_tokens").Int()}
			if want := []int64{tc.input, tc.read, tc.write, tc.hour, tc.output}; fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("%s, stream %v: usage %v, want %v\n%s", name, stream, got, want, ex.Body)
			}
		}
	}
}

// Every stopReason of Converse ends the answer with a stop_reason of the
// messages protocol. Converse does not say which stop sequence matched,
// and the protocol's stop_sequence reason names one: such an answer ends
// its turn.
func TestConverseStopReasons(t *testing.T) {
	for stop, want := range map[string]string{
		"end_turn": "end_turn", "stop_sequence": "end_turn", "tool_use": "tool_use", "max_tokens": "max_tokens",
		"model_context_window_exceeded": "model_context_window_exceeded", "guardrail_intervened": "refusal", "content_filtered": "refusal",
		"malformed_model_output": "end_turn", "malformed_tool_use": "end_turn", "a_later_one": "end_turn",
	} {
		answer := `{"output":{"message":{"role":"assistant","content":[{"text":"pong"}]}},"stopReason":"` + stop + `","usage":{"inputTokens":1,"outputTokens":1}}`
		ex := converseAttempt(t, testNova, false, novaBody(false, `"ping"`), pluginsdktest.Upstream{Status: http.StatusOK, Chunks: [][]byte{[]byte(answer)}})
		if got := gjson.GetBytes(ex.Body, "stop_reason").String(); got != want {
			t.Errorf("%s: stop_reason %q, want %q", stop, got, want)
		}
	}
}

// An exception before any content fails the attempt with the status of
// its kind, by the rules of ClassifyError; after content it ends the answer
// with the protocol's error event, of the protocol's own error type, as a
// cut upstream does.
// An answer that ends without its messageStop was cut.
func TestConverseStreamFailures(t *testing.T) {
	start := converseFrame(eventMessageStart, `{"role":"assistant"}`)
	delta := converseFrame(eventBlockDelta, `{"contentBlockIndex":0,"delta":{"text":"po"}}`)
	for _, tc := range []struct {
		exception  string
		status     int32
		clientType string
		action     pluginv1.ClassifyErrorResponse_Action
	}{
		{"throttlingException", http.StatusTooManyRequests, "rate_limit_error", pluginv1.ClassifyErrorResponse_ACTION_FAILOVER},
		{"serviceUnavailableException", 529, "overloaded_error", pluginv1.ClassifyErrorResponse_ACTION_FAILOVER},
		{"internalServerException", http.StatusInternalServerError, "api_error", pluginv1.ClassifyErrorResponse_ACTION_FAILOVER},
		// The writer of the protocol has no status of its own for a model
		// that broke off: a server error, which another account may not have.
		{"modelStreamErrorException", http.StatusInternalServerError, "api_error", pluginv1.ClassifyErrorResponse_ACTION_FAILOVER},
		{"validationException", http.StatusBadRequest, "invalid_request_error", pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT},
	} {
		ex := converseAttempt(t, testNova, true, novaBody(true, `"ping"`), converseStreamOf(start, exceptionFrame(tc.exception, "the upstream said no")))
		cls := refused(t, ex)
		body := gjson.ParseBytes(ex.Failed.GetBody())
		if ex.Failed.GetStatus() != tc.status || cls.GetAction() != tc.action || body.Get("error.message").String() != "the upstream said no" {
			t.Errorf("%s first: %d %s, classified %v", tc.exception, ex.Failed.GetStatus(), body.Raw, cls)
		}

		ex = converseAttempt(t, testNova, true, novaBody(true, `"ping"`), converseStreamOf(start, delta, exceptionFrame(tc.exception, "the upstream said no")))
		if want := "event: error\ndata: {\"error\":{\"message\":\"the upstream said no\",\"type\":\"" + tc.clientType + "\"},\"type\":\"error\"}\n\n"; !ex.Committed || ex.Done == nil || !bytes.HasSuffix(ex.Body, []byte(want)) {
			t.Errorf("%s after content: committed %v, done %v\n%s", tc.exception, ex.Committed, ex.Done, ex.Body)
		}
	}

	cut := converseStreamOf(start, delta)
	cut.TransportError = "connection reset by peer"
	for name, up := range map[string]pluginsdktest.Upstream{"cut in transport": cut, "ended without messageStop": converseStreamOf(start, delta)} {
		ex := converseAttempt(t, testNova, true, novaBody(true, `"ping"`), up)
		i := bytes.LastIndex(ex.Body, []byte("event: error\ndata: "))
		if !ex.Committed || ex.Done == nil || i < 0 || gjson.GetBytes(ex.Body[i+len("event: error\ndata: "):], "error.type").String() != "api_error" {
			t.Errorf("%s: committed %v, done %v\n%s", name, ex.Committed, ex.Done, ex.Body)
		}
	}

	early := converseStreamOf(start)
	early.TransportError = "connection reset by peer"
	plain := pluginsdktest.Upstream{Status: http.StatusOK, Headers: map[string]string{"content-type": "application/json"}, Chunks: [][]byte{[]byte(`{"output":{"mess`)}, TransportError: "connection reset by peer"}
	notConverse := pluginsdktest.Upstream{Status: http.StatusOK, Headers: map[string]string{"content-type": "application/json"}, Chunks: [][]byte{[]byte(`<html>`)}}
	for name, ex := range map[string]*pluginsdktest.StreamExecution{
		"stream cut before content": converseAttempt(t, testNova, true, novaBody(true, `"ping"`), early),
		"body cut":                  converseAttempt(t, testNova, false, novaBody(false, `"ping"`), plain),
		"not an answer":             converseAttempt(t, testNova, false, novaBody(false, `"ping"`), notConverse),
	} {
		if cls := refused(t, ex); cls.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER || ex.Failed.GetStatus() != http.StatusBadGateway {
			t.Errorf("%s: %d %s, classified %v", name, ex.Failed.GetStatus(), ex.Failed.GetBody(), cls)
		}
	}

	// A refusal over HTTP is classified as InvokeModel's is.
	ex := converseAttempt(t, testNova, true, novaBody(true, `"ping"`), recordedDenial)
	if cls := refused(t, ex); ex.Failed.GetStatus() != http.StatusForbidden || cls.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN {
		t.Errorf("denied: %d %s, classified %v", ex.Failed.GetStatus(), ex.Failed.GetBody(), cls)
	}
}

// A client that asked for a stream gets one even when the upstream answers
// with one body, and the wrapped form of an event's payload reads as the
// bare one does.
func TestConverseAnswerForms(t *testing.T) {
	ex := converseAttempt(t, testNova, true, novaBody(true, `"ping"`), converseJSONOf(t, "answer.body.json"))
	if !ex.Committed || ex.Head.GetContentType() != "text/event-stream" || !bytes.HasPrefix(ex.Body, []byte("event: message_start\n")) {
		t.Fatalf("a body for a stream: head %v\n%s", ex.Head, ex.Body)
	}
	bare := converseAttempt(t, testNova, true, novaBody(true, `"ping"`), converseStreamOf(converseFrames(t, "answer.stream.events")...))
	var wrapped [][]byte
	raw, _ := os.ReadFile("testdata/converse/answer.stream.events")
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		event, payload, _ := strings.Cut(line, " ")
		wrapped = append(wrapped, converseFrame(event, `{"`+event+`":`+payload+`}`))
	}
	if got := converseAttempt(t, testNova, true, novaBody(true, `"ping"`), converseStreamOf(wrapped...)); !bytes.Equal(got.Body, bare.Body) {
		t.Fatalf("wrapped payloads read differently:\n%s", got.Body)
	}
}

// The SSE reader hands out the events of one frame at a time.
func TestConverseSSEReadsFrameByFrame(t *testing.T) {
	frames := converseFrames(t, "answer.stream.events")
	w, err := messages.NewWriter(&irconv.Context{Context: context.Background(), Protocol: ProtocolMessages}, irconv.WriteOpen{Stream: true})
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	sse := newConverseSSE(pr, "req-1", w)
	go func() { _, _ = pw.Write(bytes.Join(frames[:2], nil)) }()
	buf := make([]byte, 64<<10)
	n, err := sse.Read(buf)
	if err != nil || !bytes.Contains(buf[:n], []byte("message_start")) {
		t.Fatalf("first read: %q, %v", buf[:n], err)
	}
	pw.Close()
}

// The account test of a model that is not Claude is a Converse call.
func TestConverseTestRequest(t *testing.T) {
	out, err := newTestPlugin(Endpoints{}).BuildTestRequest(context.Background(), &pluginv1.BuildTestRequestRequest{
		Account: stored(TypeAPIKey, apiKeyCreds, settingsOf("us-east-1", "us")), Model: testNova})
	if err != nil {
		t.Fatal(err)
	}
	body := gjson.Parse(out.GetBodyJson())
	if !strings.HasSuffix(out.GetUrl(), "/model/us.amazon.nova-pro-v1%3A0/converse") || out.GetModel() != "us."+testNova ||
		body.Get("messages.0.content.0.text").String() == "" || body.Get("inferenceConfig.maxTokens").Int() != 1 || body.Get("anthropic_version").Exists() {
		t.Fatalf("test request = %s %s", out.GetUrl(), out.GetBodyJson())
	}
}
