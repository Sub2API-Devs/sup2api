package gemini

import (
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
)

// Versions of the Gemini API (ai.google.dev/gemini-api/docs/api-versions):
// one protocol, v1 the stable one, v1beta with the experimental features.
const (
	VersionV1     = "v1"
	VersionV1Beta = "v1beta"
)

// endpoint is the gemini endpoint id names, the zero endpoint for "" and an
// id the platform does not have.
func endpoint(id string) manifest.Endpoint {
	e, _ := platforms.Endpoint(manifest.PlatformGemini, id)
	return e
}

// Version is the Gemini API version a request goes upstream on: that of
// its upstream endpoint (meta.upstream_endpoint, EndpointVersion). The core
// keeps a Gemini client's version and sends any other on v1beta. The SDK's
// own routes read r.Endpoint instead; this is a convenience for plugins
// that build their request from the meta themselves.
func Version(meta *pluginv1.RequestMeta) string {
	return EndpointVersion(meta.GetUpstreamEndpoint())
}

// EndpointVersion is the Gemini API version of the gemini endpoint id
// (CONTRACTS §156): v1 for an endpoint under /v1/, else v1beta (also for ""
// and an id the platform does not have).
func EndpointVersion(id string) string {
	if strings.HasPrefix(endpoint(id).Path, "/"+VersionV1+"/") {
		return VersionV1
	}
	return VersionV1Beta
}

// streams reports whether a request to the gemini endpoint id answers as a
// stream: the endpoint's request.stream (streamGenerateContent), or stream
// (what the request says, pluginsdk.RequestStream) when there is no
// endpoint to say it ("" from a core that names none, an unknown id).
func streams(id string, stream bool) bool {
	e, ok := platforms.Endpoint(manifest.PlatformGemini, id)
	if !ok {
		return stream
	}
	return e.Request.Stream
}

// GenerateMethod is the model method of gemini.generate on the gemini
// endpoint id, stream the request's own stream mode for an id that says
// none (streams): streamGenerateContent as server-sent events, the only
// stream format the core relays, for a stream, else generateContent.
func GenerateMethod(id string, stream bool) string {
	if streams(id, stream) {
		return "streamGenerateContent?alt=sse"
	}
	return "generateContent"
}
