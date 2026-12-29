package transport_test

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/transport"
)

func TestAllowlistAndSSRFProtection(t *testing.T) {
	if _, err := transport.IsAllowedTargetURL("https://daily-cloudcode-pa.googleapis.com/v1internal:generateContent", false); err != nil {
		t.Fatalf("googleapis.com rejected: %v", err)
	}
	if _, err := transport.IsAllowedTargetURL("https://accounts.google.com/o/oauth2/v2/auth", false); err != nil {
		t.Fatalf("accounts.google.com rejected: %v", err)
	}
	if _, err := transport.IsAllowedTargetURL("https://ipinfo.io/json", false); err != nil {
		t.Fatalf("ipinfo.io rejected: %v", err)
	}
	if _, err := transport.IsAllowedTargetURL("https://evil.example.com/v1", false); err == nil {
		t.Fatal("expected non-allowlisted domain to fail when allowPrivate=false")
	}
	if _, err := transport.IsAllowedTargetURL("http://127.0.0.1:8080/mock", false); err == nil {
		t.Fatal("expected loopback to fail when allowPrivate=false")
	}
	if _, err := transport.IsAllowedTargetURL("http://127.0.0.1:8080/mock", true); err != nil {
		t.Fatalf("loopback should pass when allowPrivate=true: %v", err)
	}
	if _, err := transport.IsAllowedTargetURL("http://169.254.169.254/latest/meta-data", true); err == nil {
		t.Fatal("cloud metadata IP must always be blocked even when allowPrivate=true")
	}
}

func TestSOCKS5RemoteDNSAndLRUEviction(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Goog-Api-Client"); got != "" {
			t.Errorf("gl-node X-Goog-Api-Client should have been stripped, got %q", got)
		}
		_, _ = w.Write([]byte("socks-ok"))
	}))
	defer target.Close()

	_, targetPortStr, _ := net.SplitHostPort(strings.TrimPrefix(target.URL, "http://"))
	var sawATYPDomain atomic.Bool
	var sawDomain string

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			c, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			go handleFakeSOCKS5(c, targetPortStr, &sawATYPDomain, &sawDomain)
		}
	}()

	pool := transport.NewPool(transport.PoolOptions{
		MaxEntries:   2,
		IdleTimeout:  time.Minute,
		ReapInterval: time.Hour,
		AllowPrivate: true,
	})
	defer func() { _ = pool.Close(context.Background()) }()

	proxyURL := "socks5://user1:secretpass@" + ln.Addr().String()
	// Use a synthetic unresolvable domain name to prove local DNS is NOT called (remote DNS ATYP=0x03).
	resp, err := pool.Do(context.Background(), transport.Request{
		AccountID:    1,
		ProxyURL:     proxyURL,
		RequireProxy: true,
		Method:       http.MethodPost,
		URL:          "http://unresolvable-remote-dns.googleapis.test:" + targetPortStr + "/v1",
		Headers:      map[string]string{"X-Goog-Api-Client": "gl-node/22.0.0"},
		Body:         []byte(`{"ping":1}`),
	})
	if err != nil {
		t.Fatalf("pool.Do via SOCKS5 failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "socks-ok" || !sawATYPDomain.Load() || sawDomain != "unresolvable-remote-dns.googleapis.test" {
		t.Fatalf("SOCKS5 remote DNS failed: body=%q atypDomain=%v domain=%q", string(body), sawATYPDomain.Load(), sawDomain)
	}

	// Verify LRU capacity eviction and idle reaping.
	for _, id := range []int64{2, 3} {
		r, dErr := pool.Do(context.Background(), transport.Request{
			AccountID: id,
			Method:    http.MethodGet,
			URL:       target.URL,
		})
		if dErr != nil {
			t.Fatalf("pool.Do(%d): %v", id, dErr)
		}
		_ = r.Body.Close()
	}
	st := pool.Stats()
	if st.Entries != 2 || st.Evicted != 1 {
		t.Fatalf("expected 2 entries and 1 eviction, got %+v", st)
	}
	reaped := pool.EvictIdle(10*time.Millisecond, time.Now().Add(time.Second))
	if reaped != 2 || pool.Stats().Entries != 0 {
		t.Fatalf("expected 2 idle entries reaped, got %d", reaped)
	}
}

