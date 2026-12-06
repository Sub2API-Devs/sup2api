package bedrock

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/awseventstream"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

// answerOf runs one attempt of a request for the test Haiku on an API key
// account with the upstream answering up.
func answerOf(t *testing.T, stream bool, up pluginsdktest.Upstream) *pluginsdktest.StreamExecution {
	t.Helper()
	h := startPlugin(t, newTestPlugin(Endpoints{}))
	in := executeRequest(stored(TypeAPIKey, apiKeyCreds, settingsOf("us-west-2", "us")), testHaiku, stream, claudeBody(testHaiku, stream))
	ex := h.ExecuteStream(context.Background(), in, up)
	if ex.Err != nil {
		t.Fatalf("ExecuteStream: %v", ex.Err)
	}
	return ex
}

func eventStreamOf(frames ...[]byte) pluginsdktest.Upstream {
	return pluginsdktest.Upstream{Status: http.StatusOK, Headers: map[string]string{"content-type": awseventstream.ContentType},
		Chunks: pluginsdktest.Chunked(bytes.Join(frames, nil), 61)}
}

// An exception before any content is not committed: the attempt fails with
// the status the exception has over HTTP, classified by the rules of
// ClassifyError, so the host can move to another account.
func TestAnswerExceptionFirst(t *testing.T) {
	for _, tc := range []struct {
		exception  string
		status     int32
		clientType string
		action     pluginv1.ClassifyErrorResponse_Action
	}{
		{"throttlingException", http.StatusTooManyRequests, "rate_limit_error", pluginv1.ClassifyErrorResponse_ACTION_FAILOVER},
		{"serviceUnavailableException", http.StatusServiceUnavailable, "overloaded_error", pluginv1.ClassifyErrorResponse_ACTION_FAILOVER},
		{"internalServerException", http.StatusInternalServerError, "api_error", pluginv1.ClassifyErrorResponse_ACTION_FAILOVER},
		{"validationException", http.StatusBadRequest, "invalid_request_error", pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT},
	} {
		// message_start alone is no content: the head is still held.
		ex := answerOf(t, true, eventStreamOf(chunkFrames(claudeEvents[0]), exceptionFrame(tc.exception, "the upstream said no")))
		cls := refused(t, ex)
		body := gjson.ParseBytes(ex.Failed.GetBody())
		if ex.Failed.GetStatus() != tc.status || cls.GetAction() != tc.action || body.Get("error.type").String() != tc.clientType ||
			body.Get("error.message").String() != "the upstream said no" || !strings.Contains(cls.GetReason()+cls.GetClientMessage(), "the upstream said no") {
			t.Errorf("%s: %d %s, classified %v", tc.exception, ex.Failed.GetStatus(), body.Raw, cls)
		}
	}
}

// After the first content event the answer is the client's: an exception
// ends it with the error event the core used to decode from it, and a cut
// upstream with an error event of the plugin's.
func TestAnswerFailsAfterContent(t *testing.T) {
	content := chunkFrames(claudeEvents[:3]...)
	exception := exceptionFrame("modelStreamErrorException", "the model broke off")
	ex := answerOf(t, true, eventStreamOf(content, exception))
	if want := decodedByTheCore(t, append(bytes.Clone(content), exception...)); !ex.Committed || ex.Done == nil || !bytes.Equal(ex.Body, want) ||
		!bytes.HasSuffix(ex.Body, []byte("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"modelStreamErrorException\",\"message\":\"the model broke off\"}}\n\n")) {
		t.Fatalf("exception after content: committed %v, done %v\n%s", ex.Committed, ex.Done, ex.Body)
	}

	cut := eventStreamOf(content)
	cut.TransportError = "connection reset by peer"
	ex = answerOf(t, true, cut)
	sse := decodedByTheCore(t, content)
	tail, ok := bytes.CutPrefix(ex.Body, sse)
	if !ex.Committed || ex.Done == nil || !ok || !bytes.HasPrefix(tail, []byte("event: error\ndata: ")) ||
		gjson.GetBytes(bytes.TrimPrefix(tail, []byte("event: error\ndata: ")), "error.type").String() != "api_error" || !bytes.Contains(tail, []byte("connection reset by peer")) {
		t.Fatalf("cut after content: committed %v, done %v\n%s", ex.Committed, ex.Done, ex.Body)
	}
}

// An upstream cut before anything was committed fails the attempt as a
// transport error: a stream before its first content event, a plain answer
// anywhere before its end.
func TestAnswerCutBeforeCommit(t *testing.T) {
	stream := eventStreamOf(chunkFrames(claudeEvents[0]))
	stream.TransportError = "connection reset by peer"
	plain := pluginsdktest.Upstream{Status: http.StatusOK, Headers: map[string]string{"content-type": "application/json"},
		Chunks: [][]byte{[]byte(claudeAnswer[:40])}, TransportError: "connection reset by peer"}
	for name, ex := range map[string]*pluginsdktest.StreamExecution{"stream": answerOf(t, true, stream), "plain": answerOf(t, false, plain)} {
		cls := refused(t, ex)
		if cls.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER || !strings.Contains(cls.GetReason(), "connection reset by peer") || ex.Failed.GetStatus() != http.StatusBadGateway {
			t.Errorf("%s: %d %s, classified %v", name, ex.Failed.GetStatus(), ex.Failed.GetBody(), cls)
		}
	}
}

// An answer that ends before any content event (an empty reply) is handed
// back as it is.
func TestAnswerWithoutContent(t *testing.T) {
	frames := chunkFrames(claudeEvents[0], claudeEvents[4], claudeEvents[5])
	ex := answerOf(t, true, eventStreamOf(frames))
	if !ex.Committed || ex.Done == nil || !bytes.Equal(ex.Body, decodedByTheCore(t, frames)) {
		t.Fatalf("committed %v, done %v\n%s", ex.Committed, ex.Done, ex.Body)
	}
}
