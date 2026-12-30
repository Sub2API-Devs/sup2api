package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
)

const wantBudgetBody = `{"error":{"code":"service_unavailable","message":"in-flight request body budget exceeded","type":"server_error"}}`

func budgetServer(t *testing.T, cfg *config.Config, handle gin.HandlerFunc) *httptest.Server {
	t.Helper()
	r, err := NewRouter(nil)
	if err != nil {
		t.Fatal(err)
	}
	r.POST("/v1/x", handle)
	r.POST("/api/v1/x", handle)
	srv := httptest.NewServer(LimitInflightBodies(AbortableHandler(r), cfg))
	t.Cleanup(srv.Close)
	return srv
}

func postBody(t *testing.T, url string, size int, chunked bool) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(strings.Repeat("x", size)))
	if err != nil {
		t.Fatal(err)
	}
	if chunked {
		req.ContentLength = -1
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp, string(out)
}

func TestLimitInflightBodies(t *testing.T) {
	entered, leave := make(chan struct{}), make(chan struct{})
	var started atomic.Bool
	srv := budgetServer(t, &config.Config{MaxBodyMB: 2, MaxInflightBodyMB: 1}, func(c *gin.Context) {
		if _, ok := ReadBody(c, 2<<20); ok {
			if started.CompareAndSwap(false, true) {
				close(entered)
				<-leave
			}
			c.Status(http.StatusOK)
		}
	})
	const size = 700 << 10
	done := make(chan int, 1)
	go func() {
		resp, _ := postBody(t, srv.URL+"/v1/x", size, false)
		done <- resp.StatusCode
	}()
	<-entered
	for _, chunked := range []bool{false, true} {
		resp, body := postBody(t, srv.URL+"/v1/x", size, chunked)
		if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "1" || body != wantBudgetBody {
			t.Fatalf("chunked=%v: %d %v %s", chunked, resp.StatusCode, resp.Header, body)
		}
	}
	if resp, _ := postBody(t, srv.URL+"/api/v1/x", size, false); resp.StatusCode != http.StatusOK {
		t.Fatalf("the management API was counted: %d", resp.StatusCode)
	}
	close(leave)
	if code := <-done; code != http.StatusOK {
		t.Fatalf("first request: %d", code)
	}
	for range 3 { // each gives its bytes back
		if resp, body := postBody(t, srv.URL+"/v1/x", size, true); resp.StatusCode != http.StatusOK {
			t.Fatalf("after release: %d %s", resp.StatusCode, body)
		}
	}
}

func TestLimitInflightBodiesOffAndBodyLimitFirst(t *testing.T) {
	read := func(c *gin.Context) {
		if _, ok := ReadBody(c, 1<<20); ok {
			c.Status(http.StatusOK)
		}
	}
	off := budgetServer(t, &config.Config{MaxBodyMB: 1}, func(c *gin.Context) {
		if h := HoldBody(c.Request.Context()); h.Take(1<<40) != nil {
			t.Error("a hold without a budget refused")
		}
		read(c)
	})
	if resp, _ := postBody(t, off.URL+"/v1/x", 1<<20, false); resp.StatusCode != http.StatusOK {
		t.Fatalf("off: %d", resp.StatusCode)
	}
	on := budgetServer(t, &config.Config{MaxBodyMB: 1, MaxInflightBodyMB: 4}, read)
	if resp, _ := postBody(t, on.URL+"/v1/x", 5<<20, false); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("above the body limit: %d, want 413", resp.StatusCode)
	}
}

func TestBodyHold(t *testing.T) {
	b := &bodyBudget{limit: 100}
	ctx := context.WithValue(t.Context(), bodyBudgetKey{}, b)
	h, other := HoldBody(ctx), HoldBody(ctx)
	if h.Take(60) != nil || h.Take(80) != nil || b.used.Load() != 80 {
		t.Fatalf("a new turn replaces the previous one: %d held", b.used.Load())
	}
	if err := other.Take(21); !errors.Is(err, ErrBodyBudget) || b.used.Load() != 80 {
		t.Fatalf("Take = %v, %d held", err, b.used.Load())
	}
	h.Release()
	h.Release()
	if other.Take(100) != nil {
		t.Fatal("no room after a release")
	}
	other.Release()

	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			h := HoldBody(ctx)
			for range 1000 {
				_ = h.Take(30)
				if used := b.used.Load(); used > b.limit {
					t.Errorf("%d held of %d", used, b.limit)
				}
				h.Release()
			}
		})
	}
	wg.Wait()
	if b.used.Load() != 0 {
		t.Fatalf("%d bytes leaked", b.used.Load())
	}
}
