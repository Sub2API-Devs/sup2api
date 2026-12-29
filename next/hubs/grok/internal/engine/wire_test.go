package engine

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/andybalholm/brotli"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
)

func TestLoopChecksDoNotReachTheCaller(t *testing.T) {
	const (
		created   = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\"}}\n\n"
		completed = "event: response.completed\nid: 7\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\"}}\n\n"
		quoted    = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"response.doom_loop_check\"}\n\n"
		check     = "data: {\"type\":\"response.doom_loop_check\",\"doom_loop_check\":{\"triggers\":[\"x\"]}}\n\n"
	)
	for name, frame := range map[string]string{
		"named":      "event: response.doom_loop_check\n" + check,
		"other name": "id: 3\nevent: message\n" + check,
		"unnamed":    check,
		"crlf":       strings.ReplaceAll("event: response.doom_loop_check\n"+check, "\n", "\r\n"),
	} {
		for _, wrap := range []func(io.Reader) io.Reader{func(r io.Reader) io.Reader { return r }, iotest.OneByteReader} {
			r := stream(t, grok.KindResponses, wrap(strings.NewReader(created+frame+quoted+frame+completed)), false)
			if r.out != created+quoted+completed || !r.completed || r.failure != nil {
				t.Errorf("%s: completed %v, failure %v\n%s", name, r.completed, r.failure, r.out)
			}
		}
	}
	// Lines held back are not lost when the stream breaks off.
	if r := stream(t, grok.KindResponses, strings.NewReader("event: response.created\n"), true); r.out != "event: response.created\n" {
		t.Errorf("a cut event became %q", r.out)
	}
}

func TestLoopFindingsAreCutOutOfTheLastEvent(t *testing.T) {
	const findings = `,"doom_loop_check":{"triggers":[{"kind":"exact","at":[1,2]}]}`
	for _, typ := range []string{"response.completed", "response.incomplete"} {
		for _, end := range []string{"\n", "\r\n"} {
			event := func(extra string) string {
				return "event: " + typ + end + `data: {"type":"` + typ + `","response":{"id":"r1","output":[{"text":"doom_loop_check  <&>"}]` + extra +
					`,"usage":{"total_tokens":12345678901234567890}},"sequence_number": 9}` + end + end
			}
			r := stream(t, grok.KindResponses, strings.NewReader(event(findings)), false)
			if r.out != event("") || !r.completed || len(r.ids) != 1 || r.ids[0] != "r1" {
				t.Errorf("%s: completed %v, IDs %v\n got %q\nwant %q", typ, r.completed, r.ids, r.out, event(""))
			}
		}
	}
}

// Rows of earlier versions have the end of the month in PeriodEnd and no QuotaResetAt.
func TestOnlyTheQuotaWindowSaysWhenTheQuotaResets(t *testing.T) {
	month, week := time.Now().Add(22*24*time.Hour), time.Now().Add(3*24*time.Hour)
	acc := &store.AccountRuntime{}
	acc.PeriodEnd = &month
	if got := quotaResets(acc); !got.IsZero() {
		t.Errorf("without a quota window: %v", got)
	}
	acc.QuotaResetAt = &week
	if got := quotaResets(acc); !got.Equal(week) {
		t.Errorf("quota resets at %v, want %v", got, week)
	}
}

func TestABrokenImageStreamIsAFailure(t *testing.T) {
	src := io.MultiReader(strings.NewReader("data: {\"b64_json\":\"AA\"}\n\n"), iotest.ErrReader(errors.New("reset")))
	if r := stream(t, grok.KindImages, src, false); r.completed || r.failure == nil {
		t.Errorf("completed %v, failure %v", r.completed, r.failure)
	}
	refused := "data: {\"error\":{\"code\":\"engine_melted\",\"message\":\"oops\"}}\n\n"
	if r := stream(t, grok.KindImages, strings.NewReader(refused), false); r.completed || r.failure == nil || !strings.Contains(r.out, "oops (engine_melted)") {
		t.Errorf("completed %v, %s", r.completed, r.out)
	}
}

// Every event must come out as soon as it was sent, not when the stream ends.
func TestBrotliIsDecodedAsItArrives(t *testing.T) {
	r, w := io.Pipe()
	resp := &http.Response{Header: http.Header{"Content-Encoding": {"BR"}, "Content-Length": {"9"}}, ContentLength: 9, Body: r}
	decodeBody(resp)
	if len(resp.Header) != 0 || resp.ContentLength != -1 {
		t.Errorf("headers = %v, length %d", resp.Header, resp.ContentLength)
	}
	enc := brotli.NewWriter(w)
	events := []string{"data: 1\n\n", "data: 2\n\n"}
	next := make(chan string)
	defer close(next)
	go func() {
		for event := range next {
			_, _ = io.WriteString(enc, event)
			_ = enc.Flush()
		}
	}()
	for _, event := range events {
		next <- event
		got := make([]byte, len(event))
		if _, err := io.ReadFull(resp.Body, got); err != nil || string(got) != event {
			t.Fatalf("read %q, %v", got, err)
		}
	}
	_ = resp.Body.Close()
	if _, err := w.Write([]byte("x")); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("the source is still open: %v", err)
	}
}

func TestReadWhole(t *testing.T) {
	for size, want := range map[int]error{4: nil, 5: errTooLarge} {
		body, err := readWhole(bytes.NewReader(make([]byte, size)), 4)
		if !errors.Is(err, want) || (err == nil && len(body) != size) {
			t.Errorf("%d bytes: read %d, %v", size, len(body), err)
		}
	}
}
