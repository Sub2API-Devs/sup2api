package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// TestAnthropicSpeedToOpenAIServiceTier verifies end-to-end through the gateway
// pipeline that an Anthropic /v1/messages request with "speed": "fast" reaches
// OpenAI Responses and Chat upstreams with "service_tier": "priority" (while
// price inputs still capture the client's original body), that the beta header
// alone or "speed": "standard" sets no service_tier, and that native Anthropic
// routes forward the original request body without IR conversion.
func TestAnthropicSpeedToOpenAIServiceTier(t *testing.T) {
	var (
		mu      sync.Mutex
		gotPath string
		gotBody []byte
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotPath = r.URL.Path
		gotBody = raw
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","created_at":1700000000,"model":"` + testModel + `","status":"completed",` +
				`"output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}],` +
				`"usage":{"input_tokens":11,"output_tokens":3,"total_tokens":14}}`))
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"id":"chatcmpl_1","object":"chat.completion","created":1700000000,"model":"` + testModel + `",` +
				`"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` +
				`"usage":{"prompt_tokens":11,"completion_tokens":3,"total_tokens":14}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	for _, target := range []struct {
		name     string
		endpoint string
		wantPath string
	}{
		{"responses", "responses", "/v1/responses"},
		{"chat", "chat_completions", "/v1/chat/completions"},
	} {
		t.Run(target.name, func(t *testing.T) {
			e := newEnv(t, func(e *env) { e.conv = convert.Default() })
			disableNative(e)
			e.pricer.params = []string{"speed", "service_tier"}
			plat := &fakePlatform{route: func(*pluginv1.ExecuteRequest) string { return srv.URL + target.wantPath }}
			e.addAccountType("oai", "acct", plat, manifest.AccountPlatform{
				Platform:  manifest.PlatformOpenAI,
				Answer:    manifest.AnswerPassthrough,
				Endpoints: []string{target.endpoint},
			})
			e.accounts.addTyped(testGroup, 10, 100, "oai-10", "oai", "acct")
			e.accounts.groups[testGroup] = []int64{10}
			e.accounts.serveOn(10, "anthropic.messages")

			// 1. speed: "fast" maps to upstream service_tier: "priority";
			// PriceParams reads the client's original body.
			r := e.do("/v1/messages", body(testModel, false, "speed", "fast"),
				map[string]string{"anthropic-beta": "fast-mode-2026-02-01"})
			if r.status != http.StatusOK {
				t.Fatalf("status %d %s", r.status, r.body)
			}
			mu.Lock()
			path, up := gotPath, append([]byte(nil), gotBody...)
			mu.Unlock()
			if path != target.wantPath {
				t.Fatalf("upstream path = %q, want %q", path, target.wantPath)
			}
			if got := gjson.GetBytes(up, "service_tier").String(); got != "priority" {
				t.Fatalf("upstream service_tier = %q, want priority: %s", got, up)
			}
			if gjson.GetBytes(up, "speed").Exists() {
				t.Fatalf("upstream body still contains speed: %s", up)
			}
			rec := e.record()
			if rec.PriceParams["speed"] != `"fast"` {
				t.Fatalf("PriceParams[speed] = %q, want \"fast\"", rec.PriceParams["speed"])
			}
			if _, has := rec.PriceParams["service_tier"]; has {
				t.Fatalf("PriceParams[service_tier] = %q, want absent on client request without service_tier", rec.PriceParams["service_tier"])
			}

			// 2. speed: "fast" overrides client service_tier: "auto".
			r = e.do("/v1/messages", body(testModel, false, "service_tier", "auto", "speed", "fast"), nil)
			if r.status != http.StatusOK {
				t.Fatalf("status %d %s", r.status, r.body)
			}
			mu.Lock()
			up = append([]byte(nil), gotBody...)
			mu.Unlock()
			if got := gjson.GetBytes(up, "service_tier").String(); got != "priority" {
				t.Fatalf("upstream service_tier with auto+fast = %q, want priority: %s", got, up)
			}
			rec = e.record()
			if rec.PriceParams["speed"] != `"fast"` || rec.PriceParams["service_tier"] != `"auto"` {
				t.Fatalf("PriceParams = %v, want client speed=fast and service_tier=auto", rec.PriceParams)
			}

			// 3. anthropic-beta header alone or speed: "standard" sets no service_tier.
			for _, b := range []map[string]any{
				body(testModel, false),
				body(testModel, false, "speed", "standard"),
			} {
				r = e.do("/v1/messages", b, map[string]string{"anthropic-beta": "fast-mode-2026-02-01"})
				if r.status != http.StatusOK {
					t.Fatalf("status %d %s", r.status, r.body)
				}
				mu.Lock()
				up = append([]byte(nil), gotBody...)
				mu.Unlock()
				if gjson.GetBytes(up, "service_tier").Exists() || gjson.GetBytes(up, "speed").Exists() {
					t.Fatalf("unexpected service_tier or speed upstream: %s", up)
				}
				_ = e.record()
			}
		})
	}

	// Native Anthropic passthrough bypasses IR conversion: speed: "fast" goes
	// upstream untouched without adding service_tier: "priority".
	e := newEnv(t, func(e *env) { e.conv = convert.Default() })
	r := e.do("/v1/messages", body(testModel, false, "speed", "fast"),
		map[string]string{"anthropic-beta": "fast-mode-2026-02-01"})
	if r.status != http.StatusOK {
		t.Fatalf("native status %d %s", r.status, r.body)
	}
	nativeBody := e.up.last().body
	if got := gjson.GetBytes(nativeBody, "speed").String(); got != "fast" {
		t.Fatalf("native speed = %q, want fast: %s", got, nativeBody)
	}
	if gjson.GetBytes(nativeBody, "service_tier").Exists() {
		t.Fatalf("native body gained service_tier: %s", nativeBody)
	}
}
