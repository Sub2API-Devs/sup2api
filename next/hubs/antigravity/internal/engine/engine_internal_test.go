package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestPersistedSettingsOnStart(t *testing.T) {
	newEngine := func() *Engine {
		return &Engine{settings: DefaultSettings("/opt/agy", "https://daily-cloudcode-pa.googleapis.com")}
	}

	e := newEngine()
	if err := e.LoadPersistedSettings([]byte(`{"agy_bin":"/old/agy","require_proxy":true,"upstream_base_url":"https://cloudcode-pa.googleapis.com"}`)); err != nil {
		t.Fatal(err)
	}
	if s := e.Settings(); s.AgyBin != "/opt/agy" || !s.RequireProxy || s.UpstreamBaseURL != "https://cloudcode-pa.googleapis.com" {
		t.Fatalf("settings = %+v", s)
	}
	e = newEngine()
	if err := e.LoadPersistedSettings(nil); err != nil || e.Settings().UpstreamBaseURL != "https://daily-cloudcode-pa.googleapis.com" {
		t.Fatalf("without a document: %v, %+v", err, e.Settings())
	}
	for _, bad := range []string{`{"require_proxy":`, `[]`, `{"session_recycle_turns":1}`} {
		if err := newEngine().LoadPersistedSettings([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	for raw, ok := range map[string]bool{`{"agy_bin":""}`: true, `{"agy_bin":"/opt/agy"}`: true, `{"agy_bin":"/bin/sh"}`: false} {
		if err := newEngine().UpdateSettings([]byte(raw)); (err == nil) != ok {
			t.Errorf("UpdateSettings(%s) = %v", raw, err)
		}
	}
}

func TestAbandonedCall(t *testing.T) {
	live := context.Background()
	canceled, cancel := context.WithCancel(live)
	cancel()
	expired, cancelExpired := context.WithDeadline(live, time.Now().Add(-time.Second))
	defer cancelExpired()
	for name, tc := range map[string]struct {
		ctx  context.Context
		err  error
		want int
	}{
		"client gone":          {canceled, context.Canceled, 499},
		"write failed":         {live, fmt.Errorf("stream: %w", &clientWriteError{err: errors.New("broken pipe")}), 499},
		"out of time":          {expired, context.DeadlineExceeded, http.StatusGatewayTimeout},
		"upstream's own fault": {live, context.DeadlineExceeded, 0},
	} {
		got := 0
		if he := abandonedCall(tc.ctx, tc.err); he != nil {
			got = he.HTTPStatus
		}
		if got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}

func TestAutoSendsDocumentsThroughUTLS(t *testing.T) {
	for part, want := range map[string]bool{
		`{"text":"x"}`: false,
		`{"inlineData":{"mimeType":"image/png","data":"AA"}}`:         false,
		`{"inline_data":{"mime_type":"application/pdf","data":"AA"}}`: true,
		`{"inlineData":{"mimeType":"audio/wav","data":"AA"}}`:         true,
		`{"fileData":{"fileUri":"gs://b/o"}}`:                         true,
	} {
		req, err := decodeGenerateBody([]byte(`{"contents":[{"parts":[` + part + `]}]}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := hasNonImageMedia(req); got != want {
			t.Errorf("%s: %v, want %v", part, got, want)
		}
	}
}
