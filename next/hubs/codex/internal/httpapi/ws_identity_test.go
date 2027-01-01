package httpapi_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

const (
	threadA = "01932c07-4a10-7c3e-9a11-2b3c4d5e6f70"
	threadB = "01932c07-5b20-7d4f-8b22-3c4d5e6f7081"
)

// wsModes runs a test for clients connected directly and through the codex plugin.
func wsModes(t *testing.T, run func(t *testing.T, direct bool)) {
	for name, direct := range map[string]bool{"direct": true, "plugin": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, direct)
		})
	}
}

// Every frame of a conversation carries the session of its handshake, in
// client_metadata and as prompt_cache_key, and the conversation takes one slot.
func TestWSConversationKeepsOneSessionAndSlot(t *testing.T) {
	officialHeader, officialTop := officialNames(threadA, 0)
	for name, tc := range map[string]struct {
		first   string
		header  http.Header
		top     obj
		prewarm bool
	}{
		"no identifiers":             {first: "Fix the build."},
		"text cache key":             {first: "Fix the build.", top: obj{"prompt_cache_key": "conv-123"}},
		"long cache key":             {first: "Fix the build.", top: obj{"prompt_cache_key": strings.Repeat("conv-123/", 40)}},
		"UUIDv7 cache key":           {first: "Fix the build.", top: obj{"prompt_cache_key": threadA}},
		"conversation ID":            {first: "Fix the build.", top: obj{"conversation_id": "conv-123"}},
		"end user":                   {first: "<system-reminder>x</system-reminder>Fix the build.", top: obj{"user": "u-1"}},
		"Session-Id header":          {first: "Fix the build.", header: http.Header{"Session-Id": {threadA}}},
		"Session-Id and cache key":   {first: "Fix the build.", header: http.Header{"Session-Id": {"s-1"}}, top: obj{"prompt_cache_key": "conv-123"}},
		"official client":            {first: "Fix the build.", header: officialHeader, top: officialTop},
		"system reminder":            {first: "<system-reminder>hook check</system-reminder>Fix the build."},
		"reminder and cache key":     {first: "<system-reminder>hook check</system-reminder>Fix the build.", top: obj{"prompt_cache_key": "conv-123"}},
		"prewarm, no identifiers":    {first: "Fix the build.", prewarm: true},
		"prewarm, text cache key":    {first: "Fix the build.", top: obj{"prompt_cache_key": "conv-123"}, prewarm: true},
		"prewarm of official client": {first: "Fix the build.", header: officialHeader, top: officialTop, prewarm: true},
	} {
		t.Run(name, func(t *testing.T) {
			wsModes(t, func(t *testing.T, direct bool) {
				e := newWSIdentityEnv(t, nil)
				connect := func(turns ...int) string {
					c, frames := e.peer(direct, tc.header), len(turns)
					defer c.close()
					if tc.prewarm {
						c.turn(prewarm(tc.top))
						frames++
					}
					for _, n := range turns {
						c.turn(chat(tc.first, n, tc.top))
					}
					return c.session(frames)
				}
				session := connect(1, 2, 3)
				e.wantSlots(session)
				if tc.prewarm && tc.top == nil {
					return // nothing in the next prewarm leads back to this conversation
				}
				if got := connect(4, 5); got != session {
					t.Fatalf("session after the reconnect = %q, want %q", got, session)
				}
				e.wantSlots(session)
			})
		})
	}
}

// Two connections warmed up with the same bytes serve two conversations.
func TestWSConcurrentPrewarmsStayApart(t *testing.T) {
	wsModes(t, func(t *testing.T, direct bool) {
		e := newWSIdentityEnv(t, nil)
		a, b := e.peer(direct, nil), e.peer(direct, nil)
		a.turn(prewarm(nil))
		b.turn(prewarm(nil))
		a.turn(chat("One.", 1, nil))
		b.turn(chat("Two.", 1, nil))
		one, two := a.session(2), b.session(2)
		if one == two {
			t.Fatalf("both conversations run as %q", one)
		}
		e.wantSlots(one, two)
	})
}

