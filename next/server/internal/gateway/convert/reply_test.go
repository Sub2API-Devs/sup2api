package convert

import (
	"reflect"
	"testing"
	"time"
)

func builtinReader(t *testing.T, protocol string, open ReadOpen) Reader {
	t.Helper()
	r, err := builtinProtocols[protocol].NewReader(open)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A stream that ends within its last event - no blank line after it, or
// not even the line's end - still gives that event: Close reads it.
func TestReplyReaderStreamEndsWithinAnEvent(t *testing.T) {
	const head = "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hi\"}]}}]}\n\n"
	const last = "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"!\"}]},\"finishReason\":\"STOP\"}]}"
	for name, tail := range map[string]string{"whole": last + "\n\n", "no blank line": last + "\n", "no line end": last, "crlf": last + "\r\n"} {
		r := builtinReader(t, protocolGeminiStream, ReadOpen{Stream: true})
		ds, err := r.Feed([]byte(head + tail))
		if err != nil {
			t.Fatal(name, err)
		}
		end, err := r.Close()
		if err != nil {
			t.Fatal(name, err)
		}
		m, err := collect(append(ds, end...))
		if err != nil || len(m.Blocks) != 1 || m.Blocks[0].Text != "hi!" || m.Finish.Reason != FinishStop {
			t.Errorf("%s: %+v %v", name, m, err)
		}
	}
}

// An error answer is read as one error event with the answer's status,
// and a JSON reply the upstream ended without an answer as an error event
// too, not as a failure to read it.
func TestReplyReaderErrorAnswers(t *testing.T) {
	r := builtinReader(t, protocolGemini, ReadOpen{Status: 429})
	if ds, err := r.Feed([]byte(`{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`)); err != nil || ds != nil {
		t.Fatal(ds, err)
	}
	ds, err := r.Close()
	want := &UpstreamError{Status: 429, Type: "RESOURCE_EXHAUSTED", Message: "quota"}
	if err != nil || len(ds) != 1 || ds[0].Op != DeltaError || !reflect.DeepEqual(ds[0].Err, want) {
		t.Fatalf("error answer: %+v %v", ds, err)
	}

	r = builtinReader(t, protocolGemini, ReadOpen{})
	_, _ = r.Feed([]byte(`{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL"}]}`))
	ds, err = r.Close()
	if err != nil || len(ds) != 1 || ds[0].Op != DeltaError || !ds[0].Err.Retryable {
		t.Fatalf("reply without an answer: %+v %v", ds, err)
	}
}

func TestErrorAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       UpstreamError
	}{
		{"openai", `{"error":{"message":"no such model","type":"invalid_request_error","code":"model_not_found"}}`,
			UpstreamError{Type: "invalid_request_error", Message: "no such model"}},
		{"anthropic", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
			UpstreamError{Type: "overloaded_error", Message: "Overloaded"}},
		{"google", `{"error":{"code":400,"message":"bad","status":"INVALID_ARGUMENT"}}`, UpstreamError{Type: "INVALID_ARGUMENT", Message: "bad"}},
		{"google list", `[{"error":{"code":400,"message":"listed","status":"INVALID_ARGUMENT"}}]`, UpstreamError{Type: "INVALID_ARGUMENT", Message: "listed"}},
		{"retry info", `{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED","details":[` +
			`{"@type":"type.googleapis.com/google.rpc.QuotaFailure"},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"12.5s"}]}}`,
			UpstreamError{Type: "RESOURCE_EXHAUSTED", Message: "quota", RetryAfter: 12500 * time.Millisecond}},
		{"message", `{"message":"plain"}`, UpstreamError{Message: "plain"}},
		{"error string", `{"error":"text"}`, UpstreamError{Message: "text"}},
		{"string", `"just this"`, UpstreamError{Message: "just this"}},
		{"unknown json", `{"q_error":"boom"}`, UpstreamError{Message: `{"q_error":"boom"}`}},
		{"html", "\n<h1>502 Bad Gateway</h1>\n", UpstreamError{Message: "<h1>502 Bad Gateway</h1>"}},
		{"empty", "", UpstreamError{Message: "upstream returned HTTP 503"}},
	} {
		tc.want.Status = 503
		if got := ErrorAnswer(503, []byte(tc.body)); !reflect.DeepEqual(*got, tc.want) {
			t.Errorf("%s: %+v", tc.name, *got)
		}
	}
}

// The Reader of a Responses stream keeps the reply of the terminal event as
// the upstream sent it; an output it left empty is filled from the items
// it sent as done, by output index. Other protocols keep none.
func TestVerbatimReply(t *testing.T) {
	read := func(protocol, stream string) []byte {
		r := builtinReader(t, protocol, ReadOpen{Stream: true})
		if _, err := r.Feed([]byte(stream)); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Close(); err != nil {
			t.Fatal(err)
		}
		return r.(Verbatim).Reply()
	}
	const item = `{"id":"rs_1","type":"reasoning","encrypted_content":"SEALED","summary":[]}`
	kept := `{"id":"resp_1","status":"completed","metadata":{"k":"v"},"output":[` + item + `]}`
	if got := read(protocolResponses, "data: {\"type\":\"response.completed\",\"response\":"+kept+"}\n\n"); string(got) != kept {
		t.Errorf("reply rewritten: %s", got)
	}
	filled := read(protocolResponses, "data: {\"type\":\"response.output_item.done\",\"output_index\":1,\"item\":{\"id\":\"b\",\"type\":\"message\",\"content\":[]}}\n\n"+
		"data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":"+item+"}\n\n"+
		"data: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_1\",\"status\":\"incomplete\",\"output\":[]}}\n\n")
	if want := `{"id":"resp_1","status":"incomplete","output":[` + item + `,{"id":"b","type":"message","content":[]}]}`; string(filled) != want {
		t.Errorf("filled %s", filled)
	}
	if got := read(protocolResponses, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n"); got != nil {
		t.Errorf("reply before the end: %s", got)
	}
	if got := read(protocolChat, "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"); got != nil {
		t.Errorf("chat keeps a reply: %s", got)
	}
}
