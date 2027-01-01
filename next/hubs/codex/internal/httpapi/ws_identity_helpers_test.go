package httpapi_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/identity"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

type obj = map[string]any

// upstreamConn is one WebSocket as the upstream saw it.
type upstreamConn struct {
	header http.Header
	frames []gjson.Result
}

// wsIdentityEnv is a hub whose upstream records every connection separately and
// answers with response IDs that are never reused.
type wsIdentityEnv struct {
	*hubTestEnv
	t     *testing.T
	accID int64
	ak    string
	admin string

	mu     sync.Mutex
	conns  []*upstreamConn
	resps  int
	answer chan struct{} // when set, each answer waits for a receive
}

func newWSIdentityEnv(t *testing.T, settings obj) *wsIdentityEnv {
	t.Helper()
	e := &wsIdentityEnv{hubTestEnv: bootHubTestEnv(t), t: t}
	e.admin = loginTestAdmin(t, e.hubTestEnv)
	e.accID, e.ak = importTestAccount(t, e.hubTestEnv, e.admin, nil)
	all := obj{"native_websocket_enabled": true, "ws_max_connections": 8}
	maps.Copy(all, settings)
	if st, _, raw := e.doJSON(t, http.MethodPut, "/api/v1/settings", e.admin, nil, all); st != http.StatusOK {
		t.Fatalf("settings: %d %s", st, raw)
	}
	serve := http.HandlerFunc(e.serveUpstream)
	e.upstream.wsOverride.Store(&serve)
	return e
}

func (e *wsIdentityEnv) serveUpstream(w http.ResponseWriter, r *http.Request) {
	if e.upstream.checkBearer401(w, r) {
		return
	}
	uc := &upstreamConn{header: r.Header.Clone()}
	e.mu.Lock()
	e.conns = append(e.conns, uc)
	hold := e.answer
	e.mu.Unlock()
	w.Header().Set("X-Codex-Turn-State", "ts-upstream")
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(32 << 20)
	for {
		_, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		e.mu.Lock()
		uc.frames = append(uc.frames, gjson.ParseBytes(data))
		e.resps++
		done := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_%032x","status":"completed"}}`, e.resps)
		e.mu.Unlock()
		if hold != nil {
			<-hold
		}
		if conn.Write(r.Context(), websocket.MessageText, []byte(done)) != nil {
			return
		}
	}
}

// upstreamAt returns what the upstream saw on its i-th connection so far.
func (e *wsIdentityEnv) upstreamAt(i int) upstreamConn {
	e.t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if i >= len(e.conns) {
		e.t.Fatalf("the upstream has %d connections, want number %d", len(e.conns), i+1)
	}
	return upstreamConn{header: e.conns[i].header, frames: append([]gjson.Result(nil), e.conns[i].frames...)}
}

func (e *wsIdentityEnv) telemetryKV(key string) []byte {
	e.t.Helper()
	raw, _, err := e.eng.Host().KV().Get(context.Background(), "telemetry", key)
	if err != nil {
		e.t.Fatal(err)
	}
	return raw
}

// slotIDs lists the occupied session slots of the account's stored pool.
func (e *wsIdentityEnv) slotIDs() []string {
	e.t.Helper()
	pool := e.telemetryKV(fmt.Sprintf("cli:pool:%d", e.accID))
	if !gjson.GetBytes(pool, "s_slots").IsArray() {
		e.t.Fatalf("stored pool = %s", pool)
	}
	var ids []string
	for _, id := range gjson.GetBytes(pool, "s_slots.#.id").Array() {
		ids = append(ids, id.Str)
	}
	return ids
}

func (e *wsIdentityEnv) wantSlots(ids ...string) {
	e.t.Helper()
	got := e.slotIDs()
	left := map[string]int{}
	for _, id := range got {
		left[id]++
	}
	for _, id := range ids {
		left[id]--
	}
	for _, n := range left {
		if n != 0 {
			e.t.Fatalf("occupied session slots = %v, want %v", got, ids)
		}
	}
}

