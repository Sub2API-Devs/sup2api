package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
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
	s.codexHubRoutes(mux)
}

// codexHubRoutes serves the codex-hub management and account APIs used by the
// thin codex 0.9.0 adapter plugin.
func (s *server) codexHubRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/oauth/device/start", s.hubDeviceStart)
	mux.HandleFunc("POST /api/v1/oauth/device/poll", s.hubDevicePoll)
	mux.HandleFunc("POST /api/v1/oauth/codex/start", s.hubCodexStart)
	mux.HandleFunc("POST /api/v1/oauth/codex/exchange", s.hubCodexExchange)
	mux.HandleFunc("GET /api/v1/account/info", s.hubAccountInfo)
	mux.HandleFunc("GET /api/v1/account/usage", s.hubAccountUsage)
	mux.HandleFunc("GET /api/v1/account/reset-credits", s.hubResetCredits)
	mux.HandleFunc("POST /api/v1/account/reset-credits/consume", s.hubResetConsume)
	mux.HandleFunc("POST /api/v1/accounts/summaries", s.hubAccountsSummaries)
}

func (s *server) hubDeviceStart(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)
	id := s.record(r, body, "", false, "")
	if b := s.resolve(r, nil); b.status >= 400 {
		s.authAnswer(w, id, b.status, map[string]any{"error": map[string]any{"code": "hub_rejected", "message": "mock hub error"}})
		return
	}
	s.authAnswer(w, id, http.StatusOK, map[string]any{
		"data": map[string]any{
			"session_id":       fmt.Sprintf("cxh-dev-%d", id),
			"verification_url": "https://auth.openai.com/codex/device",
			"user_code":        fmt.Sprintf("MOCK-%d", id),
			"interval":         1,
			"expires_in":       900,
		},
	})
}

func (s *server) hubDevicePoll(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)
	id := s.record(r, body, "", false, "")
	var in struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(body, &in) != nil || strings.TrimSpace(in.SessionID) == "" {
		s.authAnswer(w, id, http.StatusBadRequest, map[string]any{"error": map[string]any{"code": "invalid_argument", "message": "missing session_id"}})
		return
	}
	s.mu.Lock()
	approved := s.devicePolled[in.SessionID]
	s.devicePolled[in.SessionID] = true
	s.mu.Unlock()
	if !approved {
		s.authAnswer(w, id, http.StatusOK, map[string]any{"data": map[string]any{"status": "pending", "interval": 1}})
		return
	}
	s.authAnswer(w, id, http.StatusOK, map[string]any{
		"data": map[string]any{
			"status":          "done",
			"account_api_key": "cxh_ak_" + in.SessionID,
			"account": map[string]any{
				"id":                 id,
				"email":              "codex@e2e.test",
				"plan_type":          "plus",
				"chatgpt_account_id": "acct-e2e",
			},
		},
	})
}

func (s *server) hubCodexStart(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)
	id := s.record(r, body, "", false, "")
	if b := s.resolve(r, nil); b.status >= 400 {
		s.authAnswer(w, id, b.status, map[string]any{"error": map[string]any{"code": "hub_rejected", "message": "mock hub error"}})
		return
	}
	s.authAnswer(w, id, http.StatusOK, map[string]any{
		"data": map[string]any{
			"session_id":    fmt.Sprintf("cxh-oauth-%d", id),
			"authorize_url": fmt.Sprintf("https://auth.openai.com/oauth/authorize?state=st-%d", id),
			"expires_in":    1800,
		},
	})
}

