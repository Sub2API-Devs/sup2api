package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

const hubAdminKey = "hub-admin-secret"

// hubCall is a request the stub hub got, hubSession a WebSocket session.
type hubCall struct {
	path    string
	headers http.Header
	body    []byte
}

func (c hubCall) key() string { return strings.TrimPrefix(c.headers.Get("Authorization"), "Bearer ") }

type hubSession struct {
	headers http.Header
	frames  [][]byte
}

// stubHub is the service the remotehub plugin's accounts live on (the
// interface is in the plugin's main.go). Every answer names the account key
// it was asked with.
type stubHub struct {
	url string

	mu        sync.Mutex
	keys      map[string]bool // the accounts' keys
	polls     map[string]int  // of each login
	exhausted map[string]bool
	usage     [2]float64 // of the 5h and 7d windows
	admin     []hubCall
	responses []hubCall
	images    []hubCall
	credits   int
	sessions  []*hubSession
	// refuse may answer a Responses request itself.
	refuse func(w http.ResponseWriter, c hubCall) bool
}

func newStubHub(t *testing.T, keys ...string) *stubHub {
	t.Helper()
	h := &stubHub{keys: map[string]bool{}, polls: map[string]int{}, exhausted: map[string]bool{}, usage: [2]float64{18, 42}, credits: 1}
	for _, k := range keys {
		h.keys[k] = true
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	h.url = srv.URL
	return h
}

func (h *stubHub) exhaust(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.exhausted[key] = true
}

// responseCalls are the Responses requests after the first n.
func (h *stubHub) responseCalls(n int) []hubCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]hubCall(nil), h.responses[n:]...)
}

func hubJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func hubError(w http.ResponseWriter, status int, code string) {
	hubJSON(w, status, map[string]any{"error": map[string]any{"code": code, "message": "stub hub: " + code}})
}

func (h *stubHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body []byte
	if r.Header.Get("Upgrade") == "" {
		body, _ = io.ReadAll(r.Body)
	}
	c := hubCall{path: r.URL.Path, headers: r.Header.Clone(), body: body}
	h.mu.Lock()
	known := h.keys[c.key()]
	h.mu.Unlock()
	if login := strings.HasPrefix(c.path, "/hub/login/"); login && c.key() != hubAdminKey || !login && !known {
		hubError(w, http.StatusUnauthorized, "invalid_api_key")
		return
	}
	switch r.Method + " " + c.path {
	case "POST /hub/login/start":
		h.mu.Lock()
		h.admin = append(h.admin, c)
		id := fmt.Sprintf("login-%d", len(h.admin))
		h.mu.Unlock()
		hubJSON(w, http.StatusOK, map[string]any{"session_id": id})
	case "POST /hub/login/poll":
		id := gjson.GetBytes(body, "session_id").String()
		h.mu.Lock()
		h.polls[id]++
		done := h.polls[id] > 1
		if done {
			h.keys["hk-"+id] = true
		}
		h.mu.Unlock()
		if !done {
			hubJSON(w, http.StatusOK, map[string]any{"status": "pending"})
			return
		}
		hubJSON(w, http.StatusOK, map[string]any{"status": "done", "account_key": "hk-" + id})
	case "GET /hub/account/usage":
		h.mu.Lock()
		use := h.usage
		h.mu.Unlock()
		at := time.Now().Add(time.Hour).Unix()
		hubJSON(w, http.StatusOK, map[string]any{"windows": []any{
			map[string]any{"key": "5h", "used_percent": use[0], "reset_at": at}, map[string]any{"key": "7d", "used_percent": use[1], "reset_at": at}}})
	case "GET /hub/account/credits":
		h.mu.Lock()
		defer h.mu.Unlock()
		hubJSON(w, http.StatusOK, map[string]any{"available": h.credits})
	case "POST /hub/account/credits/use":
		h.mu.Lock()
		h.credits--
		delete(h.exhausted, c.key())
		h.mu.Unlock()
		hubJSON(w, http.StatusOK, map[string]any{})
	case "POST /v1/responses":
		h.answerResponses(w, c)
	case "GET /v1/responses":
		h.answerWebSocket(w, r, c)
	case "POST /v1/images/generations", "POST /v1/images/edits":
		h.answerImages(w, c)
	default:
		hubError(w, http.StatusNotFound, "not_found")
	}
}

