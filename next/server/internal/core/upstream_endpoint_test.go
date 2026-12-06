package core

import (
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
)

// builtinGen is a Generation of the built-in platforms.
type builtinGen struct{ Generation }

func (builtinGen) Platform(id string) (PlatformBinding, bool) {
	for _, p := range platforms.Builtin() {
		if p.ID == id {
			return PlatformBinding{Platform: p, Builtin: true}, true
		}
	}
	return PlatformBinding{}, false
}

func (g builtinGen) PlatformForProtocol(protocol string) (PlatformBinding, bool) {
	id, _, _ := strings.Cut(protocol, ".")
	return g.Platform(id)
}

// endpointType is an account type declaring the endpoints of one platform
// (nil: all of them).
func endpointType(platform string, endpoints ...string) AccountTypeBinding {
	return AccountTypeBinding{Type: manifest.AccountType{ID: "t", Platforms: []manifest.AccountPlatform{{Platform: platform, Endpoints: endpoints}}}}
}

// clientRequest is a request to built-in endpoint id of platform.
func clientRequest(t *testing.T, platform, id string, stream bool) ClientRequest {
	t.Helper()
	for _, p := range platforms.Builtin() {
		if ep, ok := p.Endpoint(id); ok && p.ID == platform {
			return ClientRequest{Platform: &p, Endpoint: ep, Stream: stream}
		}
	}
	t.Fatalf("no endpoint %s/%s", platform, id)
	return ClientRequest{}
}

func TestUpstreamEndpoint(t *testing.T) {
	all := []string(nil)
	for name, tc := range map[string]struct {
		b                AccountTypeBinding
		platform, client string
		stream           bool
		upstream         string
		want             string // "" = not served
		form             bool
	}{
		"declared, as it is":                  {b: endpointType("gemini", all...), platform: "gemini", client: "stream_generate_content", stream: true, upstream: "gemini.generate", want: "stream_generate_content"},
		"form partner of a stream endpoint":   {b: endpointType("gemini", "generate_content"), platform: "gemini", client: "stream_generate_content", stream: true, upstream: "gemini.generate", want: "generate_content", form: true},
		"form partner of a whole endpoint":    {b: endpointType("gemini", "stream_generate_content"), platform: "gemini", client: "generate_content", upstream: "gemini.generate", want: "stream_generate_content", form: true},
		"v1 does not serve v1beta":            {b: endpointType("gemini", "generate_content_v1", "stream_generate_content_v1"), platform: "gemini", client: "generate_content", upstream: "gemini.generate"},
		"generations do not serve edits":      {b: endpointType("openai", "images_generations"), platform: "openai", client: "images_edits", upstream: "openai.images"},
		"edits do not serve generations":      {b: endpointType("openai", "images_edits"), platform: "openai", client: "images_generations", upstream: "openai.images"},
		"converted, whole":                    {b: endpointType("gemini", all...), platform: "openai", client: "chat_completions", upstream: "gemini.generate", want: "generate_content"},
		"converted, stream":                   {b: endpointType("gemini", all...), platform: "openai", client: "chat_completions", stream: true, upstream: "gemini.generate", want: "stream_generate_content"},
		"converted, then a form conversion":   {b: endpointType("gemini", "stream_generate_content"), platform: "openai", client: "chat_completions", upstream: "gemini.generate", want: "stream_generate_content", form: true},
		"converted stream, form conversion":   {b: endpointType("gemini", "generate_content_v1"), platform: "anthropic", client: "messages", stream: true, upstream: "gemini.generate", want: "generate_content_v1", form: true},
		"converted, the version declared":     {b: endpointType("gemini", "generate_content_v1", "stream_generate_content_v1"), platform: "openai", client: "responses", stream: true, upstream: "gemini.generate", want: "stream_generate_content_v1"},
		"converted Gemini keeps its version":  {b: endpointType("gemini", all...), platform: "gemini", client: "embed_content_v1", upstream: "gemini.batch_embed", want: "batch_embed_contents_v1"},
		"converted, platform not declared":    {b: endpointType("openai", all...), platform: "anthropic", client: "messages", upstream: "gemini.generate"},
		"converted, no endpoint of the mode":  {b: endpointType("openai", "embeddings"), platform: "openai", client: "chat_completions", stream: true, upstream: "openai.embeddings"},
		"converted, generations for a stream": {b: endpointType("openai", "images_generations"), platform: "openai", client: "responses", stream: true, upstream: "openai.images", want: "images_generations"},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := UpstreamEndpoint(builtinGen{}, tc.b, clientRequest(t, tc.platform, tc.client, tc.stream), tc.upstream)
			if ok != (tc.want != "") || got.Endpoint.ID != tc.want || got.Form != tc.form {
				t.Fatalf("got %q form %v ok %v, want %q form %v", got.Endpoint.ID, got.Form, ok, tc.want, tc.form)
			}
			if ok && got.Platform.Platform != got.Definition.ID {
				t.Fatalf("entry of %s for an endpoint of %s", got.Platform.Platform, got.Definition.ID)
			}
		})
	}
}

