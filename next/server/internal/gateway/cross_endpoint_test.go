package gateway

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// An endpoint of a protocol the type declares that the type reaches only
// through a conversion is no cross route (core.CrossProtocol, CONTRACTS
// §156.1): image edits converted to Responses for a type declaring image
// generations alone reach the accounts serving openai.images, which open
// it in protocols, not in extra protocols (where it cannot be ticked).
func TestConvertedEndpointOfADeclaredProtocol(t *testing.T) {
	images := map[string]map[string]string{"openai.images": {manifest.ConversionOptionModel: "gpt-5"}}
	gens := typeOn("gens", manifest.AccountPlatform{Platform: "openai", Answer: manifest.AnswerPassthrough, Endpoints: []string{"images_generations", "responses"}})
	codex := typeOn("codex", manifest.AccountPlatform{Platform: "openai", Answer: manifest.AnswerPassthrough, Endpoints: []string{"responses"}})
	gens.Type.ConversionOptions, codex.Type.ConversionOptions = images, images
	pf := builtinPlatform(t, "openai")
	edits, _ := pf.Endpoint("images_edits")
	gen := newFakeGen()
	gen.accountTypes = []core.AccountTypeBinding{gens, codex}
	c := &call{g: &Gateway{conv: convert.Default()}, gen: gen, ep: edits, platform: "openai", pf: pf}
	c.planRoutes()

	for typ, cross := range map[string]bool{"gens": false, "codex": true} {
		rt := c.routes[core.AccountTypeKey{PluginKey: "t", Type: typ}]
		if rt == nil || rt.conv == nil || rt.upstream != "openai.responses" || rt.endpoint != "responses" || rt.cross != cross {
			t.Fatalf("%s: route %+v, want converted to responses, cross %v", typ, rt, cross)
		}
	}
	rt := c.routes[core.AccountTypeKey{PluginKey: "t", Type: "gens"}]
	if _, ok := core.NewProtocolRules([]string{"openai.images"}, nil, nil).Serves("gpt-image-1.5", "openai.images", rt.cross); !ok {
		t.Fatal("an account serving openai.images does not serve its edits")
	}
	if reason, ok := core.NewProtocolRules([]string{"openai.responses"}, nil, nil).Serves("gpt-image-1.5", "openai.images", rt.cross); ok || reason != core.SchedProtocolClosed {
		t.Fatalf("an account closing openai.images serves its edits: %q", reason)
	}
}

// A form conversion is described as the core describes it everywhere
// (core.FormConversion): good, [protocol, protocol], both sides the core's.
func TestFormConversionRoute(t *testing.T) {
	if fc := core.FormConversion("gemini.generate"); convert.Grade(fc.Rank) != convert.GradeGood || fc.Grade != convert.GradeGood.String() {
		t.Fatalf("form conversion grade %d %q", fc.Rank, fc.Grade)
	}
	b := typeOn("gem", manifest.AccountPlatform{Platform: "gemini", Answer: manifest.AnswerPassthrough, Endpoints: []string{"generate_content"}})
	pf := builtinPlatform(t, "gemini")
	stream, _ := pf.Endpoint("stream_generate_content")
	gen := newFakeGen()
	gen.accountTypes = []core.AccountTypeBinding{b}
	c := &call{g: &Gateway{conv: convert.Default()}, gen: gen, ep: stream, platform: "gemini", pf: pf, stream: true}
	c.planRoutes()
	rt := c.routes[b.Key()]
	side := core.ConverterProvider{Provider: core.ConverterCore}
	if rt == nil || !rt.form || rt.cross || rt.grade != convert.GradeGood || rt.inbound != side || rt.outbound != side ||
		len(rt.hops) != 2 || rt.hops[0] != "gemini.generate" || rt.hops[1] != "gemini.generate" {
		t.Fatalf("form route %+v", rt)
	}
}
