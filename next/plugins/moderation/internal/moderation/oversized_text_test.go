package moderation

import (
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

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
	// The marker key is that of a stored channel, so a load of the snapshot (the
	// periodic one too) keeps it.
	const apiKey = "sk-self"
	decodeData[ChannelView](t, h.Do("POST", "/channels", nil, map[string]any{"type": ChannelLLM, "protocol": ProtocolAnthropic, "name": "self",
		"base_url": up.url, "model": "m1", "api_key": apiKey}))
	if err := p.reloadConfig(t.Context()); err != nil {
		t.Fatal(err)
	}
	marker := selfMarker(markerKey(apiKey))
	for at := 256 - len(marker); at <= 256; at++ {
		text := strings.Repeat("x", at) + marker + strings.Repeat("y", 300)
		if r := mustHook(t, h, hookReq(text)); r.GetNote() != notePrefix+"self" {
			t.Fatalf("marker at %d = %+v", at, r)
		}
	}
	up.wantSent(t, "own requests", 0, nil, nil)
}
