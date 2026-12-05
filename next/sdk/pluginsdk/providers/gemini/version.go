package gemini

import (
	"slices"
	"strings"
	"sync"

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

// platformID is the built-in gemini platform (sdk/platforms/gemini.json).
const platformID = "gemini"

// platform is the built-in gemini platform, decoded once: platforms.Endpoint
// decodes every built-in platform on each call, too much for each request.
var platform = sync.OnceValue(func() manifest.Platform {
	all := platforms.Builtin()
	return all[slices.IndexFunc(all, func(p manifest.Platform) bool { return p.ID == platformID })]
})

// endpoint is the gemini endpoint id names, the zero endpoint for "" and an
// id the platform does not have.
func endpoint(id string) manifest.Endpoint {
	p := platform()
	e, _ := p.Endpoint(id)
	return e
}

// Version is the Gemini API version a request goes upstream on: that of
// its upstream endpoint (meta.upstream_endpoint, EndpointVersion). The core
// keeps a Gemini client's version and sends any other on v1beta.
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

// Streams reports whether the gemini endpoint id answers as a stream (its
// request.stream: streamGenerateContent).
func Streams(id string) bool { return endpoint(id).Request.Stream }

// GenerateMethod is the model method of gemini.generate on the gemini
// endpoint id: streamGenerateContent as server-sent events, the only
// stream format the core relays, on a stream endpoint, else
// generateContent.
func GenerateMethod(id string) string {
	if Streams(id) {
		return "streamGenerateContent?alt=sse"
	}
	return "generateContent"
}