// httpTurn sends body over HTTP and returns what the upstream got.
func (e *wsIdentityEnv) httpTurn(h http.Header, body obj) recordedUpstreamReq {
	e.t.Helper()
	flat := map[string]string{}
	for k := range h {
		flat[k] = h.Get(k)
	}
	if st, _, raw := e.doJSON(e.t, http.MethodPost, "/v1/responses", e.ak, flat, body); st != http.StatusOK {
		e.t.Fatalf("HTTP turn = %d %s", st, raw)
	}
	got, _ := e.upstream.lastRequestForPath("/backend-api/codex/responses")
	return got
}

// wsPeer is a client connection: direct ones send their first frame after the
// upgrade, the others announce it in X-Codex-Hub-WS-Init as the codex plugin does.
type wsPeer struct {
	*tierWSClient
	env    *wsIdentityEnv
	direct bool
	opened bool
	header http.Header
	index  int
}

func (e *wsIdentityEnv) peer(direct bool, h http.Header) *wsPeer {
	return &wsPeer{env: e, direct: direct, header: h}
}

func (p *wsPeer) open(first obj) {
	e, t := p.env, p.env.t
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	h := p.header.Clone()
	if h == nil {
		h = http.Header{}
	}
	h.Set("Authorization", "Bearer "+e.ak)
	if !p.direct {
		h.Set("X-Codex-Hub-WS-Init", wsInitOf(t, first))
	}
	e.mu.Lock()
	p.index = len(e.conns)
	e.mu.Unlock()
	conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.httpSrv.URL, "http")+"/v1/responses", &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		t.Fatalf("dial: %v (%v)", err, resp)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	p.tierWSClient, p.opened = &tierWSClient{t: t, ctx: ctx, conn: conn}, true
}

func (p *wsPeer) start(body obj) {
	p.env.t.Helper()
	if !p.opened {
		p.open(body)
	}
	frame := maps.Clone(body)
	frame["type"] = "response.create"
	raw, err := json.Marshal(frame)
	if err != nil {
		p.env.t.Fatal(err)
	}
	p.send(string(raw))
}

// helperTurn runs one turn of a helper request, whose end leaves no record.
func (p *wsPeer) helperTurn(body obj) string {
	p.env.t.Helper()
	p.start(body)
	return gjson.GetBytes(p.until("response.completed"), "response.id").Str
}

// turn runs one turn to its end and returns its response ID.
func (p *wsPeer) turn(body obj) string {
	p.env.t.Helper()
	id := p.helperTurn(body)
	p.settle(id)
	return id
}

