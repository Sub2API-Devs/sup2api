package transport

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCheckDialAddress(t *testing.T) {
	for _, tc := range []struct {
		addr                     string
		blocked, blockedIfPrivOK bool
	}{
		{"8.8.8.8:443", false, false},
		{"[2001:4860:4860::8888]:443", false, false},
		{"127.0.0.1:1080", true, false},
		{"[::1]:1080", true, false},
		{"[::ffff:10.0.0.5]:1080", true, false},
		{"10.1.2.3:1080", true, false},
		{"192.168.1.1:1080", true, false},
		{"[fd12:3456::1]:1080", true, false},
		{"[fe80::1%eth0]:1080", true, false},
		{"0.0.0.0:1080", true, false},
		{"[::]:1080", true, false},
		{"100.64.0.1:1080", true, false},
		{"100.128.0.1:1080", false, false},
		{"[64:ff9b::7f00:1]:1080", true, false},
		{"[64:ff9b::808:808]:443", false, false},
		{"169.254.169.254:80", true, true},
		{"100.100.100.200:80", true, true},
		{"[fd00:ec2::254]:80", true, true},
		{"[64:ff9b::a9fe:a9fe]:80", true, true},
	} {
		if got := checkDialAddress(tc.addr, false) != nil; got != tc.blocked {
			t.Errorf("%s: blocked=%v, want %v", tc.addr, got, tc.blocked)
		}
		if got := checkDialAddress(tc.addr, true) != nil; got != tc.blockedIfPrivOK {
			t.Errorf("%s with private allowed: blocked=%v, want %v", tc.addr, got, tc.blockedIfPrivOK)
		}
	}
	for _, host := range []string{"metadata.goog", "metadata.google.internal", "100.100.100.200", "169.254.169.254"} {
		if _, err := IsAllowedTargetURL("http://"+host+"/", true); err == nil {
			t.Errorf("metadata host %s allowed", host)
		}
	}
}

// localhost stands for a public-looking proxy name whose DNS answer points into the host.
func TestProxyNameResolvingToLoopbackIsRefused(t *testing.T) {
	var accepted atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		accepted.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxySrv.Close()
	_, port, _ := net.SplitHostPort(proxySrv.Listener.Addr().String())

	for _, scheme := range []string{"http", "socks5"} {
		pool := NewPool(PoolOptions{})
		_, err := pool.Do(context.Background(), Request{
			AccountID: 1, ProxyURL: scheme + "://localhost:" + port, RequireProxy: true, URL: "https://ipinfo.io/json",
		})
		_ = pool.Close(context.Background())
		var blocked *DisallowedTargetError
		if !IsProxyError(err) || !strings.Contains(err.Error(), "disallowed outbound target") {
			t.Fatalf("%s: want a proxy error from the dial guard, got %v", scheme, err)
		}
		if scheme == "http" && !errors.As(err, &blocked) {
			t.Fatalf("dial guard error is not unwrappable: %v", err)
		}
	}
	if accepted.Load() != 0 {
		t.Fatal("the loopback listener was contacted")
	}

	pool := NewPool(PoolOptions{AllowPrivateProxy: true})
	defer func() { _ = pool.Close(context.Background()) }()
	_, err := pool.Do(context.Background(), Request{AccountID: 1, ProxyURL: "http://localhost:" + port, URL: "https://ipinfo.io/json"})
	if err == nil || accepted.Load() != 1 {
		t.Fatalf("AllowPrivateProxy must reach the proxy: accepted=%d err=%v", accepted.Load(), err)
	}
}

func TestConcurrentRequestsOfOneAccountAreNotQueued(t *testing.T) {
	const parallel = 24
	var arrived sync.WaitGroup
	arrived.Add(parallel)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		arrived.Done()
		arrived.Wait() // answers only once every request has reached the server
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	pool := NewPool(PoolOptions{AllowPrivate: true, InsecureSkipVerifyForTest: true})
	defer func() { _ = pool.Close(context.Background()) }()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	errs := make(chan error, parallel)
	for range parallel {
		go func() {
			resp, err := pool.Do(ctx, Request{AccountID: 1, URL: srv.URL})
			if err == nil {
				_, err = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
			errs <- err
		}()
	}
	for range parallel {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent request failed: %v", err)
		}
	}
}

func newHTTP2Server(t *testing.T, handler http.HandlerFunc, closed *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = true
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateClosed && closed != nil {
			closed.Add(1)
		}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func TestEvictedHTTP2ConnectionClosesAfterItsLastStream(t *testing.T) {
	var closed atomic.Int32
	finish := make(chan struct{})
	srv := newHTTP2Server(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("a"))
		w.(http.Flusher).Flush()
		<-finish
		_, _ = w.Write([]byte("b"))
	}, &closed)
	pool := NewPool(PoolOptions{AllowPrivate: true, InsecureSkipVerifyForTest: true})
	defer func() { _ = pool.Close(context.Background()) }()
	resp, err := pool.Do(context.Background(), Request{AccountID: 1, PreferHTTP2: true, URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if n := pool.EvictIdle(time.Nanosecond, time.Now().Add(time.Hour)); n != 0 {
		t.Fatalf("a streaming entry was reaped as idle: %d", n)
	}
	pool.InvalidateAccount(1)
	close(finish)
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "ab" {
		t.Fatalf("eviction broke the running stream: %q %v", body, err)
	}
	_ = resp.Body.Close()
	deadline := time.Now().Add(5 * time.Second)
	for closed.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("evicted HTTP/2 connection stayed open after its last stream")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestResponseHeaderTimeoutIsOptInAndCoversHTTP2(t *testing.T) {
	srv := newHTTP2Server(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(400 * time.Millisecond):
		case <-r.Context().Done():
		}
		_, _ = w.Write([]byte("late"))
	}, nil)
	for _, http2 := range []bool{false, true} {
		for _, limit := range []time.Duration{0, 80 * time.Millisecond} {
			pool := NewPool(PoolOptions{AllowPrivate: true, InsecureSkipVerifyForTest: true, ResponseHeaderTimeout: limit})
			resp, err := pool.Do(context.Background(), Request{AccountID: 1, PreferHTTP2: http2, URL: srv.URL})
			if (err != nil) != (limit > 0) {
				t.Errorf("http2=%v limit=%s: err=%v", http2, limit, err)
			}
			if err == nil {
				_ = resp.Body.Close()
			}
			_ = pool.Close(context.Background())
		}
	}
}
