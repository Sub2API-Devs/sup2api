package account

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// A protocol is tested on the first endpoint the type declares that a test
// may use, each endpoint judged by its own test mark (CONTRACTS §156): a
// Gemini type declaring only the stream endpoint is tested on it; image
// generations are tested only when explicit, edits never; a protocol the
// type does not declare is tested on the first such endpoint of its
// platform.
func TestTestEndpoint(t *testing.T) {
	g, gemStream := formGen()
	got, ok := testEndpoint(g, gemStream, "gemini.generate", false, false)
	require.True(t, ok)
	require.Equal(t, "stream_generate_content", got.Endpoint.ID)
	require.Equal(t, "gemini", got.Definition.ID)

	edits := ep("POST", "/v1/images/edits", "openimg.images", "usage")
	edits.ID, edits.Test = "images_edits", manifest.EndpointTestNever
	gens := ep("POST", "/v1/images/generations", "openimg.images", "usage")
	gens.ID, gens.Test = "images_generations", manifest.EndpointTestExplicit
	g.plats = append(g.plats, core.PlatformBinding{Platform: manifest.Platform{ID: "openimg", Endpoints: []manifest.Endpoint{edits, gens}}})
	img := gemStream
	img.Type.Platforms = []manifest.AccountPlatform{{Platform: "openimg", Endpoints: []string{"images_edits", "images_generations"}}}
	for name, tc := range map[string]struct {
		endpoints       []string
		cross, explicit bool
		want            string
	}{
		"explicit":              {explicit: true, want: "images_generations"},
		"not explicit":          {},
		"edits only":            {endpoints: []string{"images_edits"}, explicit: true},
		"cross, explicit":       {endpoints: []string{"other"}, cross: true, explicit: true, want: "images_generations"},
		"declared, not crossed": {endpoints: []string{"other"}, explicit: true},
	} {
		t.Run(name, func(t *testing.T) {
			b := img
			if tc.endpoints != nil {
				b.Type.Platforms = []manifest.AccountPlatform{{Platform: "openimg", Endpoints: tc.endpoints}}
			}
			got, ok := testEndpoint(g, b, "openimg.images", tc.cross, tc.explicit)
			require.Equal(t, tc.want != "", ok)
			require.Equal(t, tc.want, got.Endpoint.ID)
		})
	}
}

// A protocol is tested on any endpoint of its platform only when the account
// opens it through a conversion (ServedProtocol.cross), not merely when an
// endpoint of it is converted: openai.images, whose edits a type declaring
// image generations reaches through a conversion, is tested on generations;
// chat, opened in extra_protocols, on the platform's chat endpoint; a
// count_tokens protocol estimated locally is converted but not cross.
func TestTestProtocolsCross(t *testing.T) {
	g, _, b := imageGen()
	edits := ep("POST", "/v1/images/edits", "openai.images", "usage")
	edits.ID = "images_edits"
	g.plats[1].Platform.Endpoints = append(g.plats[1].Platform.Endpoints, edits)
	b.Type.Platforms = []manifest.AccountPlatform{{Platform: "openai", Answer: manifest.AnswerPassthrough, Endpoints: []string{"images", "responses"}}}
	g.types = append(g.types, b)
	reg := &fakeRegistry{}
	reg.set(g)
	s := &Service{d: Deps{Registry: reg, Converters: imageConverters{}}}

	tp := s.testProtocols(&row{PluginKey: "codex", Type: b.Type.ID, ExtraProtocols: []string{"openai.chat"}}, true)
	require.Equal(t, map[string]bool{"openai.images": false, "openai.responses": false, "openai.chat": true}, tp.cross)
	require.Equal(t, []string{"images", "chat_completions"}, tp.endpointsOf([]string{"openai.images", "openai.chat"}))
	require.False(t, ServedProtocol{Protocol: "anthropic.count_tokens", Via: viaConverted, Grade: "local"}.cross())
}
