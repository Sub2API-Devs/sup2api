package main

import (
	"bufio"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

// POST /lines answers in its own framing, an injected status in its own
// error shape, and the scripts misbehave as they say.
func TestLines(t *testing.T) {
	s := newServer()
	srv := httptest.NewServer(s.handler())
	defer srv.Close()
	call := func(key string) (int, []string) {
		resp := post(t, srv, "/lines", map[string]string{"Authorization": "Bearer " + key}, `{"model":"m","stream":true}`)
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	}
	status, lines := call("k")
	if want := []string{`{"text":"Hello "}`, `{"text":"from "}`, `{"text":"mock-upstream."}`, `{"done":true,"in":120,"out":42}`}; status != 200 || strings.Join(lines, "|") != strings.Join(want, "|") {
		t.Fatalf("%d %q", status, lines)
	}
	if status, lines = call("k-status-429"); status != 429 || lines[0] != `{"message":"mock status 429"}` {
		t.Fatalf("%d %q", status, lines)
	}
	for script, want := range map[string]string{
		linesErrorFirst: `{"error":"overloaded"}`,
		linesErrorLate:  `{"text":"Hello "}|{"error":"overloaded"}`,
		linesCut:        `{"text":"Hello "}`,
	} {
		s.rules["k"] = &controlRule{APIKey: "k", Text: script}
		if status, lines = call("k"); status != 200 || strings.Join(lines, "|") != want {
			t.Fatalf("%s: %d %q", script, status, lines)
		}
	}

	// A flood is held up by a caller that does not read, and ends when it
	// does.
	s.rules["k"] = &controlRule{APIKey: "k", Text: linesFlood}
	resp := post(t, srv, "/lines", map[string]string{"Authorization": "Bearer k"}, `{}`)
	br := bufio.NewReaderSize(resp.Body, 64<<10)
	if _, err := br.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(io.Discard, br)
	if err != nil || !s.flood.finished.Load() || s.flood.written.Load() != linesFloodBytes || n < linesFloodBytes {
		t.Fatalf("flood: %d bytes read, %d written, finished %v, %v", n, s.flood.written.Load(), s.flood.finished.Load(), err)
	}
}
