package webui

import (
	"embed"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"
)

//go:embed testdata/console
var testConsole embed.FS

func TestRegisterSPA(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/v1/ping", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"data": "pong"})
	})
	RegisterEmbeddedSPA(r, testConsole, "testdata/console")

	t.Run("root serves index.html 200", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET / status = %d, want 200", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
			t.Fatalf("GET / Content-Type = %q, want text/html", ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("GET / Cache-Control = %q, want no-store", cc)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self';") || !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Fatalf("GET / Content-Security-Policy = %q", csp)
		}
		lowerBody := strings.ToLower(rec.Body.String())
		if !strings.Contains(lowerBody, "<!doctype html") && !strings.Contains(lowerBody, "<html") {
			t.Fatalf("GET / body missing HTML document root: %q", rec.Body.String())
		}
	})

	t.Run("SPA history routes fall back to index.html 200", func(t *testing.T) {
		for _, spaPath := range []string{"/accounts", "/api-keys", "/settings", "/login"} {
			req := httptest.NewRequest(http.MethodGet, spaPath, nil)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want 200", spaPath, rec.Code)
			}
			if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
				t.Fatalf("GET %s Content-Type = %q, want text/html", spaPath, ct)
			}
		}
	})

	t.Run("api, v1, and healthz paths are never hijacked by SPA fallback", func(t *testing.T) {
		for _, apiPath := range []string{"/api/v1/unknown", "/api/unknown", "/v1/responses", "/v1/unknown", "/healthz"} {
			req := httptest.NewRequest(http.MethodGet, apiPath, nil)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("GET %s status = %d, want 404", apiPath, rec.Code)
			}
			if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
				t.Fatalf("GET %s Content-Type = %q, want application/json", apiPath, ct)
			}
		}

		// Registered API routes continue to work normally.
		pingReq := httptest.NewRequest(http.MethodGet, "/api/v1/ping", nil)
		pingRec := httptest.NewRecorder()
		r.ServeHTTP(pingRec, pingReq)
		if pingRec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/ping status = %d, want 200", pingRec.Code)
		}
	})

	t.Run("missing static asset returns 404 instead of index.html", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/assets/does-not-exist.js", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET /assets/does-not-exist.js status = %d, want 404", rec.Code)
		}
	})
}

func TestRegisterSPAFromFS_StaticAssets(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	mockFS := fstest.MapFS{
		"index.html":           {Data: []byte(`<!doctype html><html><body><div id="app"></div></body></html>`)},
		"assets/app-12345.js":  {Data: []byte(`console.log("hub");`)},
		"assets/app-12345.css": {Data: []byte(`body{margin:0}`)},
		"favicon.svg":          {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)},
	}
	RegisterSPAFromFS(r, mockFS)

	t.Run("hashed assets serve 200 with immutable cache", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/assets/app-12345.js", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /assets/app-12345.js status = %d, want 200", rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Fatalf("GET /assets/app-12345.js Cache-Control = %q, want immutable", cc)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/javascript") {
			t.Fatalf("GET /assets/app-12345.js Content-Type = %q, want text/javascript", ct)
		}
		if rec.Body.Len() == 0 {
			t.Fatalf("GET /assets/app-12345.js returned empty body")
		}

		headReq := httptest.NewRequest(http.MethodHead, "/assets/app-12345.css", nil)
		headRec := httptest.NewRecorder()
		r.ServeHTTP(headRec, headReq)
		if headRec.Code != http.StatusOK {
			t.Fatalf("HEAD /assets/app-12345.css status = %d, want 200", headRec.Code)
		}
		if headRec.Body.Len() != 0 {
			t.Fatalf("HEAD /assets/app-12345.css expected empty body, got %d bytes", headRec.Body.Len())
		}
	})

	t.Run("root static asset serves 200 with no-cache", func(t *testing.T) {
		favReq := httptest.NewRequest(http.MethodGet, "/favicon.svg", nil)
		favRec := httptest.NewRecorder()
		r.ServeHTTP(favRec, favReq)
		if favRec.Code != http.StatusOK {
			t.Fatalf("GET /favicon.svg status = %d, want 200", favRec.Code)
		}
		if ct := favRec.Header().Get("Content-Type"); !strings.Contains(ct, "image/svg+xml") {
			t.Fatalf("GET /favicon.svg Content-Type = %q, want image/svg+xml", ct)
		}
		if cc := favRec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Fatalf("GET /favicon.svg Cache-Control = %q, want no-cache", cc)
		}
	})
}

func TestRegisterSPAPanicsWithoutIndexHTML(t *testing.T) {
	for name, register := range map[string]func(*gin.Engine){
		"fs":       func(r *gin.Engine) { RegisterSPAFromFS(r, fstest.MapFS{}) },
		"embedded": func(r *gin.Engine) { RegisterEmbeddedSPA(r, testConsole, "testdata") },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic without index.html", name)
				}
			}()
			register(gin.New())
		}()
	}
}
