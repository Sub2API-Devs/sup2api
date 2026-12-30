package moderation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

// Regressions of 0.16.4: content that has passed is not moderated again - a
// text beyond input_max_chars x input_max_chunks, the text beside a URL image,
// and what another node passed while a post job was queued.

// sentLog is a fakeMod that keeps the body of every call, whatever the path.
type sentLog struct {
	url    string
	mu     sync.Mutex
	bodies []string
}

func newSentLog(t *testing.T) *sentLog {
	t.Helper()
	next := newFakeMod(t).srv.Config.Handler
	l := &sentLog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		l.mu.Lock()
		l.bodies = append(l.bodies, string(body))
		l.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	l.url = srv.URL
	return l
}

// take returns the calls since the last take.
func (l *sentLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.bodies
	l.bodies = nil
	return out
}

// wantSent takes the calls and checks their number; with one call its body
// holds every text of with and none of without.
func (l *sentLog) wantSent(t *testing.T, what string, n int, with, without []string) {
	t.Helper()
	got := l.take()
	if len(got) != n {
		t.Fatalf("%s: %d upstream calls, want %d", what, len(got), n)
	}
	if n != 1 {
		return
	}
	for _, s := range with {
		if !strings.Contains(got[0], s) {
			t.Fatalf("%s: the call lacks %q: %.400s", what, s, got[0])
		}
	}
	for _, s := range without {
		if strings.Contains(got[0], s) {
			t.Fatalf("%s: the call holds %q again: %.400s", what, s, got[0])
		}
	}
}

func textBlock(s string) any { return map[string]any{"type": "text", "text": s} }

func imageBlock(data string) any {
	return map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": data}}
}

func urlImageBlock(url string) any {
	return map[string]any{"type": "image", "source": map[string]any{"type": "url", "url": url}}
}

// systemRequest is an anthropic request of a system prompt ("" = none) and one
// user message.
func systemRequest(t *testing.T, system string, content ...any) string {
	t.Helper()
	body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": content}}}
	if system != "" {
		body["system"] = system
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// numberedLines is a text of at least n characters of which every line is
// different; prefix starts each line.
func numberedLines(prefix string, n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "%s line %06d of a long harmless document\n", prefix, i)
	}
	return b.String()
}

// One text of more than 96,000 characters (input_max_chars x
// input_max_chunks): what was moderated of it is cached at once, and a
// repeated request is answered from the cache.
func TestOversizedTextIsCachedAsItPasses(t *testing.T) {
	up := newSentLog(t)
	cfg := map[string]any{"mode": ModeEnforce}
	p, h, fh := startDB(t, cfg)
	flow := openAIFlow(t, h, up.url)
	_, h2 := secondNode(t, fh, cfg)
	send := func(h *pluginsdktest.Harness, body string) string {
		t.Helper()
		r := mustHook(t, h, rawReq(3, "", protoAnthropic, body))
		if denied(r) {
			t.Fatalf("denied: %+v", r)
		}
		return r.GetNote()
	}

	t.Run("repeated content", func(t *testing.T) {
		body := systemRequest(t, "", textBlock(strings.Repeat("a", 97_000)))
		if note := send(h, body); note == cachedPass {
			t.Fatalf("first = %q", note)
		}
		// Eight equal pieces of 12,000 and the rest: two different ones.
		up.wantSent(t, "first", 2, nil, nil)
		if note := send(h, body); note != cachedPass {
			t.Fatalf("second = %q", note)
		}
		up.wantSent(t, "second", 0, nil, nil)
	})

	for _, role := range []string{RoleUser, RoleSystem} {
		t.Run("distinct content, "+role, func(t *testing.T) {
			long := numberedLines(role, 155_000)
			request := func(text string) string {
				if role == RoleSystem {
					return systemRequest(t, text, textBlock("hi"))
				}
				return systemRequest(t, "", textBlock(text))
			}
			before := flowSegs(t, fh, flow)
			if note := send(h, request(long)); note == cachedPass {
				t.Fatalf("round 1 = %q", note)
			}
			up.wantSent(t, "round 1 (a sample)", 8, nil, nil)
			// The sampled pieces are cached now, in the KV and in memory. (The
			// last chunk holds "hi" beside the end of the system prompt.)
			first := flowSegs(t, fh, flow) - before
			if first < 8 || first > 9 {
				t.Fatalf("%d segments cached after round 1", first)
			}
			answered := p.stats.cacheHits.Load()
			if note := send(h, request(long)); note == cachedPass {
				t.Fatalf("round 2 = %q", note)
			}
			rest := len(up.take())
			if rest == 0 || rest >= 8 {
				t.Fatalf("round 2: %d upstream calls, want only the pieces left", rest)
			}
			if note := send(h, request(long)); note != cachedPass || p.stats.cacheHits.Load() != answered+1 {
				t.Fatalf("round 3 = %q", note)
			}
			if note := send(h2, request(long)); note != cachedPass {
				t.Fatalf("another node = %q", note)
			}
			up.wantSent(t, "round 3 and another node", 0, nil, nil)
			// Text added at the end changes the last piece alone.
			if note := send(h, request(long+"and one more remark")); note == cachedPass {
				t.Fatalf("with a new end = %q", note)
			}
			up.wantSent(t, "with a new end", 1, []string{"and one more remark"},
				[]string{"line 000000 ", "line 001000 ", "line 002000 "})
		})
	}
}

