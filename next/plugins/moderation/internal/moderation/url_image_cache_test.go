package moderation

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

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
