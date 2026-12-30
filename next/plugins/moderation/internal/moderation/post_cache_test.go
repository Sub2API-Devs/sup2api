package moderation

import (
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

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