// The upstream call of the plugin's own LLM auditor is recognised wherever its
// marker stands, also where a long text is cut.
func TestSelfMarkerAcrossACut(t *testing.T) {
	up := newSentLog(t)
	p, h, _ := startDB(t, map[string]any{"mode": ModeEnforce, "input_max_chars": 256})
	openAIFlow(t, h, up.url)
	key := markerKey("some channel key")
	snap := *p.snap.Load()
	snap.markers = [][]byte{key}
	p.snap.Store(&snap)
	marker := selfMarker(key)
	for at := 256 - len(marker); at <= 256; at++ {
		text := strings.Repeat("x", at) + marker + strings.Repeat("y", 300)
		if r := mustHook(t, h, hookReq(text)); r.GetNote() != notePrefix+"self" {
			t.Fatalf("marker at %d = %+v", at, r)
		}
	}
	up.wantSent(t, "own requests", 0, nil, nil)
}

// The groups of the flows urlFlows publishes.
const (
	groupBlind      = 20 // Jev without images
	groupJev        = 21 // Jev with images: takes none by URL
	groupJevThenLLM = 22 // Jev with images, then an LLM without: mixed
	groupOpenAI     = 23 // the OpenAI auditor, which takes URL images
	groupOpenAIJev  = 24 // the OpenAI auditor and Jev without images: mixed
)

// urlFlows publishes a flow for each way to treat images, by group.
func urlFlows(t *testing.T, h *pluginsdktest.Harness, base string) {
	t.Helper()
	channels := map[string]int64{}
	openAI := newAuditor(t, h, base, AuditorOpenAI, channels)
	jev := newAuditor(t, h, base, AuditorTypeSafe, channels)
	blind := decodeData[AuditorView](t, h.Do("POST", "/auditors", nil, map[string]any{"name": "blind", "type": AuditorTypeSafe,
		"channel_id": channels[ChannelTypeSafe], "config": map[string]any{"review_images": false}})).ID
	llm := newFakeProto(t, ProtocolAnthropic, func(int, protoReq) (int, scriptTurn) {
		return 200, verdictCall(`{"q1":true,"q2":false,"reason":"confirmed"}`)
	})
	lc := decodeData[ChannelView](t, h.Do("POST", "/channels", nil, map[string]any{"type": ChannelLLM, "protocol": ProtocolAnthropic, "name": "l",
		"base_url": llm.srv.URL, "model": "m1", "api_key": "k2"}))
	reviewer := existingLLMQ(t, h, map[string]any{"name": "q", "type": AuditorLLMQuestions, "channel_id": lc.ID,
		"config": map[string]any{"questions": llmqQuestions(), "review_images": false}}).ID
	publishFlow(t, h, Spec{Stages: []Stage{stageOf(false, blind)}}, groupBlind)
	publishFlow(t, h, Spec{Stages: []Stage{stageOf(false, jev)}}, groupJev)
	publishFlow(t, h, Spec{Stages: []Stage{stageOf(false, jev), stageOf(false, reviewer)}}, groupJevThenLLM)
	publishFlow(t, h, Spec{Stages: []Stage{stageOf(false, openAI)}}, groupOpenAI)
	publishFlow(t, h, Spec{Stages: []Stage{stageOf(false, openAI, blind)}}, groupOpenAIJev)
}