// settle reports the end of the last turn, as the Rust helper does for every
// frame, and waits until the hub recorded it.
func (p *wsPeer) settle(responseID string) {
	e := p.env
	e.t.Helper()
	frames := p.seen().frames
	cm := frames[len(frames)-1].Get("client_metadata")
	kind := gjson.Get(cm.Get("x-codex-turn-metadata").Str, "request_kind").Str
	line, err := json.Marshal(obj{
		"kind": "turn_done", "transport": "ws", "status": http.StatusOK, "completed_status": "completed",
		"account_id": e.accID, "proxy_fp": "direct", "response_id": responseID, "request_kind": kind,
		"thread_id": cm.Get("thread_id").Str, "turn_id": cm.Get("turn_id").Str,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.bridge.OnStdoutLine()(line)
	for range 500 {
		if e.telemetryKV(fmt.Sprintf("resp:%d:%s", e.accID, responseID)) != nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatalf("the hub did not record %s", line)
}

func (p *wsPeer) close() { _ = p.conn.Close(websocket.StatusNormalClosure, "") }

func (p *wsPeer) seen() upstreamConn { return p.env.upstreamAt(p.index) }

// session checks that every frame sent upstream carries the identity of its
// handshake and returns that session.
func (p *wsPeer) session(frames int) string {
	t := p.env.t
	t.Helper()
	uc := p.seen()
	sess := uc.header.Get("Session-Id")
	if sess == "" || len(uc.frames) != frames {
		t.Fatalf("upstream got session %q and %d frames, want %d", sess, len(uc.frames), frames)
	}
	for i, f := range uc.frames {
		cm := f.Get("client_metadata")
		if f.Get("prompt_cache_key").Str != sess || cm.Get("session_id").Str != sess || cm.Get("thread_id").Str != uc.header.Get("Thread-Id") {
			t.Fatalf("frame %d: prompt_cache_key %q, session %q, thread %q; handshake session %q, thread %q", i+1,
				f.Get("prompt_cache_key").Str, cm.Get("session_id").Str, cm.Get("thread_id").Str, sess, uc.header.Get("Thread-Id"))
		}
	}
	return sess
}

var systemReminder = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)

// wsInitOf announces body the way the codex plugin does: long identifiers cut,
// texts without their system reminders.
func wsInitOf(t *testing.T, body obj) string {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	seed := obj{"type": "response.create"}
	for _, k := range []string{"model", "prompt_cache_key", "previous_response_id", "conversation_id", "user", "generate", "client_metadata"} {
		if s, ok := body[k].(string); ok && len(s) > 256 {
			seed[k] = s[:256] // the plugin's limit
		} else if v, ok := body[k]; ok {
			seed[k] = v
		}
	}
	if v, ok := body["instructions"]; ok {
		seed["instructions_sample"] = v
	}
	var users []string
	input := gjson.GetBytes(raw, "input").Array()
	for _, item := range input {
		if item.Get("role").Str != "user" {
			continue
		}
		text := ""
		for _, part := range item.Get("content").Array() {
			text += part.Get("text").Str
		}
		if text = strings.TrimSpace(systemReminder.ReplaceAllString(text, "")); text != "" {
			users = append(users, text)
		}
	}
	seed["user_turn_texts"], seed["has_turn_input"] = users, len(input) > 0
	out, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(out)
}

// chat is the request of the n-th turn of a conversation opened with first; top
// adds top-level fields.
func chat(first string, n int, top obj) obj {
	item := func(role, kind, text string) obj {
		return obj{"type": "message", "role": role, "content": []obj{{"type": kind, "text": text}}}
	}
	input := []obj{item("user", "input_text", first)}
	for i := 2; i <= n; i++ {
		input = append(input, item("assistant", "output_text", fmt.Sprintf("Answer %d.", i-1)), item("user", "input_text", fmt.Sprintf("Step %d.", i)))
	}
	body := obj{"model": "gpt-6-sol", "input": input}
	maps.Copy(body, top)
	return body
}

// prewarm is the frame that warms up a connection ahead of its first turn.
func prewarm(top obj) obj {
	body := chat("", 1, top)
	body["generate"], body["input"] = false, []obj{}
	return body
}

// officialNames are the identifiers the official client sends for a root thread.
func officialNames(thread string, window int) (http.Header, obj) {
	win := fmt.Sprintf("%s:%d", thread, window)
	return http.Header{"Session-Id": {thread}, "Thread-Id": {thread}, "X-Codex-Window-Id": {win}}, obj{
		"prompt_cache_key": thread,
		"client_metadata":  obj{"session_id": thread, "thread_id": thread, "x-codex-window-id": win},
	}
}

// callerHeaders signs the claims of one caller of the gateway.
func (e *wsIdentityEnv) callerHeaders(userID, apiKeyID int64) http.Header {
	e.t.Helper()
	adminKey := fmt.Sprintf("cxh_adm_%048x", apiKeyID)
	if _, _, err := e.st.CreateAdminAPIKey(context.Background(), fmt.Sprintf("gateway-%d", apiKeyID), adminKey); err != nil {
		e.t.Fatal(err)
	}
	id := identity.CodexIdentity
	return http.Header{
		"X-Codex-Hub-User-Id":    {fmt.Sprint(userID)},
		"X-Codex-Hub-Api-Key-Id": {fmt.Sprint(apiKeyID)},
		http.CanonicalHeaderKey(id.HeaderGatewaySigV2()): {
			hubhttp.ComputeGatewaySigV2(id.GatewaySigV2Tag, adminKey, e.ak, false, userID, apiKeyID),
		},
	}
}

// waitFrames waits until the upstream holds n frames of p's connection.
func waitFrames(t *testing.T, p *wsPeer, n int) {
	t.Helper()
	for range 500 {
		p.env.mu.Lock()
		got := 0
		if p.index < len(p.env.conns) {
			got = len(p.env.conns[p.index].frames)
		}
		p.env.mu.Unlock()
		if got >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the upstream never got frame %d", n)
}