func TestUTLSHTTP2AndSeamlessH1Fallback(t *testing.T) {
	// Server 1: TLS server offering ONLY http/1.1 (NextProtos = ["http/1.1"]) while client sets PreferHTTP2=true.
	h1OnlySrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, _ = w.Write([]byte("h1-fallback:" + string(b)))
	}))
	h1OnlySrv.TLS = &tls.Config{NextProtos: []string{"http/1.1"}}
	h1OnlySrv.StartTLS()
	defer h1OnlySrv.Close()

	// Server 2: TLS server with HTTP/2 enabled.
	h2Srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("h2-ok"))
	}))
	h2Srv.EnableHTTP2 = true
	h2Srv.StartTLS()
	defer h2Srv.Close()

	pool := transport.NewPool(transport.PoolOptions{
		AllowPrivate:              true,
		InsecureSkipVerifyForTest: true,
	})
	defer func() { _ = pool.Close(context.Background()) }()

	for _, prof := range []string{"golang", "chrome", "randomized"} {
		resp, err := pool.Do(context.Background(), transport.Request{
			AccountID:   10,
			Profile:     prof,
			PreferHTTP2: true,
			Method:      http.MethodPost,
			URL:         h1OnlySrv.URL,
			Body:        []byte(prof),
		})
		if err != nil {
			t.Fatalf("H1 fallback failed for profile %s: %v", prof, err)
		}
		got, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(got) != "h1-fallback:"+prof {
			t.Fatalf("unexpected fallback body for %s: %q", prof, string(got))
		}
	}

	resp2, err := pool.Do(context.Background(), transport.Request{
		AccountID:   20,
		Profile:     "golang",
		PreferHTTP2: true,
		Method:      http.MethodGet,
		URL:         h2Srv.URL,
	})
	if err != nil {
		t.Fatalf("H2 request failed: %v", err)
	}
	_ = resp2.Body.Close()
	if pool.Stats().H2Hits == 0 || pool.Stats().H1Hits == 0 {
		t.Fatalf("expected both H2Hits and H1Hits > 0, got %+v", pool.Stats())
	}
}

func handleFakeSOCKS5(c net.Conn, targetPortStr string, sawATYPDomain *atomic.Bool, sawDomain *string) {
	defer c.Close()
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(c, hdr); err != nil {
		return
	}
	methods := make([]byte, int(hdr[1]))
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	// Require username/password auth (0x02).
	_, _ = c.Write([]byte{0x05, 0x02})
	authVer := make([]byte, 2)
	if _, err := io.ReadFull(c, authVer); err != nil {
		return
	}
	uBuf := make([]byte, int(authVer[1]))
	_, _ = io.ReadFull(c, uBuf)
	pLen := make([]byte, 1)
	_, _ = io.ReadFull(c, pLen)
	pBuf := make([]byte, int(pLen[0]))
	_, _ = io.ReadFull(c, pBuf)
	if string(uBuf) != "user1" || string(pBuf) != "secretpass" {
		_, _ = c.Write([]byte{0x01, 0x01})
		return
	}
	_, _ = c.Write([]byte{0x01, 0x00})

	reqHead := make([]byte, 4)
	if _, err := io.ReadFull(c, reqHead); err != nil {
		return
	}
	if reqHead[3] == 0x03 {
		sawATYPDomain.Store(true)
		dLen := make([]byte, 1)
		_, _ = io.ReadFull(c, dLen)
		dom := make([]byte, int(dLen[0]))
		_, _ = io.ReadFull(c, dom)
		*sawDomain = string(dom)
	}
	portBytes := make([]byte, 2)
	_, _ = io.ReadFull(c, portBytes)
	_ = binary.BigEndian.Uint16(portBytes)

	up, err := net.Dial("tcp", "127.0.0.1:"+targetPortStr)
	if err != nil {
		return
	}
	defer up.Close()
	_, _ = c.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
	go func() { _, _ = io.Copy(up, c) }()
	_, _ = io.Copy(c, up)
}