// A URL image keeps nothing but itself out of the cache.
func TestTextBesideAURLImageIsCached(t *testing.T) {
	const address = "https://img.example/a.png"
	up := newSentLog(t)
	p, h, fh := startDB(t, map[string]any{"mode": ModeEnforce, "record_pass": true})
	urlFlows(t, h, up.url)
	category := p.cfg.Load().jevDefault.Items[0].Category
	system := numberedLines("rules", 6000)
	const systemText, question = "rules line 000000 ", "what is on this picture"
	send := func(group int64, rid, body string) *pluginv1.GatewayRequestHookResponse {
		t.Helper()
		req := rawReq(3, rid, protoAnthropic, body)
		req.Meta.GroupId = group
		return mustHook(t, h, req)
	}

	// No auditor of the flow takes the URL image: the whole request is cached.
	for name, group := range map[string]int64{"no images": groupBlind, "images but no URL images": groupJev, "mixed without URL images": groupJevThenLLM} {
		t.Run(name, func(t *testing.T) {
			body := systemRequest(t, system, textBlock(question), urlImageBlock(address))
			if r := send(group, "", body); denied(r) || r.GetNote() == cachedPass {
				t.Fatalf("first = %+v", r)
			}
			up.wantSent(t, "first", 1, []string{systemText, question}, []string{address})
			if r := send(group, "", body); r.GetNote() != cachedPass {
				t.Fatalf("again = %+v", r)
			}
			up.wantSent(t, "again", 0, nil, nil)
			more := systemRequest(t, system, textBlock(question), urlImageBlock(address), textBlock("and what colour is it"))
			if r := send(group, "", more); denied(r) || r.GetNote() == cachedPass {
				t.Fatalf("with new text = %+v", r)
			}
			up.wantSent(t, "with new text", 1, []string{"and what colour is it"}, []string{systemText, question, address})
			// Nor does another URL image bring the cached text back.
			other := systemRequest(t, system, textBlock(question), urlImageBlock("https://img.example/b.png"))
			if r := send(group, "", other); denied(r) {
				t.Fatalf("with another URL image = %+v", r)
			}
			up.wantSent(t, "with another URL image", 0, nil, nil)
			// A hit on the text is cached too: nobody judged the image.
			hit := systemRequest(t, "", textBlock("MOD-HIT-"+category+" words"), urlImageBlock(address))
			rid := fmt.Sprintf("url-hit-%d", group)
			if r := send(group, rid, hit); !denied(r) || replayed(r) {
				t.Fatalf("hit = %+v", r)
			}
			if c := traceOf(t, recordOf(t, h, rid)).Cache; c == nil || len(c.Segs) != 1 {
				t.Fatalf("hit set = %+v", c)
			}
			up.take()
			if r := send(group, "", hit); !denied(r) || !replayed(r) {
				t.Fatalf("hit again = %+v", r)
			}
			up.wantSent(t, "hit again", 0, nil, nil)
		})
	}

	// The OpenAI auditor gets the URL image: the image is never cached, what
	// is beside it is (the base64 image too).
	picture := encodePNG(t, filled(40, 30, red))
	for name, tc := range map[string]struct {
		group int64
		calls int
		mixed bool
	}{"OpenAI": {groupOpenAI, 1, false}, "OpenAI, mixed": {groupOpenAIJev, 2, true}} {
		t.Run(name, func(t *testing.T) {
			passes := segCount(t, fh, passed)
			whole := systemRequest(t, system, textBlock(question), imageBlock(picture), urlImageBlock(address))
			if r := send(tc.group, "", whole); denied(r) || r.GetNote() == cachedPass {
				t.Fatalf("first = %+v", r)
			}
			up.take()
			if n := segCount(t, fh, passed) - passes; n != 3 {
				t.Fatalf("%d cached passes, want the two texts and the base64 image", n)
			}
			if r := send(tc.group, "", systemRequest(t, system, textBlock(question), imageBlock(picture))); r.GetNote() != cachedPass {
				t.Fatalf("without the URL image = %+v", r)
			}
			up.wantSent(t, "without the URL image", 0, nil, nil)
			// The image itself is moderated every time - in a mixed flow with
			// the text of its request (makePlan).
			for range 2 {
				if r := send(tc.group, "", whole); denied(r) || r.GetNote() == cachedPass {
					t.Fatalf("with the URL image = %+v", r)
				}
				sent := up.take()
				all := strings.Join(sent, "\n")
				if len(sent) != tc.calls || !strings.Contains(all, address) || strings.Contains(all, systemText) != tc.mixed {
					t.Fatalf("with the URL image: %d calls: %.400s", len(sent), all)
				}
			}
			if n := segCount(t, fh, passed) - passes; n != 3 {
				t.Fatalf("%d cached passes after the repeats", n)
			}
		})
	}
}

