package canon

import (
	"slices"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
)

// A protocol may have several endpoints (CONTRACTS §156): what a request
// asks and how its reply is written then follow the endpoint, the one the
// request came to (ParseInput.EndpointID, WriteOpen.EndpointID) or goes to
// (BuildOptions.EndpointID), not the protocol.

// ImagesEventPrefix is the prefix of the stream event names of an
// openai.images reply to the client endpoint: image_edit. for the edits
// endpoint (platforms.EndpointImagesEdits), image_generation. for any other,
// whose requests generate images.
func ImagesEventPrefix(endpointID string) string {
	if endpointID == platforms.EndpointImagesEdits {
		return "image_edit."
	}
	return "image_generation."
}

// EndpointStream reports whether a request of a protocol to an endpoint
// streams: as the built-in endpoint says, when its requests do not say
// it (no request.streamPath: gemini.generate's generateContent and
// streamGenerateContent), else stream (what the request says). An endpoint
// the built-in platforms do not have for the protocol ("" included) says
// nothing.
//
// Both sides fall back on what the request says: a build on the parsed
// request's Stream, a parse on its body. A Gemini body has no stream
// member, so a gemini.generate request parsed without its endpoint is
// whole (stream false), and a build of it then stays whole too.
func EndpointStream(protocol, endpointID string, stream bool) bool {
	e, ok := platforms.Endpoint(PlatformOf(protocol), endpointID)
	if !ok || e.Protocol != protocol || e.Request.StreamPath != "" {
		return stream
	}
	return e.Request.Stream
}

// FirstEndpoint is the id of the first built-in endpoint of protocol that
// a request in the stream mode goes to (EndpointStream): generate_content
// or stream_generate_content of gemini.generate, the first endpoint of a
// protocol whose requests say it; "" when none takes the mode.
func FirstEndpoint(protocol string, stream bool) string {
	for _, p := range platforms.Builtin() {
		i := slices.IndexFunc(p.Endpoints, func(e manifest.Endpoint) bool {
			return e.Protocol == protocol && EndpointStream(protocol, e.ID, stream) == stream
		})
		if i >= 0 {
			return p.Endpoints[i].ID
		}
	}
	return ""
}
