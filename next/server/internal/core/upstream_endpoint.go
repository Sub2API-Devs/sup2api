package core

import (
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// One protocol may have several endpoints (CONTRACTS §156): the generations
// and edits of openai.images, the two stream modes and two API versions of
// gemini.generate. The protocol is what an administrator binds and what
// converts; the endpoint is what a request is parsed by, goes upstream on
// (RequestMeta.upstream_endpoint) and is answered by. The core decides the
// upstream endpoint here, for every account type alike.

// EndpointTarget is an endpoint of an account type a request goes upstream
// on.
type EndpointTarget struct {
	Platform   manifest.AccountPlatform // the type's entry for the endpoint's platform
	Definition *manifest.Platform       // the endpoint's platform; shared, read only
	Endpoint   manifest.Endpoint
	// Form: the endpoint is the form partner (manifest.Endpoint.FormOf) of
	// one that answers the request's stream mode. It takes the same request
	// and answers in the other mode, which the gateway reshapes into the
	// client's (a form conversion).
	Form bool
}

// ClientRequest is what decides the upstream endpoint of a request: the
// endpoint it came to, of platform Platform, and whether it streams.
type ClientRequest struct {
	Platform *manifest.Platform
	Endpoint manifest.Endpoint
	Stream   bool
}

// ServesEndpoint reports whether account type b serves client endpoint ep
// of platform def without converting its protocol, and on which endpoint:
// ep itself when b declares it, else its form partner when b declares that
// and the gateway reshapes ep's answers (AnswersInForm). Two endpoints of a
// protocol that are not form partners never stand in for each other:
// image generations do not serve image edits, Gemini v1 does not serve
// v1beta. Without a platform (def nil) b serves nothing.
func ServesEndpoint(b AccountTypeBinding, def *manifest.Platform, ep manifest.Endpoint) (EndpointTarget, bool) {
	if def == nil {
		return EndpointTarget{}, false
	}
	ap, ok := b.Supports(def.ID)
	if !ok {
		return EndpointTarget{}, false
	}
	t := EndpointTarget{Platform: ap, Definition: def, Endpoint: ep}
	if ap.SupportsEndpoint(ep.ID) {
		return t, true
	}
	partner, ok := def.FormPartner(ep)
	if !ok || !AnswersInForm(ep) || !ap.SupportsEndpoint(partner.ID) {
		return EndpointTarget{}, false
	}
	t.Endpoint, t.Form = partner, true
	return t, true
}

// UpstreamEndpoint is the endpoint of account type b request r goes
// upstream on with protocol upstream. Without a protocol conversion it is
// the one ServesEndpoint finds. With one it is an endpoint of upstream that
// b declares and that may receive a converted request, the first that
// answers r's stream mode, else the first whose form partner does (a form
// conversion after the protocol conversion); of those, one of the client
// endpoint's API version (first path segment) comes first when the two
// protocols share a platform. A converted request from another platform so
// goes to the first version the platform lists (Gemini v1beta). A request
// without a platform (r.Platform nil) has no endpoint of its own protocol.
func UpstreamEndpoint(g Generation, b AccountTypeBinding, r ClientRequest, upstream string) (EndpointTarget, bool) {
	if upstream == r.Endpoint.Protocol {
		return ServesEndpoint(b, r.Platform, r.Endpoint)
	}
	pb, ok := g.PlatformForProtocol(upstream)
	if !ok {
		return EndpointTarget{}, false
	}
	ap, ok := b.Supports(pb.Platform.ID)
	if !ok {
		return EndpointTarget{}, false
	}
	best, top := EndpointTarget{}, 0
	for _, ep := range pb.Platform.Endpoints {
		if ep.Protocol != upstream || !ap.SupportsEndpoint(ep.ID) || !convertible(ep) {
			continue
		}
		form, fits := r.Fits(ap, &pb.Platform, ep)
		if score := r.score(&pb.Platform, ep, form, fits); score > top {
			best, top = EndpointTarget{Platform: ap, Definition: &pb.Platform, Endpoint: ep, Form: form}, score
		}
	}
	return best, top > 0
}

// score orders the endpoints UpstreamEndpoint chooses from, 0 for one it
// cannot use: answering r's stream mode over a form conversion, then the
// client's API version when def is the client endpoint's platform.
func (r ClientRequest) score(def *manifest.Platform, ep manifest.Endpoint, form, fits bool) int {
	if !fits {
		return 0
	}
	score := 4
	if form {
		score = 2
	}
	if r.Platform != nil && r.Platform.ID == def.ID && apiVersion(ep.Path) == apiVersion(r.Endpoint.Path) {
		score++
	}
	return score
}

// Fits reports whether endpoint ep of platform def, which an account type
// declares with entry ap, can take request r converted to its protocol: it
// answers r's stream mode, or (form) its form partner does and the gateway
// reshapes the answer into r's (AnswersInForm). A WebSocket turn is served
// as a stream.
func (r ClientRequest) Fits(ap manifest.AccountPlatform, def *manifest.Platform, ep manifest.Endpoint) (form, ok bool) {
	stream := r.Stream || r.Endpoint.WebSocket()
	if answersMode(ap, ep, stream) {
		return false, true
	}
	partner, ok := def.FormPartner(ep)
	form = ok && AnswersInForm(r.Endpoint) && answersMode(ap, partner, stream)
	return form, form
}

// answersMode reports whether ep answers a request of the stream mode as
// it is: with an event stream for a stream; for a non-streaming request
// with JSON when it does not always stream, or as an endpoint the type
// declares streamOnly, whose stream the gateway collects (CONTRACTS §83.1).
func answersMode(ap manifest.AccountPlatform, ep manifest.Endpoint, stream bool) bool {
	if stream {
		return ep.Response.Stream == "sse"
	}
	return !ep.Request.Stream && ep.Response.NonStream == "json" || ap.StreamsOnly(ep.Protocol)
}

// AnswersInForm reports whether the gateway gives the answers to client
// endpoint ep the client's stream mode, reshaping one of the other mode:
// not a WebSocket turn's, not a task submission's (whose answer is the
// task).
func AnswersInForm(ep manifest.Endpoint) bool { return !ep.WebSocket() && !ep.TaskSubmit() }

// apiVersion is the API version of an endpoint path, its first segment
// ("v1beta" of /v1beta/models/:model:generateContent).
// same as manifest.APIVersion
func apiVersion(path string) string {
	seg, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	return seg
}
