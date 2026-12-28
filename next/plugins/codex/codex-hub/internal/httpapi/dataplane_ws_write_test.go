package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
)

// The callers stop serving a client that cannot be told its turn was refused.
func TestRejectWSTurnReportsAGoneClient(t *testing.T) {
	accepted := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		accepted <- conn
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseNow()
	conn := <-accepted
	defer conn.CloseNow()

	refusal := &engine.RequestParamError{Param: "service_tier", Code: "unsupported_service_tier", Message: "no"}
	if rejected, err := rejectWSTurn(ctx, conn, refusal); !rejected || err != nil {
		t.Fatalf("open connection: rejected %v, err %v", rejected, err)
	}
	if rejected, err := rejectWSTurn(ctx, conn, nil); rejected || err != nil {
		t.Fatalf("no error: rejected %v, err %v", rejected, err)
	}
	_ = conn.CloseNow()
	if rejected, err := rejectWSTurn(ctx, conn, refusal); !rejected || err == nil {
		t.Fatalf("gone client: rejected %v, err %v", rejected, err)
	}
}
