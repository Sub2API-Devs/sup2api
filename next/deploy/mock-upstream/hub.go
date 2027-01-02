package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// The hub of the remotehub test plugin (next/e2e/testplugins/remotehub): a
// service that holds the accounts and is called with a key per account. Its
// Responses are the mock's own, except as isHubRequest's users say; its
// WebSocket mode is hubws.go.

// hubClientHeader marks a request of the remotehub plugin.
const hubClientHeader = "x-hub-client-protocol"

func isHubRequest(r *http.Request) bool { return r.Header.Get(hubClientHeader) != "" }

func (s *server) hubRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /hub/login/start", s.hubLoginStart)
	mux.HandleFunc("POST /hub/login/poll", s.hubLoginPoll)
	mux.HandleFunc("GET /hub/account/usage", s.hubAccount(func() map[string]any {
		return map[string]any{"windows": []any{
			map[string]any{"key": "5h", "used_percent": 12.5, "reset_at": time.Now().Add(3 * time.Hour).Unix()},
			map[string]any{"key": "7d", "used_percent": 3.0, "reset_at": time.Now().Add(72 * time.Hour).Unix()},
		}}
	}))
	mux.HandleFunc("GET /hub/account/credits", s.hubAccount(func() map[string]any { return map[string]any{"available": 1} }))
	mux.HandleFunc("POST /hub/account/credits/use", s.hubAccount(func() map[string]any { return map[string]any{"ok": true} }))
}

// answer sets the status of the recorded request id and writes v.
func (s *server) answer(w http.ResponseWriter, id int64, status int, v any) {
	s.setStatus(id, status)
	writeJSON(w, status, v)
}

func (s *server) hubLoginStart(w http.ResponseWriter, r *http.Request) {
	id := s.record(r, readBody(r), "", false, "")
	s.answer(w, id, http.StatusOK, map[string]any{"session_id": fmt.Sprintf("login-%d", id)})
}

// hubLoginPoll finishes a login at its second poll. The account's key names
// the session, so a test can tell which login made an account.
func (s *server) hubLoginPoll(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)
	id := s.record(r, body, "", false, "")
	var in struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(body, &in) != nil || in.SessionID == "" {
		s.answer(w, id, http.StatusBadRequest, map[string]any{"error": map[string]any{"code": "invalid_request", "message": "missing session_id"}})
		return
	}
	s.mu.Lock()
	polled := s.loginPolled[in.SessionID]
	s.loginPolled[in.SessionID] = true
	s.mu.Unlock()
	if !polled {
		s.answer(w, id, http.StatusOK, map[string]any{"status": "pending"})
		return
	}
	s.answer(w, id, http.StatusOK, map[string]any{"status": "done", "account_key": "hk-" + in.SessionID})
}

// hubAccount answers body unless a rule of the account's key says otherwise.
func (s *server) hubAccount(body func() map[string]any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := s.record(r, readBody(r), "", false, "")
		if b := s.resolve(r, nil); b.status >= 400 {
			s.setStatus(id, b.status)
			writeOpenAIMockError(w, b.status)
			return
		}
		s.answer(w, id, http.StatusOK, body())
	}
}

// hubReject is why the hub refuses a Responses request over HTTP, "" when it
// does not: it only streams.
func hubReject(r *http.Request, req *openaiRequest) string {
	if isHubRequest(r) && !req.Stream {
		return "stream must be set to true"
	}
	return ""
}

// hubAnswerHeaders sets the x-codex-turn-state a hub's Responses answer
// carries, naming the recorded request id, so a test can tell which answer a
// later request replays.
func hubAnswerHeaders(w http.ResponseWriter, r *http.Request, id int64) {
	if isHubRequest(r) && strings.HasPrefix(r.URL.Path, "/v1/responses") {
		w.Header().Set("x-codex-turn-state", fmt.Sprintf("ts_mock_http_%d", id))
	}
}
