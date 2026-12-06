package gateway

import (
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// A converted stream whose converter ended it with an error event of the
// client protocol (a cut upstream stream, a reply Gemini ended with
// MALFORMED_FUNCTION_CALL) reaches the client with that event, and is
// recorded failed; the same failure answered whole is recorded failed too.
func TestConvertedStreamErrorRecordedFailed(t *testing.T) {
	for name, fail := range map[string]*convert.UpstreamError{
		"truncated": {Message: "upstream stream ended unexpectedly", Retryable: true},
		"malformed": {Status: 502, Message: "Gemini ended the reply with MALFORMED_FUNCTION_CALL", Retryable: true},
	} {
		t.Run(name, func(t *testing.T) {
			e, _, _ := convEnv(t, &fakeConv{failWith: fail})
			r := e.messages(body(testModel, true))
			if r.status != 200 || !strings.Contains(string(r.body), "event: error") ||
				!strings.Contains(string(r.body), fail.Message) || strings.Contains(string(r.body), "message_stop") {
				t.Fatalf("stream %d %s", r.status, r.body)
			}
			rec := e.record()
			if rec.Success || !rec.Stream || rec.ErrorType != errTypeUpstream || rec.ErrorMessage != fail.Message ||
				rec.Tokens.Input != 13 {
				t.Fatalf("stream record %+v", rec)
			}

			r = e.messages(body(testModel, false))
			if r.status != 502 || r.json().Get("type").String() != "error" {
				t.Fatalf("whole %d %s", r.status, r.body)
			}
			rec = e.record()
			if rec.Success || rec.Stream || rec.ErrorType != errTypeUpstream || !strings.Contains(rec.ErrorMessage, fail.Message) {
				t.Fatalf("whole record %+v", rec)
			}
		})
	}
}
