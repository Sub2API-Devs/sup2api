package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Regression tests of the gateway defects of the survey of thread 26 (t2,
// .project-files/thread25-full/defects.md).

// cutJSONUpstream is a Gemini upstream whose first cuts answers a JSON body
// halfway (a 200 promising more than it sends); later calls answer whole.
func cutJSONUpstream(t *testing.T, cuts int) (*httptest.Server, func() int) {
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if n > cuts {
			_, _ = io.WriteString(w, gemWhole)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(gemWhole)))
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, gemWhole[:len(gemWhole)/2])
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() int {
		mu.Lock()
		defer mu.Unlock()
		return calls
	}
}

// D24: a JSON answer cut before anything was written is the attempt's
// upstream failure: another account answers.
func TestDefectD24CutJSONFailsOver(t *testing.T) {
	srv, calls := cutJSONUpstream(t, 1)
	e, _ := gemEnvAt(t, srv.URL)
	r := e.messages(gemBody(false))
	if r.status != http.StatusOK || r.json().Get("content.0.text").String() != "hello world" {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if n := calls(); n != 2 {
		t.Fatalf("upstream calls %d, want 2", n)
	}
	if rec := e.record(); !rec.Success || rec.AttemptTrail == nil || len(rec.AttemptTrail.Steps) != 2 {
		t.Fatalf("record %+v", rec)
	}
}

// D24: with every account cut, the client gets a 502 in its own error
// format, not gin's 404 page.
func TestDefectD24CutJSONEverywhere(t *testing.T) {
	srv, _ := cutJSONUpstream(t, 100)
	e, _ := gemEnvAt(t, srv.URL)
	r := e.messages(gemBody(false))
	if r.status != http.StatusBadGateway || r.json().Get("type").String() != "error" || strings.Contains(string(r.body), "404 page not found") {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if rec := e.record(); rec.Success || rec.StatusCode != http.StatusBadGateway {
		t.Fatalf("record success %v status %d", rec.Success, rec.StatusCode)
	}
}
