package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// PageBounds is Pagination's clamp: page 1 to 1,000,000, size 1 to 200 with
// 20 for none, so a paged query never gets a negative LIMIT or OFFSET.
func TestPageBounds(t *testing.T) {
	for _, c := range []struct{ page, size, wantPage, wantSize int }{
		{1, 20, 1, 20},
		{3, 50, 3, 50},
		{0, 0, 1, 20},
		{-4, -1, 1, 20},
		{2_000_000, 500, 1_000_000, 200},
	} {
		if p, s := PageBounds(c.page, c.size); p != c.wantPage || s != c.wantSize {
			t.Errorf("PageBounds(%d, %d) = %d, %d; want %d, %d", c.page, c.size, p, s, c.wantPage, c.wantSize)
		}
	}
}

// Every 429 that says how long to wait sends it as Retry-After too.
func TestFailRetryAfter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, c := range []struct {
		err  error
		want string
	}{
		{core.RateLimitedFor("slow down", 1500*time.Millisecond), "2"},
		{core.ErrRateLimited, ""},
		{core.ErrConflict.WithDetails(map[string]any{core.RetryAfterSeconds: int64(5)}), ""},
	} {
		w := httptest.NewRecorder()
		c2, _ := gin.CreateTestContext(w)
		c2.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		Fail(c2, c.err)
		if got := w.Header().Get("Retry-After"); got != c.want {
			t.Errorf("%v: Retry-After = %q, want %q", c.err, got, c.want)
		}
	}
}

// BindJSON and BindStrictJSON read at most MaxJSONBody of a body: a larger
// one is 413 payload_too_large before it is decoded, one at the limit binds.
func TestBindJSONBodyLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// {"s":"xxx..."} of exactly n bytes.
	body := func(n int) string { return `{"s":"` + strings.Repeat("x", n-8) + `"}` }
	for _, bind := range []struct {
		name string
		fn   func(*gin.Context, any) bool
	}{{"BindJSON", BindJSON}, {"BindStrictJSON", BindStrictJSON}} {
		for _, c := range []struct {
			size   int
			status int
		}{{MaxJSONBody, http.StatusOK}, {MaxJSONBody + 1, http.StatusRequestEntityTooLarge}, {8 * MaxJSONBody, http.StatusRequestEntityTooLarge}} {
			w := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(w)
			ctx.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body(c.size)))
			ctx.Request.Header.Set("Content-Type", "application/json")
			var v struct {
				S string `json:"s"`
			}
			ok := bind.fn(ctx, &v)
			if ok != (c.status == http.StatusOK) {
				t.Fatalf("%s %d bytes: bound = %v", bind.name, c.size, ok)
			}
			if ok {
				if len(v.S) != c.size-8 {
					t.Fatalf("%s %d bytes: decoded %d", bind.name, c.size, len(v.S))
				}
				continue
			}
			var out struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if w.Code != c.status || out.Error.Code != "payload_too_large" {
				t.Fatalf("%s %d bytes: %d %s", bind.name, c.size, w.Code, w.Body.String())
			}
		}
	}
	// A malformed body is still invalid_argument.
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{"))
	ctx.Request.Header.Set("Content-Type", "application/json")
	if BindJSON(ctx, &struct{}{}) || w.Code != http.StatusBadRequest {
		t.Fatalf("malformed: %d %s", w.Code, w.Body.String())
	}
}
