package canon

import "github.com/Sub2API-Devs/sup2api/next/sdk/platforms"

// A protocol may have several endpoints (CONTRACTS §156): what a request
// asks and how its reply is written then follow the endpoint, the one the
// request came to (ParseInput.EndpointID, WriteOpen.EndpointID) or goes to
// (BuildOptions.EndpointID), not the protocol.

// EndpointImagesEdits is the endpoint of openai.images that edits images;
// a request to any other endpoint of the protocol generates them.
const EndpointImagesEdits = "images_edits"

// endpointKey names an endpoint of a built-in platform with its protocol.
type endpointKey struct{ protocol, id string }

// fixedStreams are the stream modes (request.stream) of the built-in
// endpoints whose requests do not say whether they stream (no
// request.streamPath): gemini.generate's generateContent and
// streamGenerateContent.
var fixedStreams = func() map[endpointKey]bool {
	out := map[endpointKey]bool{}
	for _, p := range platforms.Builtin() {
		for _, e := range p.Endpoints {
			if e.Request.StreamPath == "" {
				out[endpointKey{e.Protocol, e.ID}] = e.Request.Stream
			}
		}
	}
	return out
}()

// EndpointStream reports whether a request of a protocol to an endpoint
// streams: as the built-in endpoint says, when its requests do not say
// it, else stream (what the request says). An endpoint the built-in
// platforms do not have for the protocol says nothing.
func EndpointStream(protocol, endpointID string, stream bool) bool {
	if s, ok := fixedStreams[endpointKey{protocol, endpointID}]; ok {
		return s
	}
	return stream
}
