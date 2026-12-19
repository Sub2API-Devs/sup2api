package main

import (
	"fmt"
	"net/http"
	"strings"
)

// codexResetCreditsPath lists a ChatGPT account's reset credits on the
// Codex backend: the codex plugin's reset routes read the account with
// HostService.GetAccount and have the core send this request through the
// account's proxy (CONTRACTS §124, AC43). It is recorded and answered with
// no credits.
const codexResetCreditsPath = "/backend-api/wham/rate-limit-reset-credits"

func (s *server) codexRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+codexResetCreditsPath, func(w http.ResponseWriter, r *http.Request) {
		id := s.record(r, nil, "", false, "")
		s.setStatus(id, http.StatusOK)
		writeJSON(w, http.StatusOK, map[string]any{"credits": []any{}, "available_count": 0})
	})
	mux.HandleFunc("POST /backend-api/wham/statsig/bootstrap", func(w http.ResponseWriter, r *http.Request) {
		id := s.record(r, readBody(r), "", false, "")
		s.setStatus(id, http.StatusOK)
		writeJSON(w, http.StatusOK, map[string]any{
			"statsigPayload": `{"feature_gates":{},"dynamic_configs":{},"layer_configs":{},"has_updates":true}`,
		})
	})
	mux.HandleFunc("GET /backend-api/wham/settings/user", func(w http.ResponseWriter, r *http.Request) {
		id := s.record(r, nil, "", false, "")
		s.setStatus(id, http.StatusOK)
		writeJSON(w, http.StatusOK, map[string]any{"commit_attribution_enabled": true})
	})
	mux.HandleFunc("GET /backend-api/wham/config/bundle", func(w http.ResponseWriter, r *http.Request) {
		id := s.record(r, nil, "", false, "")
		s.setStatus(id, http.StatusOK)
		writeJSON(w, http.StatusOK, map[string]any{})
	})
	mux.HandleFunc("GET /backend-api/codex/models", func(w http.ResponseWriter, r *http.Request) {
		id := s.record(r, nil, "", false, "")
		s.setStatus(id, http.StatusOK)
		w.Header().Set("ETag", `"mock-codex-models-v1"`)
		writeJSON(w, http.StatusOK, map[string]any{"models": []any{}})
	})
	mux.HandleFunc("POST /backend-api/codex/analytics-events/events", func(w http.ResponseWriter, r *http.Request) {
		id := s.record(r, readBody(r), "", false, "")
		s.setStatus(id, http.StatusOK)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /otlp/v1/metrics", func(w http.ResponseWriter, r *http.Request) {
		id := s.record(r, readBody(r), "", false, "")
		s.setStatus(id, http.StatusOK)
		writeJSON(w, http.StatusOK, map[string]any{"partialSuccess": map[string]any{}})
	})
	mux.HandleFunc("POST /v1/rgstr", func(w http.ResponseWriter, r *http.Request) {
		id := s.record(r, readBody(r), "", false, "")
		s.setStatus(id, http.StatusOK)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"success":true}`))
	})
	mux.HandleFunc("POST /v1/initialize", func(w http.ResponseWriter, r *http.Request) {
		id := s.record(r, readBody(r), "", false, "")
		s.setStatus(id, http.StatusOK)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"feature_gates":{},"dynamic_configs":{},"layer_configs":{},"has_updates":false}`))
	})
}

// codexHTTPAnswerHeaders sets what the Codex backend answers a Responses
// request over HTTP with besides the stream (path under /backend-api/):
// Cloudflare's __cf_bm and the load balancer's __oailb cookies, and the
// turn's x-codex-turn-state, each naming the recorded request id, so a test
// can tell which answer a later request replays (sub2api-codex-cli shares
// them across nodes per account).
func codexHTTPAnswerHeaders(w http.ResponseWriter, r *http.Request, id int64) {
	if !strings.HasPrefix(r.URL.Path, "/backend-api/") {
		return
	}
	w.Header().Add("Set-Cookie", fmt.Sprintf("__cf_bm=mock_bm_%d; Path=/; Domain=.chatgpt.com; Secure; HttpOnly", id))
	w.Header().Add("Set-Cookie", fmt.Sprintf("__oailb=mock_lb_%d; Path=/; Domain=.chatgpt.com; Secure", id))
	w.Header().Set("x-codex-turn-state", fmt.Sprintf("ts_mock_http_%d", id))
}
