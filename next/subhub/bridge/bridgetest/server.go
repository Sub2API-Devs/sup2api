package bridgetest

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync/atomic"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
)

const testToken = "bridgetest-loopback-token-0123456789"

// TB is the part of testing.TB this package needs.
type TB interface {
	Helper()
	Cleanup(func())
	Fatalf(format string, args ...any)
}

// Server is a running in-process bridge.
type Server struct {
	addr   string
	client atomic.Pointer[bridge.Client]
}

// NewServer starts a bridge that stops with the test.
func NewServer(t TB, opts Options) *Server {
	t.Helper()
	s := &Server{}
	handler := NewHandler(testToken, s.forwardTap, opts)
	srv := httptest.NewServer(handler)
	s.addr = strings.TrimPrefix(srv.URL, "http://")
	t.Cleanup(func() {
		handler.Close()
		srv.Close()
	})
	return s
}

// Config returns a bridge configuration connecting to the server. stdout lines are lost until Attach is called.
func (s *Server) Config() bridge.Config {
	return bridge.Config{
		AllowPrivate:      true,
		AllowPrivateProxy: true,
		UpstreamTransport: &pluginv1.UpstreamTransport{Network: "tcp", Address: s.addr, Token: testToken, Websocket: true},
	}
}

// Attach delivers stdout lines to the stdout callback of client, as the supervisor does for a real helper.
func (s *Server) Attach(client *bridge.Client) { s.client.Store(client) }

func (s *Server) forwardTap(line []byte) {
	client := s.client.Load()
	if client == nil {
		return
	}
	if fn := client.OnStdoutLine(); fn != nil {
		fn(line)
	}
}

// NewClient returns a client of a new Server with its stdout attached. Both stop with the test.
func NewClient(t TB, opts Options) *bridge.Client {
	t.Helper()
	srv := NewServer(t, opts)
	client, err := bridge.Start(context.Background(), srv.Config())
	if err != nil {
		t.Fatalf("start bridgetest client: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	srv.Attach(client)
	return client
}