func (h *stubHub) answerResponses(w http.ResponseWriter, c hubCall) {
	h.mu.Lock()
	h.responses = append(h.responses, c)
	n, exhausted, refuse := len(h.responses), h.exhausted[c.key()], h.refuse
	h.mu.Unlock()
	if refuse != nil && refuse(w, c) {
		return
	}
	window := func(percent string, d time.Duration) {
		w.Header().Set("X-Hub-Primary-Used-Percent", percent)
		w.Header().Set("X-Hub-Primary-Window-Minutes", "300")
		w.Header().Set("X-Hub-Primary-Reset-At", fmt.Sprint(time.Now().Add(d).Unix()))
	}
	if exhausted {
		window("100", 30*time.Minute)
		hubError(w, http.StatusTooManyRequests, "account_quota_exhausted")
		return
	}
	window("37.5", 2*time.Hour)
	w.Header().Set("X-Codex-Turn-State", fmt.Sprintf("ts-%s-%04d", c.key(), n))
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range responseEvents(fmt.Sprintf("resp_%d", n), gjson.GetBytes(c.body, "model").String(), fmt.Sprintf("hub-ok-%s-%d", c.key(), n)) {
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", gjson.Get(e, "type").String(), e)
	}
}

// responseEvents are the events of a Responses answer with text.
func responseEvents(id, model, text string) []string {
	return []string{
		fmt.Sprintf(`{"type":"response.created","response":{"id":%q,"object":"response","status":"in_progress","model":%q}}`, id, model),
		fmt.Sprintf(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":%q}`, text),
		fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"object":"response","status":"completed","model":%q,"output":[{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":%q,"annotations":[]}]}],"usage":{"input_tokens":12,"input_tokens_details":{"cached_tokens":0},"output_tokens":6,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":18}}}`, id, model, text),
	}
}

func (h *stubHub) answerWebSocket(w http.ResponseWriter, r *http.Request, c hubCall) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	s := &hubSession{headers: c.headers}
	h.mu.Lock()
	h.sessions = append(h.sessions, s)
	n := len(h.sessions)
	h.mu.Unlock()
	for turn := 1; ; turn++ {
		_, frame, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		h.mu.Lock()
		s.frames = append(s.frames, frame)
		h.mu.Unlock()
		at := time.Now().Add(2 * time.Hour).Unix()
		events := append([]string{fmt.Sprintf(`{"type":"hub.rate_limits","primary":{"used_percent":44,"window_minutes":300,"reset_at":%d},"secondary":{"used_percent":21,"window_minutes":10080,"reset_at":%d}}`, at, at+86400)},
			responseEvents(fmt.Sprintf("resp_ws_%d_%d", n, turn), gjson.GetBytes(frame, "model").String(), fmt.Sprintf("ws-ok-%s-%d-%d", c.key(), n, turn))...)
		for _, e := range events {
			if conn.Write(r.Context(), websocket.MessageText, []byte(e)) != nil {
				return
			}
		}
	}
}

// hubImage is the base64 image of every image answer.
const hubImage = "d2lyZS1pbWFnZQ=="

func (h *stubHub) answerImages(w http.ResponseWriter, c hubCall) {
	h.mu.Lock()
	h.images = append(h.images, c)
	h.mu.Unlock()
	const usage = `"usage":{"input_tokens":20,"input_tokens_details":{"image_tokens":10,"text_tokens":10},"output_tokens":100,"total_tokens":120}`
	if gjson.GetBytes(c.body, "stream").Bool() {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "event: image_edit.completed\ndata: {\"type\":\"image_edit.completed\",\"b64_json\":%q,%s}\n\n", hubImage, usage)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"created":1740000000,"data":[{"b64_json":%q}],%s}`, hubImage, usage)
}
