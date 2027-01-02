package irconv

import (
	"context"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
)

// LibraryVersion is the version of this library: pluginsdk.SDKVersion, not the release tag.
const LibraryVersion = "0.2.0"

// Context is one conversion call: the request it belongs to and where it
// came in.
type Context struct {
	context.Context
	// Protocol is the protocol the side is called as.
	Protocol string
	// EndpointID is the endpoint of the request: the client's for an
	// Inbound, the upstream's for an Outbound.
	EndpointID string
	RequestID  string
	// PathParams are the client endpoint's path parameters (Inbound), such
	// as the model of a Gemini request ("model").
	PathParams map[string]string
	// Headers are the client headers the converter's manifest lets through
	// (Inbound).
	Headers map[string]string
	// IRVersion is the IR version negotiated for the call ("1.0"); empty
	// means this library's.
	IRVersion string
}

// Inbound is a protocol as the client's protocol.
type Inbound interface {
	// Parse reads a client request, with what it had to leave out. A
	// request that is not valid fails with *Reject.
	Parse(ctx *Context, body []byte) (*irv1.Request, []*irv1.Loss, error)
	// NewWriter starts writing one reply in the protocol.
	NewWriter(ctx *Context, open WriteOpen) (Writer, error)
}

// Outbound is a protocol as the upstream's protocol.
type Outbound interface {
	// Build writes the upstream request of req, which it leaves as it was.
	// A request the protocol cannot express fails with *Reject.
	Build(ctx *Context, req *irv1.Request, opt BuildOptions) (*Built, error)
	// NewReader starts reading one reply in the protocol.
	NewReader(ctx *Context, open ReadOpen) (Reader, error)
}

// Reader turns the bytes of an upstream reply into IR events, numbered
// from 1 without a gap. One Reader reads one reply.
type Reader interface {
	// Feed reads the next bytes of the reply, cut anywhere. chunk is only
	// valid during the call.
	Feed(chunk []byte) ([]*irv1.Event, error)
	// Close is called once when the upstream reply ended and gives what
	// was held: of a reply that is one JSON body, every event.
	Close() ([]*irv1.Event, error)
}

// LossReporter is implemented by a Reader or a Writer that could not carry
// all of a reply: after its Close it lists what was lost (paths starting
// with "response.").
type LossReporter interface {
	Losses() []*irv1.Loss
}

// MediaFetcher downloads an http(s) media URL for a build that must inline
// it and returns its MIME type and base64 data.
type MediaFetcher func(ctx context.Context, url string) (mime, b64 string, err error)

// Writer turns IR events into the bytes of a client reply. One Writer
// writes one reply.
type Writer interface {
	// Head is the status and content type of the reply.
	Head() WriteHead
	// Write writes the events one Feed (or Close) of a reader gave. They
	// come together: a protocol may write one chunk for them all. Writing
	// them one by one gives the same reply, cut differently.
	Write(events []*irv1.Event) ([]byte, error)
	// Close ends the reply. Bytes returned with an error are to be written
	// all the same.
	Close() ([]byte, error)
}

// WriteOpen opens the reply to one client request.
type WriteOpen struct {
	// Stream: the client asked for an event stream, else one body.
	Stream bool
	// Request is the client's request as the Inbound parsed it; the writer
	// reads what the reply depends on (the client's model, the options of
	// the reply). Nil writes a reply that depends on nothing: a converter
	// served to the host (ConverterService) gets none, only ClientModel.
	Request *irv1.Request
	// ClientModel is the model the client named: the model the reply
	// names. Empty leaves it to Request.
	ClientModel string
	// ClientTokens are the values the host computed for the first events
	// of this reply, by the value they stand for (a tool call id, a
	// signature): the writer puts the token where its protocol carries
	// that value. Every token also comes with the event that brings its
	// signature (BlockStart.client_token, Signature.client_token), which
	// is the only place for one of a streamed reply that comes later.
	ClientTokens map[string]string
}

// BuildOptions are the facts of the account and the route a build needs.
type BuildOptions struct {
	// NoSignatureReplay replays no reasoning signature: the retry after the
	// upstream rejected one.
	NoSignatureReplay bool
	// Options are the conversion options of the account type. The built-in
	// protocols have none.
	Options map[string]string
	// Fetch downloads media URLs for a built-in build; with nil, media that
	// needs a download is left out (a loss). A converter served to the host
	// has no network and gets none.
	Fetch MediaFetcher
	// DefaultMaxTokens gives the output limit of a request built for
	// Anthropic without one; nil or 0 uses the builder's fallback.
	DefaultMaxTokens func(model string) int
}

// Built is an upstream request.
type Built struct {
	Body []byte
	// PathSuffix is appended to the upstream endpoint's path. The built-in
	// protocols set neither it nor Headers: the path and the headers of
	// their requests are the account plugin's.
	PathSuffix string
	// Headers are request headers the build sets.
	Headers map[string]string
	// Losses are what the build left out of the request.
	Losses []*irv1.Loss
	// UpstreamStream: the upstream replies with an event stream.
	UpstreamStream bool

	// state is what the reader of the reply continues from the build of a
	// built-in protocol.
	state any
}

// ReadOpen opens the reply to one upstream request.
type ReadOpen struct {
	// Stream: the reply is an event stream, else one body.
	Stream bool
	// Status and Headers (lower-cased names) are the upstream's, 0 and nil
	// when the caller has none.
	Status  int
	Headers map[string]string
	// Built is the request the reply answers, when the reader runs in the
	// process that built it: a built-in reader then undoes what the build
	// did to the request (a custom tool sent as a function comes back as
	// the custom tool). Nil reads the reply as it is.
	Built *Built
}

// WriteHead is the head of a client reply.
type WriteHead struct {
	Status      int
	ContentType string
}

// Reject is the error of a request that is not valid in its protocol, or
// that the upstream's protocol cannot express at all: the client's to fix
// (400), whatever the account.
type Reject struct{ Reason string }

func (e *Reject) Error() string { return e.Reason }

// UpstreamError is the error of a reply that is an upstream's error, or
// that ended without a usable answer.
type UpstreamError struct {
	// Status is the HTTP status or the protocol's error code, 0 when
	// unknown.
	Status  int
	Type    string
	Message string
	// Code is the upstream's error code when it is a word of its own (an
	// OpenAI error code).
	Code string
	// Retryable: the upstream ended the reply without a usable answer (an
	// empty reply, a cut stream); another attempt may succeed.
	Retryable bool
}

func (e *UpstreamError) Error() string { return e.Message }
