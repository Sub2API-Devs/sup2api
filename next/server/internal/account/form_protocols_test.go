package account

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// formGen is testGen with the gemini platform's two v1beta generation
// endpoints, one protocol in two stream modes (formOf), and a type
// declaring only the stream one.
func formGen() (*fakeGen, core.AccountTypeBinding) {
	g := testGen(&fakePlatform{})
	gen := ep("POST", "/v1beta/models/:model:generateContent", "gemini.generate", "usage")
	gen.ID = "generate_content"
	stream := ep("POST", "/v1beta/models/:model:streamGenerateContent", "gemini.generate", "usage")
	stream.ID, stream.FormOf, stream.Request.Stream = "stream_generate_content", "generate_content", true
	g.plats = append(g.plats, core.PlatformBinding{Builtin: true, Platform: manifest.Platform{ID: "gemini",
		Label: manifest.LocalizedText{"en": "Gemini"}, Endpoints: []manifest.Endpoint{gen, stream}}})
	b := core.AccountTypeBinding{Plugin: g.plugins[1], Type: manifest.AccountType{ID: "gemstream",
		Platforms: []manifest.AccountPlatform{{Platform: "gemini", Answer: manifest.AnswerPassthrough, Endpoints: []string{"stream_generate_content"}}}}}
	g.types = append(g.types, b)
	return g, b
}

// The other stream mode of an endpoint the type declares is served by the
// form conversion (CONTRACTS §155, §156): the endpoint is listed with kind
// form, and its protocol, the one the type declares, is not selectable.
func TestFormConversionEndpoints(t *testing.T) {
	g, b := formGen()
	v := typeView(context.Background(), g, b, convert.Default())
	views := map[string]EndpointView{}
	for _, e := range v.Endpoints {
		views[e.Path] = e
	}
	whole, stream := views["/v1beta/models/:model:generateContent"], views["/v1beta/models/:model:streamGenerateContent"]
	require.True(t, stream.Native)
	require.Equal(t, EndpointView{Method: "POST", Path: whole.Path, Protocol: "gemini.generate", Platform: "gemini", Grade: "good",
		Via: []string{"gemini.generate", "gemini.generate"}, Kind: core.ConversionKindForm}, whole)
	for _, sp := range v.SelectableProtocols {
		require.NotEqual(t, "gemini.generate", sp.Protocol)
	}
}

// The protocol of a form-converted endpoint is the type's own: native, not
// cross, bound through protocols and refused in extra_protocols.
func TestFormConversionProtocol(t *testing.T) {
	ctx := context.Background()
	g, b := formGen()
	served := typeProtocols(g, b, convert.Default())
	tp := findProtocol(served, "gemini.generate")
	require.NotNil(t, tp)
	require.Equal(t, viaNative, tp.via)
	require.False(t, tp.cross)
	require.False(t, tp.selectable())
	require.True(t, findProtocol(served, "anthropic.messages").cross, "the other conversions to the type stay cross")

	_, fe := normalizeProtocols(ctx, []string{"gemini.generate"}, served)
	require.Empty(t, fe)
	ts := typeServing{protocols: served, nativeOnly: map[string]bool{}}
	_, fe = normalizeExtraProtocols(ctx, []string{"gemini.generate"}, ts, nil)
	require.Len(t, fe, 1)
	require.Equal(t, "native", fe[0].Code)

	// Rule one (CONTRACTS §157.8): saved before the type declared it, it
	// is kept, and carried over by a request leaving it out; the request's
	// own removals still apply.
	saved := []string{"gemini.generate", "anthropic.messages"}
	out, fe := normalizeExtraProtocols(ctx, []string{"gemini.generate", "anthropic.messages"}, ts, saved)
	require.Empty(t, fe)
	require.Equal(t, saved, out)
	out, fe = normalizeExtraProtocols(ctx, []string{}, ts, saved)
	require.Empty(t, fe)
	require.Equal(t, []string{"gemini.generate"}, out)
}

// Two endpoints of one protocol that are not form partners never stand in
// for each other: a type declaring image generations does not list image
// edits as served, though it declares their protocol.
func TestEndpointsWithoutFormPartner(t *testing.T) {
	g := testGen(&fakePlatform{})
	gens := ep("POST", "/v1/images/generations", "openimg.images", "usage")
	gens.ID = "images_generations"
	edits := ep("POST", "/v1/images/edits", "openimg.images", "usage")
	edits.ID = "images_edits"
	g.plats = append(g.plats, core.PlatformBinding{Builtin: true, Platform: manifest.Platform{ID: "openimg",
		Endpoints: []manifest.Endpoint{gens, edits}}})
	b := core.AccountTypeBinding{Plugin: g.plugins[1], Type: manifest.AccountType{ID: "img",
		Platforms: []manifest.AccountPlatform{{Platform: "openimg", Endpoints: []string{"images_generations"}}}}}
	g.types = append(g.types, b)

	var paths []string
	for _, e := range servedEndpoints(g, b, convert.Default()) {
		paths = append(paths, e.Path)
	}
	require.Contains(t, paths, "/v1/images/generations")
	require.NotContains(t, paths, "/v1/images/edits")
}

// An endpoint of a protocol the type declares that the type reaches only
// through a conversion (image edits, for a type declaring image generations
// and Responses) is not cross, as the gateway's route judges it
// (core.CrossProtocol): the protocol is the type's own, opened in
// protocols, never in extra_protocols.
func TestConvertedEndpointOfADeclaredProtocol(t *testing.T) {
	g, _, b := imageGen()
	edits := ep("POST", "/v1/images/edits", "openai.images", "usage")
	edits.ID = "images_edits"
	g.plats[1].Platform.Endpoints = append(g.plats[1].Platform.Endpoints, edits)
	b.Type.Platforms = []manifest.AccountPlatform{{Platform: "openai", Answer: manifest.AnswerPassthrough, Endpoints: []string{"images", "responses"}}}

	v, ok := endpointView(g, b, imageConverters{}, core.EndpointBinding{Platform: "openai", Endpoint: edits})
	require.True(t, ok)
	require.False(t, v.Native)
	require.False(t, v.cross)
	tp := findProtocol(typeProtocols(g, b, imageConverters{}), "openai.images")
	require.NotNil(t, tp)
	require.Equal(t, viaNative, tp.via)
	require.False(t, tp.cross || tp.selectable())
	ts := typeServing{protocols: typeProtocols(g, b, imageConverters{}), nativeOnly: nativeOnlyProtocols(g)}
	_, fe := normalizeExtraProtocols(context.Background(), []string{"openai.images"}, ts, nil)
	require.Equal(t, []string{"extra_protocols[0]:native"}, fieldErrors(fe))
}
