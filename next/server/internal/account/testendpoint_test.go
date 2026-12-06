package account

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// withImageEndpoints gives e's openai platform the image generation
// (explicit) and edit (never) endpoints of openai.images.
func withImageEndpoints(e *env) {
	openai := &e.gen.plats[1].Platform
	gens := ep("POST", "/v1/images/generations", "openai.images", "usage")
	gens.ID, gens.Test = "images_generations", manifest.EndpointTestExplicit
	edits := ep("POST", "/v1/images/edits", "openai.images", "usage")
	edits.ID, edits.Test = "images_edits", manifest.EndpointTestNever
	openai.Endpoints = append(openai.Endpoints, edits, gens)
}

// The plugin is told the endpoint each offered protocol is tested on, one
// for each (CONTRACTS §156.7): openai.images on image generations.
func TestAccountTestSendsTheEndpoints(t *testing.T) {
	e := setup(t)
	e.gen.types[0].Type.Platforms = []manifest.AccountPlatform{{Platform: "anthropic", Answer: manifest.AnswerPassthrough}, {Platform: "openai"}}
	withImageEndpoints(e)
	id := e.mkAccount("sk-wrong-key-1")
	if code, raw := e.doRaw(e.uid, "POST", fmt.Sprintf("/accounts/%d/test", id), map[string]any{"model": "m-any"}); code != 200 {
		t.Fatalf("test: %d %s", code, raw)
	}
	e.plat.mu.Lock()
	defer e.plat.mu.Unlock()
	tr := e.plat.tests[len(e.plat.tests)-1]
	require.Equal(t, []string{"anthropic.messages", "openai.chat", "openai.embeddings", "openai.images"}, tr.GetProtocols())
	require.Len(t, tr.GetEndpoints(), 4)
	require.Equal(t, "images_generations", tr.GetEndpoints()[3])
}

// The test mark counts per endpoint (CONTRACTS §156.7): a type declaring
// only image edits ("never") has openai.images, but nothing to test it on
// even with the model named; nothing reaches the plugin.
func TestAccountTestEditsOnlyNotTestable(t *testing.T) {
	e := setup(t)
	withImageEndpoints(e)
	e.gen.types[0].Type.Platforms = []manifest.AccountPlatform{{Platform: "openai", Answer: manifest.AnswerPassthrough, Endpoints: []string{"images_edits"}}}
	id := e.mkAccount("sk-wrong-key-1")
	code, raw := e.doRaw(e.uid, "POST", fmt.Sprintf("/accounts/%d/test", id), map[string]any{"model": "gpt-image-2"})
	if code != http.StatusBadRequest || gjson.GetBytes(raw, "error.code").String() != "no_testable_protocol" {
		t.Fatalf("edits only, named: %d %s", code, raw)
	}
	e.plat.mu.Lock()
	defer e.plat.mu.Unlock()
	require.Empty(t, e.plat.tests)
}

// The protocol the plugin names (usage_protocol) is read trimmed: the
// result, the usage rules and the classification's meta all use the
// trimmed one, with the endpoint it was tested on.
func TestAccountTestTrimsUsageProtocol(t *testing.T) {
	e := setup(t)
	up := testUpstream(t)
	e.gen.plats[2].Platform.Endpoints[0].ID = "messages"
	e.plat.testURL, e.plat.usageProtocol = up.URL+"/v1/messages", " anthropic.messages "
	e.setPlatformUsage("anthropic", anthropicUsage)
	e.plat.classify = &pluginv1.ClassifyErrorResponse{}

	_, raw := e.doRaw(e.uid, "POST", fmt.Sprintf("/accounts/%d/test", e.mkAccount("sk-good-key-123")), nil)
	d := gjson.GetBytes(raw, "data")
	require.Equal(t, "anthropic.messages", d.Get("protocol").String(), d.Raw)
	require.EqualValues(t, 5, d.Get("usage.input_tokens").Int(), d.Raw)

	_, raw = e.doRaw(e.uid, "POST", fmt.Sprintf("/accounts/%d/test", e.mkAccount("sk-other-key-1")), nil)
	require.False(t, gjson.GetBytes(raw, "data.ok").Bool(), string(raw))
	e.plat.mu.Lock()
	defer e.plat.mu.Unlock()
	meta := e.plat.classes[len(e.plat.classes)-1].GetMeta()
	require.Equal(t, "anthropic.messages", meta.GetProtocol())
	require.Equal(t, "messages", meta.GetUpstreamEndpoint())
}

// A protocol the plugin tested that the test did not offer is read on the
// endpoint testEndpoint finds for it on the type (CONTRACTS §156.6); an
// offered one on the endpoint offered; an unknown one on none.
func TestTestedEndpoint(t *testing.T) {
	g, b := formGen()
	reg := &fakeRegistry{}
	reg.set(g)
	s := &Service{d: Deps{Registry: reg}}
	tp := testProtocolSet{endpoints: map[string]core.EndpointTarget{"anthropic.messages": {Endpoint: manifest.Endpoint{ID: "offered"}}}}
	require.Equal(t, "offered", s.testedEndpoint(b, tp, "anthropic.messages").Endpoint.ID)
	got := s.testedEndpoint(b, tp, "gemini.generate")
	require.Equal(t, "stream_generate_content", got.Endpoint.ID)
	require.Equal(t, "gemini", got.Definition.ID)
	require.Empty(t, s.testedEndpoint(b, tp, "ghost.embed").Endpoint.ID)
	require.Empty(t, s.testedEndpoint(b, tp, "").Endpoint.ID)
}