func (s *server) hubCodexExchange(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)
	id := s.record(r, body, "", false, "")
	var in struct {
		SessionID   string `json:"session_id"`
		CallbackURL string `json:"callback_url"`
	}
	if json.Unmarshal(body, &in) != nil || strings.TrimSpace(in.SessionID) == "" || strings.TrimSpace(in.CallbackURL) == "" {
		s.authAnswer(w, id, http.StatusBadRequest, map[string]any{"error": map[string]any{"code": "invalid_argument", "message": "missing session_id or callback_url"}})
		return
	}
	u, err := url.Parse(in.CallbackURL)
	code := ""
	if err == nil {
		code = strings.TrimSpace(u.Query().Get("code"))
	}
	if code == "" {
		s.authAnswer(w, id, http.StatusBadRequest, map[string]any{"error": map[string]any{"code": "invalid_callback", "message": "missing code"}})
		return
	}
	s.authAnswer(w, id, http.StatusOK, map[string]any{
		"data": map[string]any{
			"account_api_key": "cxh_ak_" + code,
			"account": map[string]any{
				"id":                 id,
				"email":              "codex@e2e.test",
				"plan_type":          "plus",
				"chatgpt_account_id": "acct-e2e",
			},
		},
	})
}

func (s *server) hubAccountInfo(w http.ResponseWriter, r *http.Request) {
	id := s.record(r, nil, "", false, "")
	if b := s.resolve(r, nil); b.status >= 400 {
		s.setStatus(id, b.status)
		writeOpenAIMockError(w, b.status)
		return
	}
	s.authAnswer(w, id, http.StatusOK, map[string]any{
		"data": map[string]any{
			"account_id":               id,
			"email":                    "codex@e2e.test",
			"plan_type":                "plus",
			"chatgpt_account_id":       "acct-e2e",
			"subscription_verified_at": time.Now().UTC().Format(time.RFC3339),
			"status":                   "active",
			"reset_credits_available":  0,
			"credits": map[string]any{
				"has_credits": false,
				"unlimited":   false,
				"balance":     "",
			},
		},
	})
}

func (s *server) hubAccountUsage(w http.ResponseWriter, r *http.Request) {
	id := s.record(r, nil, "", false, "")
	if b := s.resolve(r, nil); b.status >= 400 {
		s.setStatus(id, b.status)
		writeOpenAIMockError(w, b.status)
		return
	}
	s.authAnswer(w, id, http.StatusOK, map[string]any{
		"plan_type": "plus",
		"rate_limit": map[string]any{
			"allowed":       true,
			"limit_reached": false,
			"primary_window": map[string]any{
				"used_percent":         12.5,
				"limit_window_seconds": 18000,
				"reset_after_seconds":  10800,
			},
			"secondary_window": map[string]any{
				"used_percent":         3.0,
				"limit_window_seconds": 604800,
				"reset_after_seconds":  259200,
			},
		},
		"rate_limit_reset_credits": map[string]any{"available_count": 0},
	})
}

func (s *server) hubResetCredits(w http.ResponseWriter, r *http.Request) {
	id := s.record(r, nil, "", false, "")
	if b := s.resolve(r, nil); b.status >= 400 {
		s.setStatus(id, b.status)
		writeOpenAIMockError(w, b.status)
		return
	}
	s.authAnswer(w, id, http.StatusOK, map[string]any{"data": map[string]any{"available_count": 0, "credits": []any{}}})
}

func (s *server) hubResetConsume(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)
	id := s.record(r, body, "", false, "")
	if b := s.resolve(r, nil); b.status >= 400 {
		s.setStatus(id, b.status)
		writeOpenAIMockError(w, b.status)
		return
	}
	s.authAnswer(w, id, http.StatusOK, map[string]any{"data": map[string]any{"outcome": "reset", "windows_reset": 1, "reset_credits_available": 0}})
}

func (s *server) hubAccountsSummaries(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)
	id := s.record(r, body, "", false, "")
	var in struct {
		KeyHashes []string `json:"key_hashes"`
	}
	_ = json.Unmarshal(body, &in)
	byKey := make(map[string]any, len(in.KeyHashes))
	now := time.Now().Unix()
	for _, h := range in.KeyHashes {
		if strings.TrimSpace(h) != "" {
			byKey[h] = map[string]any{"plan": "plus", "verified_at": now}
		}
	}
	s.authAnswer(w, id, http.StatusOK, map[string]any{"data": map[string]any{"by_key": byKey}})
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