// A hit with a URL image in a flow that takes one is not cached, whichever
// auditor is first: here Jev hits on the text while the OpenAI auditor, which
// was sent the image, has not answered and is ended by that hit.
func TestURLImageHitIsNotCachedWhoeverIsFirst(t *testing.T) {
	next := newFakeMod(t).srv.Config.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/moderations" {
			next.ServeHTTP(w, r)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done() // never answered
	}))
	t.Cleanup(srv.Close)
	p, h, _ := startDB(t, map[string]any{"mode": ModeEnforce})
	urlFlows(t, h, srv.URL)
	body := systemRequest(t, "", textBlock("MOD-HIT-"+p.cfg.Load().jevDefault.Items[0].Category+" words"), urlImageBlock("https://img.example/a.png"))
	for i := range 2 {
		rid := fmt.Sprintf("jev-first-%d", i)
		req := rawReq(3, rid, protoAnthropic, body)
		req.Meta.GroupId = groupOpenAIJev
		if r := mustHook(t, h, req); !denied(r) || replayed(r) {
			t.Fatalf("request %d = %+v", i, r)
		}
		if ev := recordOf(t, h, rid); ev.Replayed || traceOf(t, ev).Cache != nil {
			t.Fatalf("record %d = %s", i, ev.Trace)
		}
	}
}

