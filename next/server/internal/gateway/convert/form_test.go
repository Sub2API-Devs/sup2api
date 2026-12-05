package convert

import (
	"errors"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
)

// builtinPlatform is the built-in platform of an id.
func builtinPlatform(t *testing.T, id string) *manifest.Platform {
	t.Helper()
	for _, p := range platforms.Builtin() {
		if p.ID == id {
			return &p
		}
	}
	t.Fatalf("no platform %s", id)
	return nil
}

// endpointOf is the endpoint of pf of an id.
func endpointOf(t *testing.T, pf *manifest.Platform, id string) manifest.Endpoint {
	t.Helper()
	e, ok := pf.Endpoint(id)
	if !ok {
		t.Fatalf("no endpoint %s", id)
	}
	return e
}

// The two endpoints of gemini.generate of one API version serve each other
// by the form conversion: the core's, lossless, no transition converter;
// the request and the reply pass as they are (CONTRACTS §155, §156).
func TestForm(t *testing.T) {
	r, pf := Default(), builtinPlatform(t, manifest.PlatformGemini)
	for _, k := range [][2]string{{"generate_content", "stream_generate_content"}, {"stream_generate_content", "generate_content"},
		{"generate_content_v1", "stream_generate_content_v1"}} {
		c, ok := r.Form(pf, endpointOf(t, pf, k[0]), endpointOf(t, pf, k[1]))
		if !ok || !IsForm(c) || c.Grade() != GradeGood || c.From() != canon.ProtocolGemini || c.To() != canon.ProtocolGemini {
			t.Fatalf("%s -> %s: %T %v", k[0], k[1], c, ok)
		}
		if in, out, legacy := r.ProvidersOf(c); in != coreProvider || out != coreProvider || legacy {
			t.Fatalf("%s -> %s: providers %v %v %v", k[0], k[1], in, out, legacy)
		}
		checkFormPassthrough(t, c)
	}
	// Endpoints of another stream mode only, of the same API version.
	for _, k := range [][2]string{{"generate_content", "generate_content"}, {"generate_content", "stream_generate_content_v1"},
		{"embed_content", "batch_embed_contents"}} {
		if c, ok := r.Form(pf, endpointOf(t, pf, k[0]), endpointOf(t, pf, k[1])); ok {
			t.Fatalf("%s -> %s: %T", k[0], k[1], c)
		}
	}
	// Generations and edits are no forms of each other.
	oa := builtinPlatform(t, manifest.PlatformOpenAI)
	if c, ok := r.Form(oa, endpointOf(t, oa, "images_generations"), endpointOf(t, oa, "images_edits")); ok {
		t.Fatalf("images: %T", c)
	}
}

// checkFormPassthrough checks c passes the request and the reply as they
// are, losing nothing, and takes only a JSON object.
func checkFormPassthrough(t *testing.T, c Converter) {
	t.Helper()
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

// Without both sides of the protocol the gateway could not reshape its
// reply: no form conversion.
func TestFormNeedsBothSides(t *testing.T) {
	gen, _ := canon.Builtin(canon.ProtocolGemini)
	pf := builtinPlatform(t, manifest.PlatformGemini)
	client, upstream := endpointOf(t, pf, "generate_content"), endpointOf(t, pf, "stream_generate_content")
	for name, u := range map[string]Unit{
		"outbound only": {Protocol: gen.Name, Outbound: gen.Outbound},
		"inbound only":  {Protocol: gen.Name, Inbound: gen.Inbound},
	} {
		if c, ok := NewRegistry(u).Form(pf, client, upstream); ok {
			t.Fatalf("%s: %T", name, c)
		}
	}
	var nilReg *Registry
	if _, ok := nilReg.Form(pf, client, upstream); ok {
		t.Fatal("nil registry")
	}
}
