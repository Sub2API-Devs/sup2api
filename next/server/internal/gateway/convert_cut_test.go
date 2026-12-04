package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// cutMessage is what a converted reply that was cut says in its error
// event.
const cutMessage = "upstream stream ended unexpectedly"

// geminiCut is the element a Gemini client's stream ends with when its
// reply was cut.
const geminiCut = `{"error":{"code":500,"message":"` + cutMessage + `","status":"INTERNAL"}}`

// A converted stream that is cut after its first content - the upstream
// breaking the connection, or going idle past the administrator's limit -
// ends for the client as its own protocol ends a reply that failed: the
// protocol's error event after the content it already has, and nothing of
// a normal end. In Gemini's array framing the error is the last element
// and the array is closed, so the body still parses.
func TestConvertedStreamCutEndsInTheClientProtocol(t *testing.T) {
	gen := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}}
	clients := map[string]struct {
		send func(*env) result
		ends func(t *testing.T, name, out string)
	}{
		"openai.responses": {
			send: func(e *env) result { return e.crossRequest("openai.responses", true) },
			ends: func(t *testing.T, name, out string) {
				events := strings.Split(strings.TrimSuffix(out, "\n\n"), "\n\n")
				last := events[len(events)-1]
				data := gjson.Parse(strings.TrimPrefix(last[strings.Index(last, "\n")+1:], "data: "))
				assert.True(t, strings.HasPrefix(last, "event: response.failed\n"), "%s: %s", name, last)
				assert.Equal(t, "failed", data.Get("response.status").String(), name)
				assert.Equal(t, cutMessage, data.Get("response.error.message").String(), name)
				assert.Equal(t, "server_error", data.Get("response.error.code").String(), name)
				assert.Equal(t, "first", data.Get("response.output.0.content.0.text").String(), "%s: the failed response holds what was written", name)
				assert.Equal(t, "incomplete", data.Get("response.output.0.status").String(), "%s: the cut message is no completed item", name)
				assert.NotContains(t, out, "response.output_item.done", "%s: the cut item never ended", name)
				assert.NotContains(t, out, "response.completed", name)
			},
		},
		"gemini.stream_generate, SSE": {
			send: func(e *env) result { return e.crossRequest("gemini.stream_generate", true) },
			ends: func(t *testing.T, name, out string) {
				assert.True(t, strings.HasSuffix(out, "\n\ndata: "+geminiCut+"\n\n"), "%s: %s", name, out)
				assert.NotContains(t, out, "finishReason", name)
			},
		},
		"gemini.stream_generate, array": {
			send: func(e *env) result {
				return e.post("/v1beta/models/"+testModel+":streamGenerateContent", gen, map[string]string{"x-goog-api-key": testKey})
			},
			ends: func(t *testing.T, name, out string) {
				assert.True(t, strings.HasSuffix(out, ",\r\n"+geminiCut+"]"), "%s: %s", name, out)
				var elements []json.RawMessage
				require.NoError(t, json.Unmarshal([]byte(out), &elements), "%s: the array is closed: %s", name, out)
				assert.Len(t, elements, 2, name)
				assert.NotContains(t, out, "finishReason", name)
			},
		},
	}
	cuts := map[string]func() (*upstreamRule, func()){
		"the upstream breaks": func() (*upstreamRule, func()) { return &upstreamRule{breakInContent: true}, func() {} },
		"the upstream goes idle": func() (*upstreamRule, func()) {
			hold := make(chan struct{})
			return &upstreamRule{holdInContent: hold}, func() { close(hold) }
		},
	}
	idle := withEnvironment(core.EnvironmentValues{core.EnvVarStreamingIdleTimeoutSeconds: 1}, nil)
	for client, c := range clients {
		for cut, rule := range cuts {
			name := client + ", " + cut
			e := newEnv(t, crossClients, idle)
			r, release := rule()
			e.up.set("acc-1", r)
			got := c.send(e)
			release()
			out := string(got.body)
			require.Equal(t, 200, got.status, "%s: %s", name, out)
			require.Contains(t, out, "first", "%s: the content before the cut reached the client", name)
			c.ends(t, name, out)
			rec := e.record()
			assert.False(t, rec.Success, name)
			assert.Equal(t, 1, rec.Attempts, "%s: content was out, nothing is retried", name)
			assert.Equal(t, errTypeUpstream, rec.ErrorType, name)
		}
	}
}

// The same for an Anthropic client on a Gemini account, whose stream ends
// without the chunk that finishes a reply.
func TestConvertedStreamCutEndsInAnthropic(t *testing.T) {
	e, _, _ := gemHeadEnv(t, []string{gemText})
	r := e.messages(gemBody(true))
	out := string(r.body)
	require.Equal(t, 200, r.status, out)
	assert.Contains(t, out, `"text":"hello"`)
	assert.True(t, strings.HasSuffix(out, "\n\nevent: error\ndata: "+`{"error":{"message":"`+cutMessage+`","type":"api_error"},"type":"error"}`+"\n\n"), out)
	assert.NotContains(t, out, "message_stop")
	assert.NotContains(t, out, "message_delta")
	rec := e.record()
	assert.False(t, rec.Success)
	assert.Equal(t, errTypeUpstream, rec.ErrorType)
	assert.Equal(t, cutMessage, rec.ErrorMessage)
}
