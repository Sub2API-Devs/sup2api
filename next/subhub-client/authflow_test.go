package subhubclient

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

func TestAuthSessionStore(t *testing.T) {
	h := newFakeHost()
	s := NewAuthSessionStore(h.fn())
	saved := AuthSession{Flow: "oauth", SessionID: "sid-secret", UserID: 1, AccountID: 7, Data: json.RawMessage(`{"a":1}`)}
	if err := s.Save(t.Context(), saved, OAuthSessionTTL); err != nil {
		t.Fatal(err)
	}
	for k, v := range h.kv.items {
		if strings.Contains(k, "sid-secret") || strings.Contains(string(v), "sid-secret") || h.kv.ttls[k] != OAuthSessionTTL {
			t.Errorf("stored %q = %s for %v", k, v, h.kv.ttls[k])
		}
	}
	got, err := s.Verify(t.Context(), "oauth", "sid-secret", 1, 7)
	if err != nil || got.SessionID != "sid-secret" || got.UserID != 1 || got.AccountID != 7 || string(got.Data) != `{"a":1}` {
		t.Fatalf("Verify = %+v, %v", got, err)
	}
	for name, tc := range map[string]struct {
		flow, sid     string
		user, account int64
		want          error
		status        int32
	}{
		"another user":    {"oauth", "sid-secret", 2, 7, ErrAuthSessionForeign, 403},
		"another account": {"oauth", "sid-secret", 1, 8, ErrAuthSessionForeign, 403},
		"no account":      {"oauth", "sid-secret", 1, 0, ErrAuthSessionForeign, 403},
		"another flow":    {"device", "sid-secret", 1, 7, ErrAuthSessionExpired, 404},
		"unknown":         {"oauth", "x", 1, 7, ErrAuthSessionExpired, 404},
		"no user":         {"oauth", "sid-secret", 0, 7, ErrAuthSessionExpired, 404},
	} {
		_, err := s.Verify(t.Context(), tc.flow, tc.sid, tc.user, tc.account)
		if !errors.Is(err, tc.want) || AuthSessionErrorResponse(err).GetStatus() != tc.status {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := s.Delete(t.Context(), "oauth", "sid-secret"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(t.Context(), "oauth", "sid-secret", 1, 7); !errors.Is(err, ErrAuthSessionExpired) {
		t.Errorf("after Delete: %v", err)
	}
	for _, bad := range []AuthSession{{SessionID: "x", UserID: 1}, {Flow: "f", UserID: 1}, {Flow: "f", SessionID: "x"}} {
		if s.Save(t.Context(), bad, time.Minute) == nil {
			t.Errorf("saved %+v", bad)
		}
	}
	if s.Save(t.Context(), saved, 0) == nil {
		t.Error("saved a session forever")
	}
	if AuthSessionErrorResponse(nil) != nil || AuthSessionErrorResponse(errors.New("kv")).GetStatus() != 503 {
		t.Error("AuthSessionErrorResponse")
	}
}

func TestResolveProxyTicket(t *testing.T) {
	const manifest = `{"apiVersion": 1, "key": "rt", "version": "0.1.0", "publisher": "test", "runtime": "grpc",
		"ui": {"settings": {"entry": "ui/iframe/index.html", "upstreamFields": ["hub_base_url"]}}}`
	var proxyURL string
	r := pluginsdk.NewRouter()
	r.Handle("POST", "/start", func(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
		var bad *pluginv1.HTTPResponse
		if proxyURL, bad = ResolveProxyTicket(ctx, req); bad != nil {
			return bad, nil
		}
		return &pluginv1.HTTPResponse{Status: 204}, nil
	})
	h := pluginsdktest.Start(t, r, pluginsdktest.Options{Manifest: []byte(manifest)})
	h.Host.ResolveProxyTicketFunc = func(_ context.Context, ticket string) (*pluginv1.AccountProxy, error) {
		switch ticket {
		case "direct":
			return nil, nil
		case "proxied":
			return &pluginv1.AccountProxy{Protocol: "http", Host: "p", Port: 80, Username: "u", Password: "x"}, nil
		case "broken":
			return &pluginv1.AccountProxy{Protocol: "http"}, nil
		case "down":
			return nil, status.Error(codes.Unavailable, "down")
		}
		return nil, status.Error(codes.InvalidArgument, "expired")
	}
	for _, tc := range []struct {
		ticket string
		status int32
		url    string
	}{
		{"", 204, ""}, {"direct", 204, ""}, {"proxied", 204, "http://u:x@p:80"}, {"broken", 400, ""}, {"old", 400, ""}, {"down", 503, ""},
	} {
		req := consoleRequest(``)
		req.RoutePath = "/start"
		if tc.ticket != "" {
			req.Headers = map[string]*pluginv1.HeaderValues{"x-sub2api-proxy-ticket": {Values: []string{tc.ticket}}}
		}
		call := h.Host.BeginRoute()
		req.ExecutionToken = call.Token()
		resp, err := h.HTTP.HandleHTTP(t.Context(), req)
		call.End()
		if err != nil {
			t.Fatal(err)
		}
		if resp.GetStatus() != tc.status || proxyURL != tc.url {
			t.Errorf("%q: %d %s, proxy %q", tc.ticket, resp.GetStatus(), resp.GetBody(), proxyURL)
		}
	}
}
