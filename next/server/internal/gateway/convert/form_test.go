package convert

import (
	"errors"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The two Gemini protocols serve each other by the form conversion: the
// core's, lossless and ranked first, no transition converter; the request
// and the reply pass as they are (CONTRACTS §155).
func TestFormPairs(t *testing.T) {
	r := Default()
	for _, k := range [][2]string{{"gemini.generate", "gemini.stream_generate"}, {"gemini.stream_generate", "gemini.generate"}} {
		c, ok := r.Resolve(k[0], k[1])
		if !ok || !IsForm(c) || c.Grade() != GradeGood {
			t.Fatalf("%s -> %s: %T %v", k[0], k[1], c, ok)
		}
		conv, _ := r.Conversion(k[0], k[1])
		if !conv.Form || conv.Kind() != core.ConversionKindForm || conv.Rank != 0 || conv.Legacy ||
			conv.Inbound != coreProvider || conv.Outbound != coreProvider || len(conv.LossyHints) != 0 {
			t.Fatalf("%s -> %s: %+v", k[0], k[1], conv)
		}
		body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"x-unknown":1}}`)
		bound, out, err := c.Prepare(body, Options{Model: "gemini-2.5-pro"})
		if err != nil || string(out) != string(body) {
			t.Fatalf("prepare %s %v", out, err)
		}
		if resp, err := bound.Response([]byte(`{"candidates":[]}`)); err != nil || string(resp) != `{"candidates":[]}` {
			t.Fatalf("response %s %v", resp, err)
		}
		evs, err := bound.NewStream().Event(Event{Data: []byte(`{"candidates":[]}`)})
		if err != nil || len(evs) != 1 || string(evs[0].Data) != `{"candidates":[]}` {
			t.Fatalf("stream %v %v", evs, err)
		}
		if lr, ok := bound.(LossReporter); !ok || len(lr.Losses()) != 0 {
			t.Fatalf("losses")
		}
		var re *RequestError
		if _, _, err := c.Prepare([]byte(`[1]`), Options{}); !errors.As(err, &re) {
			t.Fatalf("non-object request: %v", err)
		}
	}
	// Embedding protocols share an API too, but are no siblings.
	if c, ok := r.Resolve("gemini.embed", "gemini.batch_embed"); ok && IsForm(c) {
		t.Fatalf("embed -> batch_embed is a form conversion")
	}
}

// Without both sides of the upstream protocol the gateway could not
// reshape its reply: no form conversion.
func TestFormPairNeedsUpstreamSides(t *testing.T) {
	gen, _ := canon.Builtin("gemini.generate")
	stream, _ := canon.Builtin("gemini.stream_generate")
	r := NewRegistry(Unit{Protocol: gen.Name, API: gen.API, Inbound: gen.Inbound, Outbound: gen.Outbound},
		Unit{Protocol: stream.Name, API: stream.API, Outbound: stream.Outbound})
	if r.CanConvert("gemini.generate", "gemini.stream_generate") {
		t.Fatal("generate -> stream_generate without the stream protocol's inbound side")
	}
	if c, ok := r.Resolve("gemini.stream_generate", "gemini.generate"); ok {
		t.Fatalf("stream_generate has no inbound side: %T", c)
	}
}
