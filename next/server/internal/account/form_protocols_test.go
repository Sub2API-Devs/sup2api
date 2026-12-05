package account

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// formGen is testGen with the gemini platform's two generation endpoints
// and a type declaring only the stream one.
func formGen() (*fakeGen, core.AccountTypeBinding) {
	g := testGen(&fakePlatform{})
	gen := ep("POST", "/v1beta/models/:model:generateContent", "gemini.generate", "usage")
	gen.ID = "generate_content"
	stream := ep("POST", "/v1beta/models/:model:streamGenerateContent", "gemini.stream_generate", "usage")
	stream.ID = "stream_generate_content"
	g.plats = append(g.plats, core.PlatformBinding{Builtin: true, Platform: manifest.Platform{ID: "gemini",
		Label: manifest.LocalizedText{"en": "Gemini"}, Endpoints: []manifest.Endpoint{gen, stream}}})
	b := core.AccountTypeBinding{Plugin: g.plugins[1], Type: manifest.AccountType{ID: "gemstream",
		Platforms: []manifest.AccountPlatform{{Platform: "gemini", Answer: manifest.AnswerPassthrough, Endpoints: []string{"stream_generate_content"}}}}}
	g.types = append(g.types, b)
	return g, b
}

// The other stream mode of a protocol the type declares is served by the
// form conversion (CONTRACTS §155): listed with kind form, not cross, not
// selectable, judged as its sibling, and refused in every binding field.
func TestFormConversionProtocols(t *testing.T) {
	ctx := context.Background()
	g, b := formGen()
	conv := convert.Default()

	v := typeView(ctx, g, b, conv)
	var gen *EndpointView
	for i := range v.Endpoints {
		if v.Endpoints[i].Protocol == "gemini.generate" {
			gen = &v.Endpoints[i]
		}
	}
	require.NotNil(t, gen)
	require.Equal(t, "form", gen.Kind)
	require.Equal(t, "good", gen.Grade)
	require.Equal(t, []string{"gemini.generate", "gemini.stream_generate"}, gen.Via)
	for _, sp := range v.SelectableProtocols {
		require.NotEqual(t, "gemini.generate", sp.Protocol)
	}

	served := typeProtocols(g, b, conv)
	tp := findProtocol(served, "gemini.generate")
	require.NotNil(t, tp)
	require.True(t, tp.form)
	require.False(t, tp.cross)
	require.False(t, tp.selectable())
	require.Equal(t, "gemini.stream_generate", tp.judged())
	// The other conversions to the type stay cross.
	require.True(t, findProtocol(served, "anthropic.messages").cross)

	// No binding: served with its sibling; closing the sibling closes it.
	list := func(pb protocolBinding) map[string]ServedProtocol {
		out := map[string]ServedProtocol{}
		for _, sp := range pb.servedProtocols(served) {
			out[sp.Protocol] = sp
		}
		return out
	}
	open := list(protocolBinding{})
	require.Contains(t, open, "gemini.stream_generate")
	require.Equal(t, "form", open["gemini.generate"].Kind)
	require.Empty(t, open["gemini.generate"].Source)
	require.NotContains(t, open, "anthropic.messages")
	closed := list(protocolBinding{protocols: []string{}})
	require.NotContains(t, closed, "gemini.generate")
	// A model rule on the sibling decides the form protocol alike.
	rule := list(protocolBinding{rules: []core.ModelProtocolRule{
		{Models: []string{"gemini-2.5-pro"}, Protocols: []string{"gemini.stream_generate"}},
		{Models: []string{core.OtherModels}, Protocols: []string{}}}})
	require.Equal(t, []string{"gemini-2.5-pro"}, rule["gemini.generate"].Models)
	require.Equal(t, rule["gemini.stream_generate"].Models, rule["gemini.generate"].Models)

	ts := typeServing{protocols: served, nativeOnly: map[string]bool{}}
	_, fe := normalizeExtraProtocols(ctx, []string{"gemini.generate"}, ts, nil)
	require.Len(t, fe, 1)
	require.Equal(t, "invalid", fe[0].Code)
	_, fe = normalizeProtocols(ctx, []string{"gemini.generate"}, served)
	require.Len(t, fe, 1)
	require.Equal(t, "invalid", fe[0].Code)
	_, fe = normalizeModelProtocols(ctx, []core.ModelProtocolRule{{Models: []string{"m"}, Protocols: []string{"gemini.generate"}}}, served)
	require.Len(t, fe, 1)
}

// A form protocol the saved binding already lists (saved before the form
// conversion existed) is dropped when the console sends it back; one the
// request adds is refused (CONTRACTS §155.4).
func TestSavedFormProtocolsAreDropped(t *testing.T) {
	ctx := context.Background()
	g, b := formGen()
	ts := typeServing{protocols: typeProtocols(g, b, convert.Default()), nativeOnly: map[string]bool{}}
	rules := []core.ModelProtocolRule{{Models: []string{"m"}, Protocols: []string{"gemini.generate", "gemini.stream_generate"}}}
	cur := &row{Protocols: []string{"gemini.generate", "gemini.stream_generate"}, ExtraProtocols: []string{"gemini.generate"},
		ModelProtocols: []byte(modelProtocolsJSON(rules))}

	extra, sentRules := []string{"gemini.generate"}, slices.Clone(rules)
	in := input{Protocols: nullable[[]string]{Set: true, Valid: true, V: []string{"gemini.generate", "gemini.stream_generate"}},
		ExtraProtocols: &extra, ModelProtocols: &sentRules}
	require.Empty(t, in.checkProtocols(ctx, ts, cur))
	require.Equal(t, []string{"gemini.stream_generate"}, in.Protocols.V)
	require.Empty(t, *in.ExtraProtocols)
	require.Equal(t, []string{"gemini.stream_generate"}, (*in.ModelProtocols)[0].Protocols)
	require.Equal(t, []string{"gemini.generate", "gemini.stream_generate"}, rules[0].Protocols, "the caller's rules are not changed in place")

	// Not saved before: refused.
	fresh := []string{"gemini.generate"}
	in = input{ExtraProtocols: &fresh}
	fe := in.checkProtocols(ctx, ts, &row{})
	require.Len(t, fe, 1)
	require.Equal(t, "invalid", fe[0].Code)
}
