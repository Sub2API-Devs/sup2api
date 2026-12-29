package httpapi_test

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

const brokenFrame = "\n\nevent: error\ndata: " +
	`{"type":"error","code":"upstream_bad_gateway","message":"Upstream stream ended before completion / 上游流式响应未完成即中断",` +
	`"error":{"code":"upstream_bad_gateway","message":"Upstream stream ended before completion / 上游流式响应未完成即中断","type":"upstream_error"}}` +
	"\n\n"

// upstreamStream writes body and then ends the answer properly or breaks the connection.
func upstreamStream(contentType, body string, cut bool) *http.HandlerFunc {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
		_ = http.NewResponseController(w).Flush()
		if cut {
			panic(http.ErrAbortHandler)
		}
	})
	return &h
}

// postRaw returns what a client reads, and the error its connection ends with.
func postRaw(ctx context.Context, t *testing.T, env *hubTestEnv, path, key, body string) (string, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, env.httpSrv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(resp.Body)
	return string(raw), err
}

// A stream that stops early must not look like a finished answer.
func TestBrokenStreamsEndWithAnErrorEvent(t *testing.T) {
	const (
		created   = "event: response.created\ndata: {\"type\":\"response.created\"}\n\n"
		half      = "event: response.output_text.delta\ndata: {\"type\":\"respon"
		completed = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"
		failed    = "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"server_error\"}}}\n\n"
	)
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	accID, ak := importTestAccount(t, env, adminTok, nil)
	const turn = `{"model":"gpt-6-sol","input":"hi","stream":true}`
	var calls int64
	for _, tc := range []struct {
		name, body string
		cut, event bool
	}{
		{"connection lost", created, true, true},
		{"connection lost inside an event", created + half, true, true},
		{"no final event", created, false, true},
		{"nothing at all", "", false, true},
		{"complete", created + completed, false, false},
		{"lost after the final event", created + completed, true, false},
		{"failure reported by the upstream", created + failed, false, false},
		{"lost after a reported failure", created + failed, true, false},
	} {
		if err := env.st.ClearAccountLastError(t.Context(), accID); err != nil {
			t.Fatal(err)
		}
		env.upstream.responsesOverride.Store(upstreamStream("text/event-stream", tc.body, tc.cut))
		got, err := postRaw(t.Context(), t, env, "/v1/responses", ak, turn)
		want := tc.body
		if tc.event {
			want += brokenFrame
		}
		if err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", tc.name, got, err, want)
		}
		calls++
		if v := waitForAccountRequests(t, env, accID, calls); strings.Contains(v.LastError, "stream ended before completion") != tc.event {
			t.Errorf("%s: last_error = %q", tc.name, v.LastError)
		}
	}
	for line := range strings.SplitSeq(brokenFrame, "\n") {
		if data, ok := strings.CutPrefix(line, "data: "); ok && gjson.Get(data, "error.code").Str != "upstream_bad_gateway" {
			t.Errorf("error event %s", data)
		}
	}

	// Without events, only the broken connection itself can tell.
	env.upstream.imagesOverride.Store(upstreamStream("application/json", `{"data":[{"b64_json":"aGVs`, true))
	if got, err := postRaw(t.Context(), t, env, "/v1/images/generations", ak, `{"model":"gpt-image-2","prompt":"a cat"}`); err == nil {
		t.Errorf("half an image looks complete: %q", got)
	}
	calls++
	if v := waitForAccountRequests(t, env, accID, calls); v.LastError == "" {
		t.Error("the lost image was not recorded")
	}
}

// A client that hangs up is not the upstream's fault.
func TestCanceledStreamIsNoAccountError(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	accID, ak := importTestAccount(t, env, adminTok, nil)
	open := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.created\"}\n\n")
		_ = http.NewResponseController(w).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	})
	env.upstream.responsesOverride.Store(&open)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, env.httpSrv.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-6-sol","input":"hi"}`))
	req.Header.Set("Authorization", "Bearer "+ak)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	cancel()
	if v := waitForAccountRequests(t, env, accID, 1); v.LastError != "" {
		t.Errorf("last_error = %q", v.LastError)
	}
}