// A handshake the upstream refused for its token is repeated for the same turn.
func TestWSRedialAfter401KeepsTheSlot(t *testing.T) {
	wsModes(t, func(t *testing.T, direct bool) {
		e := newWSIdentityEnv(t, nil)
		rt, err := e.st.GetAccountRuntimeByID(t.Context(), e.accID)
		if err != nil {
			t.Fatal(err)
		}
		e.upstream.rejectTokenOnce.Store(rt.Tokens.AccessToken)
		c := e.peer(direct, http.Header{"X-Codex-Turn-State": {"ts-of-an-older-turn"}})
		c.turn(chat("Fix the build.", 1, nil))
		if e.upstream.refreshCalls.Load() == 0 {
			t.Fatal("the first handshake was not refused")
		}
		e.wantSlots(c.session(1))
		if ts := c.seen().frames[0].Get("client_metadata.x-codex-turn-state").Str; ts == "ts-of-an-older-turn" {
			t.Fatal("the redial sent the turn state the first attempt withheld")
		}
	})
}

// Guards what official clients get today: the window they state moves on, and
// the same thread has one session over HTTP and WebSocket.
func TestWSOfficialClientKeepsItsWindowAndHTTPSession(t *testing.T) {
	wsModes(t, func(t *testing.T, direct bool) {
		e := newWSIdentityEnv(t, nil)
		header, top := officialNames(threadA, 0)
		overHTTP := e.httpTurn(header, chat("Fix the build.", 1, top)).Headers.Get("Session-Id")
		c := e.peer(direct, header)
		c.turn(chat("Fix the build.", 2, top))
		_, compacted := officialNames(threadA, 1)
		c.turn(chat("Fix the build.", 3, compacted))
		if got := c.session(2); got != overHTTP {
			t.Fatalf("WebSocket session = %q, HTTP session = %q", got, overHTTP)
		}
		for i, want := range []string{overHTTP + ":0", overHTTP + ":1"} {
			if got := c.seen().frames[i].Get("client_metadata.x-codex-window-id").Str; got != want {
				t.Fatalf("frame %d window = %q, want %q", i+1, got, want)
			}
		}
		e.wantSlots(overHTTP)
	})
}

// A frame that names another thread or conversation leaves the handshake's; the
// next frame of the first one is back in it.
func TestWSFrameOfAnotherConversationIsNotMerged(t *testing.T) {
	headerA, topA := officialNames(threadA, 0)
	headerB, topB := officialNames(threadB, 0)
	for name, tc := range map[string]struct {
		headerA, headerB http.Header
		topA, topB       obj
	}{
		"official thread":  {headerA, headerB, topA, topB},
		"text cache key":   {nil, nil, obj{"prompt_cache_key": "conv-a"}, obj{"prompt_cache_key": "conv-b"}},
		"UUIDv7 cache key": {nil, nil, obj{"prompt_cache_key": threadA}, obj{"prompt_cache_key": threadB}},
	} {
		t.Run(name, func(t *testing.T) {
			wsModes(t, func(t *testing.T, direct bool) {
				e := newWSIdentityEnv(t, nil)
				c := e.peer(direct, tc.headerA)
				c.turn(chat("First.", 1, tc.topA))
				c.turn(chat("Second.", 2, tc.topB))
				c.turn(chat("Second.", 3, tc.topB))
				c.turn(chat("First.", 2, tc.topA))
				uc := c.seen()
				var got []string
				for _, f := range uc.frames {
					s := f.Get("client_metadata.session_id").Str
					if f.Get("prompt_cache_key").Str != s || f.Get("client_metadata.thread_id").Str != s {
						t.Fatalf("a frame is split between sessions: %s", f.Raw)
					}
					got = append(got, s)
				}
				a := uc.header.Get("Session-Id")
				if got[0] != a || got[3] != a || got[1] == a || got[1] != got[2] {
					t.Fatalf("sessions = %v, handshake %q", got, a)
				}
				e.wantSlots(a, got[1])
				if over := e.httpTurn(tc.headerB, chat("Second.", 4, tc.topB)).Headers.Get("Session-Id"); over != got[1] {
					t.Fatalf("the second conversation is %q over HTTP, %q over WebSocket", over, got[1])
				}
			})
		})
	}
}