// ServesEndpoint is the endpoint-level judgment the gateway routes by: a
// type declaring only image generations does not serve image edits, though
// it declares their protocol.
func TestServesEndpoint(t *testing.T) {
	gens := endpointType("openai", "images_generations")
	edits := clientRequest(t, "openai", "images_edits", false)
	if _, ok := ServesEndpoint(gens, edits.Platform, edits.Endpoint); ok {
		t.Fatal("image generations serve image edits")
	}
	if !DeclaresProtocol(builtinGen{}, gens, "openai.images") {
		t.Fatal("the type declares openai.images")
	}
	gen := clientRequest(t, "openai", "images_generations", false)
	if got, ok := ServesEndpoint(gens, gen.Platform, gen.Endpoint); !ok || got.Form || got.Endpoint.ID != "images_generations" {
		t.Fatalf("generations: %+v %v", got.Endpoint.ID, ok)
	}
}

// Without a platform nothing is served as it is, and a converted request
// gets no API version preference: a Gemini v1 client converted elsewhere
// goes to the first version the platform lists.
func TestUpstreamEndpointWithoutPlatform(t *testing.T) {
	r := clientRequest(t, "gemini", "embed_content_v1", false)
	if _, ok := ServesEndpoint(endpointType("gemini"), nil, r.Endpoint); ok {
		t.Fatal("served without a platform")
	}
	r.Platform = nil
	if _, ok := UpstreamEndpoint(builtinGen{}, endpointType("gemini"), r, "gemini.embed"); ok {
		t.Fatal("served natively without a platform")
	}
	if got, ok := UpstreamEndpoint(builtinGen{}, endpointType("gemini"), r, "gemini.batch_embed"); !ok || got.Endpoint.ID != "batch_embed_contents" {
		t.Fatalf("converted without a platform: %q %v", got.Endpoint.ID, ok)
	}
}

// A converted request is cross when the type does not declare the protocol
// it is judged by, or its manifest does not build its endpoint as it is
// (CrossProtocol): image edits converted for a type declaring image
// generations are not, nor a WebSocket its plugin cannot dial at the moment
// (CONTRACTS §157.5: the accounts opening it fall back to the HTTP bridge).
func TestCrossProtocol(t *testing.T) {
	ws := AccountTypeBinding{Plugin: PluginInfo{Manifest: &manifest.Manifest{Capabilities: []manifest.Capability{{ID: manifest.CapPlatformWebSocket}}}}, Type: endpointType("openai").Type}
	for name, tc := range map[string]struct {
		b                AccountTypeBinding
		platform, client string
		want             bool
	}{
		"edits of a declared protocol":      {b: endpointType("openai", "images_generations", "responses"), platform: "openai", client: "images_edits"},
		"edits of an undeclared protocol":   {b: endpointType("openai", "responses"), platform: "openai", client: "images_edits", want: true},
		"count of a declared generation":    {b: endpointType("anthropic", "messages"), platform: "anthropic", client: "count_tokens"},
		"count of an undeclared generation": {b: endpointType("openai"), platform: "anthropic", client: "count_tokens", want: true},
		"WebSocket without its capability":  {b: endpointType("openai"), platform: "openai", client: "responses_websocket", want: true},
		"WebSocket with its capability":     {b: ws, platform: "openai", client: "responses_websocket"},
		"WebSocket while it can dial":       {b: wsClient(ws, true), platform: "openai", client: "responses_websocket"},
		"WebSocket while it cannot dial":    {b: wsClient(ws, false), platform: "openai", client: "responses_websocket"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := CrossProtocol(builtinGen{}, tc.b, clientRequest(t, tc.platform, tc.client, false).Endpoint); got != tc.want {
				t.Fatalf("cross %v, want %v", got, tc.want)
			}
		})
	}
}

// fakeWSPlatform is a PlatformPlugin reporting whether it can dial
// WebSocket upstreams now (UpstreamWebSocketer).
type fakeWSPlatform struct {
	PlatformPlugin
	can bool
}

func (f fakeWSPlatform) UpstreamWebSocket() bool { return f.can }

// switchableWS can change its answer between two judgements.
type switchableWS struct {
	PlatformPlugin
	can bool
}

func (f *switchableWS) UpstreamWebSocket() bool { return f.can }

func wsClient(b AccountTypeBinding, can bool) AccountTypeBinding {
	b.Client = fakeWSPlatform{can: can}
	return b
}

func TestServesNativelyAtRunTime(t *testing.T) {
	ws := AccountTypeBinding{Plugin: PluginInfo{Manifest: &manifest.Manifest{Capabilities: []manifest.Capability{{ID: manifest.CapPlatformWebSocket}}}}}
	wsEp := clientRequest(t, "openai", "responses_websocket", false).Endpoint
	httpEp := clientRequest(t, "openai", "responses", false).Endpoint
	switchable := &switchableWS{}
	b := ws
	b.Client = switchable
	if ServesNatively(b, wsEp) {
		t.Fatal("a bridge without the websocket bit serves natively")
	}
	switchable.can = true
	if !ServesNatively(b, wsEp) {
		t.Fatal("judged once: the bridge gained the websocket bit since")
	}
	if !ServesNatively(ws, wsEp) {
		t.Fatal("a client without UpstreamWebSocketer dials directly")
	}
	if !ServesNatively(wsClient(AccountTypeBinding{}, false), httpEp) {
		t.Fatal("HTTP endpoints are always native")
	}
	if ServesNatively(wsClient(AccountTypeBinding{Plugin: PluginInfo{Manifest: &manifest.Manifest{}}}, true), wsEp) {
		t.Fatal("no platform.websocket.v1, no native WebSocket")
	}
}