// A post job queued on a node that knew nothing of its content sends only what
// no node has passed by the time it runs.
func TestPostJobLeavesOutWhatAnotherNodePassed(t *testing.T) {
	up := newSentLog(t)
	cfg := map[string]any{"mode": ModeObserve, "record_pass": true}
	p1, h1, fh := startDB(t, cfg)
	urlFlows(t, h1, up.url)
	p2, h2 := secondNode(t, fh, cfg)
	const systemText, oldText, newText = "rules line 000000 ", "the first question", "one more short question"
	system := numberedLines("rules", 20_000)
	picture := encodePNG(t, filled(40, 30, red))
	send := func(h *pluginsdktest.Harness, group int64, rid, body string) {
		t.Helper()
		req := rawReq(3, rid, protoAnthropic, body)
		req.Meta.GroupId = group
		if r := mustHook(t, h, req); r.GetNote() != queuedNote {
			t.Fatalf("%s = %+v", rid, r)
		}
	}
	// cached sends a request the worker of node 2 answers from the KV.
	cached := func(group int64, rid, body string) {
		t.Helper()
		emptyMemory(p2)
		n := p2.stats.cacheHits.Load()
		send(h2, group, rid, body)
		waitFor(t, rid+" answered from the cache", func() bool { return p2.stats.cacheHits.Load() == n+1 })
		up.wantSent(t, rid, 0, nil, nil)
	}
	history := systemRequest(t, system, textBlock(oldText))
	for name, group := range map[string]int64{"blind": groupBlind, "mixed": groupOpenAIJev} {
		send(h1, group, "history-"+name, history)
		recordOf(t, h1, "history-"+name)
		written(t, p1)
	}
	up.take()

	t.Run("new text", func(t *testing.T) {
		body := systemRequest(t, system, textBlock(oldText), textBlock(newText))
		send(h2, groupBlind, "more", body)
		ev := recordOf(t, h2, "more")
		up.wantSent(t, "more", 1, []string{newText}, []string{systemText, oldText})
		// The record shows what was moderated.
		if tr := traceOf(t, ev); ev.TextChars != len(newText) || tr.Input == nil || tr.Input.Cached != 3 || tr.Input.Chunks != 1 {
			t.Fatalf("record: %d chars, input %+v", ev.TextChars, tr.Input)
		}
		written(t, p2)
		// The new text is in the KV as well.
		cached(groupBlind, "more again", body)
	})
	t.Run("nothing new", func(t *testing.T) { cached(groupBlind, "history again", history) })
	t.Run("a hit beside what has passed", func(t *testing.T) {
		violation := "MOD-HIT-" + p1.cfg.Load().jevDefault.Items[0].Category + " words"
		send(h1, groupBlind, "hit", systemRequest(t, "", textBlock(violation)))
		recordOf(t, h1, "hit")
		written(t, p1)
		up.take()
		// Run by hand: the counters are read when the job is over.
		emptyMemory(p2)
		flow, _ := p2.snap.Load().flowFor(groupBlind)
		req := rawReq(3, "hit and history", protoAnthropic, systemRequest(t, system, textBlock(oldText), textBlock(violation)))
		req.Meta.GroupId = groupBlind
		m := queuedJob(t, p2, flow.ID, req)
		answered := p2.stats.cacheHits.Load()
		p2.runPost(m)
		if ev := recordOf(t, h2, "hit and history"); ev.Result != ResultHit || !ev.Replayed {
			t.Fatalf("record = %s replayed %v", ev.Result, ev.Replayed)
		}
		up.wantSent(t, "hit and history", 0, nil, nil)
		// The request is counted as a replay, not as a cached pass too.
		if n := p2.stats.cacheHits.Load(); n != answered {
			t.Fatalf("%d cached passes counted beside the replay", n-answered)
		}
	})
	t.Run("only an image nobody takes is new", func(t *testing.T) {
		cached(groupBlind, "dropped image", systemRequest(t, system, textBlock(oldText), imageBlock(picture)))
	})
	t.Run("a new image keeps its text in a mixed flow", func(t *testing.T) {
		body := systemRequest(t, "", textBlock(oldText), imageBlock(picture))
		send(h2, groupOpenAIJev, "image", body)
		recordOf(t, h2, "image")
		sent := up.take()
		if len(sent) != 2 || !strings.Contains(sent[0], oldText) || !strings.Contains(sent[1], oldText) {
			t.Fatalf("%d calls: %.400s", len(sent), strings.Join(sent, "\n"))
		}
		written(t, p2)
		// The image has passed: new text goes alone.
		emptyMemory(p2)
		send(h2, groupOpenAIJev, "image and text", systemRequest(t, "", textBlock(oldText), imageBlock(picture), textBlock(newText)))
		recordOf(t, h2, "image and text")
		if all := up.take(); len(all) == 0 || strings.Contains(strings.Join(all, "\n"), oldText) || strings.Contains(strings.Join(all, "\n"), picture) {
			t.Fatalf("%d calls: %.400s", len(all), strings.Join(all, "\n"))
		}
	})
}