func TestWSSubagentKeepsItsThreadAndParent(t *testing.T) {
	wsModes(t, func(t *testing.T, direct bool) {
		e := newWSIdentityEnv(t, nil)
		rootHeader, rootTop := officialNames(threadA, 0)
		root := e.peer(direct, rootHeader)
		root.turn(chat("Root task.", 1, rootTop))
		session := root.session(1)

		child := obj{"prompt_cache_key": threadA, "client_metadata": obj{
			"session_id": threadA, "thread_id": threadB, "x-codex-window-id": threadB + ":0",
			"x-codex-parent-thread-id": threadA, "x-openai-subagent": "collab_spawn",
		}}
		sub := e.peer(direct, http.Header{"Session-Id": {threadA}, "Thread-Id": {threadB},
			"X-Codex-Parent-Thread-Id": {threadA}, "X-Openai-Subagent": {"collab_spawn"}})
		sub.turn(chat("Child task.", 1, child))
		sub.turn(chat("Child task.", 2, child))
		if got := sub.session(2); got != session || sub.seen().header.Get("Thread-Id") == session {
			t.Fatalf("subagent session %q thread %q, root %q", got, sub.seen().header.Get("Thread-Id"), session)
		}
		for i, f := range sub.seen().frames {
			if cm := f.Get("client_metadata"); cm.Get("x-codex-parent-thread-id").Str != session || cm.Get("x-openai-subagent").Str != "collab_spawn" {
				t.Fatalf("frame %d lost its parent: %s", i+1, cm.Raw)
			}
		}

		// The same child on the root's own connection is still another thread.
		root.turn(chat("Child task.", 3, child))
		last := root.seen().frames[1].Get("client_metadata")
		if last.Get("thread_id").Str != sub.seen().header.Get("Thread-Id") || last.Get("session_id").Str != session {
			t.Fatalf("subagent on the root connection: %s", last.Raw)
		}
		root.turn(chat("Root task.", 2, rootTop))
		if got := root.seen().frames[2].Get("client_metadata.thread_id").Str; got != session {
			t.Fatalf("root thread after the subagent = %q, want %q", got, session)
		}
		e.wantSlots(session)
	})
}

// Title and classifier requests borrow: they take no slot and leave the state of
// the main conversation alone, on their own connection or on its one.
func TestWSHelperRequestsTakeNoSlot(t *testing.T) {
	title := func(top obj) obj {
		body := chat("Fix the build.", 1, top)
		body["instructions"] = "Generate a title for this conversation."
		return body
	}
	top := obj{"prompt_cache_key": "conv-123"}
	wsModes(t, func(t *testing.T, direct bool) {
		e := newWSIdentityEnv(t, nil)
		main := e.peer(direct, nil)
		main.turn(chat("Fix the build.", 1, top))
		session := main.session(1)
		metaOf := func() (key string, meta gjson.Result) {
			for _, k := range e.mr.DB(1).Keys() {
				if i := strings.Index(k, "thr:meta:"); i >= 0 {
					if key != "" {
						t.Fatalf("more than one conversation has state: %s, %s", key, k[i:])
					}
					key = k[i:]
				}
			}
			return key, gjson.ParseBytes(e.telemetryKV(key))
		}
		key, before := metaOf()
		unchanged := func(when string) {
			t.Helper()
			k, m := metaOf()
			same := k == key && m.Get("last_final_thread_id").Str == session
			for _, field := range []string{"last_turn_id", "turn_count"} {
				same = same && m.Get(field).Raw == before.Get(field).Raw
			}
			if !same {
				t.Fatalf("%s changed the main conversation: %s -> %s", when, before.Raw, m.Raw)
			}
		}

		own := e.peer(direct, nil)
		own.helperTurn(title(top))
		own.helperTurn(title(top))
		if got := own.session(2); got == session {
			t.Fatal("a title connection runs as the main conversation")
		}
		e.wantSlots(session)
		unchanged("a title connection")

		main.helperTurn(title(top))
		unchanged("a title request on the main connection")
		main.turn(chat("Fix the build.", 2, top))
		main.session(3)
		e.wantSlots(session)
	})
}

func TestWSPreviousResponseContinuesTheSession(t *testing.T) {
	more := func(prev string, top obj) obj {
		body := chat("Go on.", 1, top)
		body["previous_response_id"] = prev
		return body
	}
	for name, top := range map[string]obj{"no identifiers": nil, "text cache key": {"prompt_cache_key": "conv-123"}} {
		t.Run(name, func(t *testing.T) {
			wsModes(t, func(t *testing.T, direct bool) {
				e := newWSIdentityEnv(t, nil)
				c := e.peer(direct, nil)
				prev := c.turn(chat("Fix the build.", 1, top))
				prev = c.turn(more(prev, top))
				tool := more(prev, top)
				tool["input"] = []obj{{"type": "function_call_output", "call_id": "call_1", "output": "ok"}}
				prev = c.turn(tool)
				session := c.session(3)
				first, second, third := c.seen().frames[0], c.seen().frames[1], c.seen().frames[2]
				const turnID = "client_metadata.turn_id"
				if first.Get(turnID).Str == second.Get(turnID).Str || second.Get(turnID).Str != third.Get(turnID).Str {
					t.Fatalf("turns = %s, %s, %s", first.Get(turnID).Str, second.Get(turnID).Str, third.Get(turnID).Str)
				}
				c.close()
				again := e.peer(direct, nil)
				again.turn(more(prev, top))
				if got := again.session(1); got != session {
					t.Fatalf("session after the reconnect = %q, want %q", got, session)
				}
				e.wantSlots(session)
			})
		})
	}
}

