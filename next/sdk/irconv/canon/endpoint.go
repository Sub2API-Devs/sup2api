package canon

import "github.com/Sub2API-Devs/sup2api/next/sdk/platforms"

// A protocol may have several endpoints (CONTRACTS §156): what a request
// asks and how its reply is written then follow the endpoint, the one the
// request came to (ParseInput.EndpointID, WriteOpen.EndpointID) or goes to
// (BuildOptions.EndpointID), not the protocol.

// EndpointImagesEdits is the endpoint of openai.images that edits images;
// a request to any other endpoint of the protocol generates them.
const EndpointImagesEdits = "images_edits"

// EndpointStream reports whether a request of a protocol to an endpoint
// streams: as the built-in endpoint says, when its requests do not say
// it (no request.streamPath: gemini.generate's generateContent and
// streamGenerateContent), else stream (what the request says). An endpoint
// the built-in platforms do not have for the protocol says nothing.
func EndpointStream(protocol, endpointID string, stream bool) bool {
	e, ok := platforms.Endpoint(PlatformOf(protocol), endpointID)
	if !ok || e.Protocol != protocol || e.Request.StreamPath != "" {
		return stream
	}
	return e.Request.Stream
}
