package gemini

import (
	"context"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/standard"
)

// The version and the method follow the upstream endpoint, never the
// client's protocol: "" (no request) and an unknown id are v1beta, and
// take the request's own stream mode.
func TestEndpointVersionAndMethod(t *testing.T) {
	for id, want := range map[string]struct{ version, whole, streamed string }{
		"":                           {VersionV1Beta, "generateContent", "streamGenerateContent?alt=sse"},
		"no_such_endpoint":           {VersionV1Beta, "generateContent", "streamGenerateContent?alt=sse"},
		"generate_content":           {VersionV1Beta, "generateContent", "generateContent"},
		"stream_generate_content":    {VersionV1Beta, "streamGenerateContent?alt=sse", "streamGenerateContent?alt=sse"},
		"generate_content_v1":        {VersionV1, "generateContent", "generateContent"},
		"stream_generate_content_v1": {VersionV1, "streamGenerateContent?alt=sse", "streamGenerateContent?alt=sse"},
	} {
		v, whole, streamed := EndpointVersion(id), GenerateMethod(id, false), GenerateMethod(id, true)
		if v != want.version || whole != want.whole || streamed != want.streamed {
			t.Errorf("%q: version %s methods %s %s, want %+v", id, v, whole, streamed, want)
		}
	}
	if Version(nil) != VersionV1Beta || Version(&pluginv1.RequestMeta{UpstreamEndpoint: "embed_content_v1"}) != VersionV1 {
		t.Error("Version does not read meta.upstream_endpoint")
	}
}

// Every route of the preset goes upstream on its upstream endpoint's
// version; gemini.generate on its method too, whatever the client called.
func TestRoutesFollowEndpoint(t *testing.T) {
	p := standard.New(APIKey("apikey"))
	acc := &pluginv1.Account{Id: 1, Type: "apikey", CredentialsJson: `{"api_key":"AIza-0123456789"}`}
	for _, c := range []struct{ protocol, endpoint, path string }{
		{ProtocolGenerate, "generate_content", "/v1beta/models/m:generateContent"},
		{ProtocolGenerate, "stream_generate_content", "/v1beta/models/m:streamGenerateContent?alt=sse"},
		{ProtocolGenerate, "generate_content_v1", "/v1/models/m:generateContent"},
		{ProtocolGenerate, "stream_generate_content_v1", "/v1/models/m:streamGenerateContent?alt=sse"},
		{ProtocolCountTokens, "count_tokens", "/v1beta/models/m:countTokens"},
		{ProtocolCountTokens, "count_tokens_v1", "/v1/models/m:countTokens"},
		{ProtocolEmbed, "embed_content_v1", "/v1/models/m:embedContent"},
		{ProtocolBatchEmbed, "batch_embed_contents", "/v1beta/models/m:batchEmbedContents"},
	} {
		// The client protocol and endpoint say otherwise: only the upstream
		// endpoint counts.
		meta := &pluginv1.RequestMeta{Protocol: c.protocol, ClientProtocol: "openai.chat", Endpoint: "/v1/chat/completions",
			UpstreamEndpoint: c.endpoint, Model: "models/m"}
		out, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{Account: acc, Meta: meta, Body: []byte(`{}`)})
		if want := "https://generativelanguage.googleapis.com" + c.path; err != nil || out.GetUrl() != want {
			t.Errorf("%s on %s: %s %v, want %s", c.protocol, c.endpoint, out.GetUrl(), err, want)
		}
	}
	// No upstream endpoint: the request's stream mode picks the method.
	meta := &pluginv1.RequestMeta{Protocol: ProtocolGenerate, Model: "m", Stream: true}
	out, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{Account: acc, Meta: meta, Body: []byte(`{}`)})
	if want := "https://generativelanguage.googleapis.com/v1beta/models/m:streamGenerateContent?alt=sse"; err != nil || out.GetUrl() != want {
		t.Errorf("stream without an endpoint: %s %v, want %s", out.GetUrl(), err, want)
	}
}

// The one test of gemini.generate goes to the endpoint the core names for
// it: streamed for a stream endpoint, in its version.
func TestTestFollowsEndpoint(t *testing.T) {
	p := standard.New(APIKey("apikey"))
	acc := &pluginv1.Account{Id: 1, Type: "apikey", CredentialsJson: `{"api_key":"AIza-0123456789"}`}
	for endpoint, path := range map[string]string{
		"":                           "/v1beta/models/gemini-2.5-flash-lite:generateContent",
		"stream_generate_content":    "/v1beta/models/gemini-2.5-flash-lite:streamGenerateContent?alt=sse",
		"stream_generate_content_v1": "/v1/models/gemini-2.5-flash-lite:streamGenerateContent?alt=sse",
		"generate_content_v1":        "/v1/models/gemini-2.5-flash-lite:generateContent",
	} {
		out, err := p.BuildTestRequest(context.Background(), &pluginv1.BuildTestRequestRequest{Account: acc,
			Protocols: []string{ProtocolGenerate}, Endpoints: []string{endpoint}})
		if want := "https://generativelanguage.googleapis.com" + path; err != nil || out.GetUrl() != want || out.GetUsageProtocol() != ProtocolGenerate {
			t.Errorf("test on %q: %s %s %v, want %s", endpoint, out.GetUrl(), out.GetUsageProtocol(), err, want)
		}
	}
}