// Two conversations that open with the same words at the same time stay apart.
func TestWSConcurrentEqualConversationsStayApart(t *testing.T) {
	wsModes(t, func(t *testing.T, direct bool) {
		e := newWSIdentityEnv(t, nil)
		e.answer = make(chan struct{})
		a, b := e.peer(direct, nil), e.peer(direct, nil)
		a.start(chat("Hello.", 1, nil))
		waitFrames(t, a, 1)
		b.start(chat("Hello.", 1, nil))
		waitFrames(t, b, 1)
		close(e.answer)
		a.until("response.completed")
		b.until("response.completed")
		for n := 2; n <= 3; n++ {
			a.turn(chat("Hello.", n, nil))
			b.turn(chat("Hello.", n, nil))
		}
		one, two := a.session(3), b.session(3)
		if one == two {
			t.Fatalf("both conversations run as %q", one)
		}
		e.wantSlots(one, two)
	})
}

func TestWSCallersNeverShareASession(t *testing.T) {
	for name, top := range map[string]obj{"no identifiers": nil, "text cache key": {"prompt_cache_key": "conv-123"}, "UUIDv7 cache key": {"prompt_cache_key": threadA}} {
		t.Run(name, func(t *testing.T) {
			wsModes(t, func(t *testing.T, direct bool) {
				e := newWSIdentityEnv(t, nil)
				a, b := e.peer(direct, e.callerHeaders(11, 101)), e.peer(direct, e.callerHeaders(12, 102))
				prev := a.turn(chat("Hello.", 1, top))
				b.turn(chat("Hello.", 1, top))
				stolen := chat("Go on.", 1, top)
				stolen["previous_response_id"] = prev
				b.turn(stolen)
				one, two := a.session(1), b.session(2)
				if one == two {
					t.Fatalf("two callers share session %q", one)
				}
				e.wantSlots(one, two)
			})
		})
	}
}

// With every slot taken, a running conversation never pushes itself out, and one
// whose slot others took while it idled goes on under its handshake's session.
func TestWSFullPoolKeepsTheOpenConversation(t *testing.T) {
	wsModes(t, func(t *testing.T, direct bool) {
		e := newWSIdentityEnv(t, obj{"session_pool_size": 1})
		c := e.peer(direct, nil)
		for n := 1; n <= 3; n++ {
			c.turn(chat("Fix the build.", n, nil))
		}
		session := c.session(3)
		e.wantSlots(session)

		other := e.httpTurn(nil, chat("Something else.", 1, nil)).Headers.Get("Session-Id")
		e.wantSlots(other)
		c.turn(chat("Fix the build.", 4, nil))
		c.turn(chat("Fix the build.", 5, nil))
		if got := c.session(5); got != session {
			t.Fatalf("session = %q, want %q", got, session)
		}
		e.wantSlots(other)
	})
}

// While the WebSocket idles, the same conversation goes on over HTTP and gets a
// new session there, its slot having been taken. The open connection still keeps
// the one its handshake named, for a tool output too.
func TestWSKeepsItsSessionWhenTheConversationMovedOverHTTP(t *testing.T) {
	top := obj{"prompt_cache_key": "conv-123"}
	wsModes(t, func(t *testing.T, direct bool) {
		e := newWSIdentityEnv(t, obj{"session_pool_size": 1})
		c := e.peer(direct, nil)
		prev := c.turn(chat("Fix the build.", 1, top))
		session := c.session(1)
		e.httpTurn(nil, chat("Something else.", 1, nil))
		if moved := e.httpTurn(nil, chat("Fix the build.", 2, top)).Headers.Get("Session-Id"); moved == session {
			t.Fatal("the conversation kept its session over HTTP; this test needs it to change")
		}
		tool := chat("", 1, top)
		tool["input"] = []obj{{"type": "function_call_output", "call_id": "call_1", "output": "ok"}}
		c.turn(tool)
		tool["previous_response_id"] = prev
		c.turn(tool)
		if got := c.session(3); got != session {
			t.Fatalf("session = %q, want %q", got, session)
		}
	})
}
