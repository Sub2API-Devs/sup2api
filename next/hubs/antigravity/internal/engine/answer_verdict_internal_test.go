package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/transport"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func (*recordingBackend) ListAccountPeers(context.Context) ([]AccountPeer, error) { return nil, nil }

func (*recordingBackend) ListTaintedEgress(context.Context) ([]TaintedEgress, error) { return nil, nil }

func (*recordingBackend) LoadTokens(context.Context, int64) (hubcore.AccountView, hubcore.TokenState, error) {
	return hubcore.AccountView{ID: 1}, hubcore.TokenState{AccessToken: "at", RefreshToken: "rt", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

// An answer without anything to show is a failure of the upstream on both kinds of call, unless the request itself
// explains it.
func TestUTLSAnswerWithoutOutput(t *testing.T) {
	const thought = `{"content":{"parts":[{"text":"hm","thought":true}]}%s}`
	candidate := func(c string) string { return `{"response":{"candidates":[` + c + `]}}` }
	for name, tc := range map[string]struct {
		frames []string
		status int // 0: success
		sent   int // frames a stream passes on
	}{
		"thoughts and STOP":         {frames: []string{candidate(fmt.Sprintf(thought, "")), candidate(`{"finishReason":"STOP"}`)}, status: 502, sent: 1},
		"thoughts, no finishReason": {frames: []string{candidate(fmt.Sprintf(thought, ""))}, status: 502, sent: 1},
		"thoughts, STOP at once":    {frames: []string{candidate(fmt.Sprintf(thought, `,"finishReason":"STOP"`))}, status: 502},
		"empty candidate and STOP":  {frames: []string{candidate(`{"finishReason":"STOP"}`)}, status: 502},
		"empty text and STOP":       {frames: []string{candidate(`{"finishReason":"STOP","content":{"parts":[{"text":""}]}}`)}, status: 502},
		"no candidates":             {frames: []string{candidate(""), `{"response":{"usageMetadata":{"promptTokenCount":3}}}`}, status: 502},
		"MAX_TOKENS, no thoughts":   {frames: []string{candidate(`{"finishReason":"MAX_TOKENS"}`)}, status: 502},
		"MAX_TOKENS after thoughts": {frames: []string{candidate(fmt.Sprintf(thought, "")), candidate(`{"finishReason":"MAX_TOKENS"}`)}, sent: 2},
		"MAX_TOKENS, thoughts only counted": {
			frames: []string{`{"response":{"candidates":[{"finishReason":"MAX_TOKENS"}],"usageMetadata":{"thoughtsTokenCount":30}}}`}, sent: 1,
		},
		"blocked prompt": {frames: []string{`{"response":{"promptFeedback":{"blockReason":"SAFETY"}}}`}, sent: 1},
		"blocked answer": {frames: []string{candidate(`{"finishReason":"PROHIBITED_CONTENT"}`)}, sent: 1},
		"text":           {frames: []string{candidate(`{"finishReason":"STOP","content":{"parts":[{"text":"OK"}]}}`)}, sent: 1},
		"tool call":      {frames: []string{candidate(`{"finishReason":"STOP","content":{"parts":[{"functionCall":{"name":"f"}}]}}`)}, sent: 1},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, ":stream") {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "data: %s\n\n", strings.Join(tc.frames, "\n\ndata: "))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, tc.frames[len(tc.frames)-1])
			}))
			defer srv.Close()
			e, err := New(Config{
				Transport: transport.NewPool(transport.PoolOptions{AllowPrivate: true}), Accounts: &recordingBackend{}, StateDir: t.TempDir(),
				AllowPrivate: true, LazyQuotaDelay: time.Hour,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = e.Shutdown(context.Background()) }()
			if err := e.UpdateSettings([]byte(`{"upstream_engine":"utls","upstream_base_url":"` + srv.URL + `"}`)); err != nil {
				t.Fatal(err)
			}
			in := GenerateInput{Account: AccountRecord{ID: 1}, Model: "gemini-2.5-flash", RawBody: []byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`)}
			check := func(what string, err error) {
				t.Helper()
				var he *hubcore.HubError
				if tc.status == 0 && err != nil {
					t.Errorf("%s: %v", what, err)
				}
				if tc.status != 0 && (!errors.As(err, &he) || he.HTTPStatus != tc.status || he.Code != hubcore.CodeUpstreamBadGateway) {
					t.Errorf("%s: %v, want %d", what, err, tc.status)
				}
			}
			sent := 0
			_, err = e.ExecuteStreamGenerate(context.Background(), in, func([]byte) error { sent++; return nil })
			check("stream", err)
			if sent != tc.sent {
				t.Errorf("%d frames passed on, want %d", sent, tc.sent)
			}
			if len(tc.frames) == 1 {
				_, err = e.ExecuteGenerate(context.Background(), in)
				check("generate", err)
			}
		})
	}
}
