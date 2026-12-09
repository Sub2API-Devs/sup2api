package canon

import (
	"context"
	"net/http"
)

// A protocol converts through its two sides (ARCHITECTURE 6.6): as the
// client's protocol it is an Inbound, as the upstream's an Outbound. A
// request goes Inbound.Parse -> Request -> Outbound.Build, the reply
// Outbound's Reader -> IR events -> Inbound's Writer. The sides of two
// protocols meet in the IR only, so any Inbound works with any Outbound,
// whoever provides them (Registry).

// Inbound is a protocol as the client's protocol.
type Inbound interface {
	// Parse reads a client request, with what it had to leave out. A
	// request that is not valid fails with *RequestError.
	Parse(ctx context.Context, in ParseInput) (*Request, []Loss, error)
	// NewWriter starts writing one reply in the protocol.
	NewWriter(open WriteOpen) (Writer, error)
}

// Outbound is a protocol as the upstream's protocol.
type Outbound interface {
	// Build writes the upstream request of req and leaves req as it was: a
	// request parsed once is built for every account it is tried on. A
	// request the protocol cannot express fails with *RequestError.
	Build(ctx context.Context, req *Request, opt BuildOptions) (*Built, error)
	// NewReader starts reading one reply in the protocol.
	NewReader(open ReadOpen) (Reader, error)
}

// ParamModel is the path parameter naming the model, for a protocol whose
// requests carry it in the path (Gemini).
const ParamModel = "model"

// ParseInput is a client request.
type ParseInput struct {
	Body []byte
	// EndpointID is the client endpoint the request came to.
	EndpointID string
	// PathParams are the endpoint's path parameters (ParamModel).
	PathParams map[string]string
	// Headers are the client headers the endpoint's manifest lets through.
	Headers http.Header
	// Signature reads the signature values the client sent back
	// (SignatureCodec); nil takes them as they are.
	Signature SignatureCodec
}

// BuildOptions are the facts of the account and the route a build needs.
type BuildOptions struct {
	// EndpointID is the upstream endpoint the request goes to.
	EndpointID string
	// UpstreamModel is the model the request goes upstream with: the
	// client's after the account's model mapping (CONTRACTS §18). Builders
	// whose output depends on the upstream model's generation read it;
	// empty means the client's model.
	UpstreamModel string
	// SignatureBinding is the gts1 binding (package gts1) of the Gemini
	// account the request goes to, empty for any other upstream
	// (CONVERT-MATRIX §9.10): the request replays the signatures issued
	// under it, and the reply's are issued under it.
	SignatureBinding string
	// NoSignatureReplay replays no signature: the retry after Gemini
	// rejected one. Replies still carry the new ones.
	NoSignatureReplay bool
	// Options are the conversion options the account type sets for the
	// client's protocol (manifest conversionOptions). The built-in
	// protocols read none; a plugin's converter is handed them.
	Options map[string]string
	// Fetch downloads media URLs; with nil, media that needs a download is
	// left out (a loss).
	Fetch MediaFetcher
	// ClaudeDefaultMaxTokens gives max_tokens for a request built for
	// Anthropic without an output limit (CONVERT-MATRIX §9.4); 0 or nil
	// uses the builder's fallback.
	ClaudeDefaultMaxTokens func(model string) int
}

// Built is an upstream request.
type Built struct {
	Body []byte
	// Losses are what the build left out of the request.
	Losses []Loss
	// EndpointID is the upstream endpoint the request was built for
	// (BuildOptions.EndpointID): a reader of the reply that calls out (a
	// plugin's converter) tells it what it reads.
	EndpointID string

	// What the reader of the reply undoes or continues (ReadOpen.Built).
	customTools map[string]bool
	// toolNames are the client's tool names by the upstream's, for the
	// tools renamed for the upstream (tool_names.go).
	toolNames map[string]string
	binding   string
}

// Binding is the signature binding of the account b was built for.
func (b *Built) Binding() string { return b.binding }

// SignedBy returns b as built for the account of another signature
// binding: the reply's signatures are issued under it.
func (b *Built) SignedBy(binding string) *Built {
	if b.binding == binding {
		return b
	}
	out := *b
	out.binding = binding
	return &out
}

// ReadOpen opens the reply to one upstream request.
type ReadOpen struct {
	// Ctx is the context of the request the reply answers, for a reader
	// that calls out (a plugin's converter): it ends the reader's work when
	// it ends. The built-in readers do not look at it; nil is no context.
	Ctx context.Context
	// Stream: the reply is an event stream, else one JSON body.
	Stream bool
	// Status is the HTTP status of an error answer (not 2xx), else 0: the
	// body is then the protocol's error, whatever Stream says, and the
	// reader gives it as one DeltaError with that status.
	Status int
	// Built is the request the reply answers.
	Built *Built
}

// Verbatim is implemented by the Reader of a protocol whose event stream
// ends with the reply as the protocol answers it without streaming (the
// response object of a Responses terminal event). Collecting the stream of
// an upstream that only streams (CONTRACTS §83) then loses nothing.
type Verbatim interface {
	// Reply is that reply once the stream gave it, nil before and when it
	// ended without one.
	Reply() []byte
}

// WriteOpen opens the reply to one client request.
type WriteOpen struct {
	// Ctx is the context of the request, as in ReadOpen.
	Ctx context.Context
	// Stream: the client asked for an event stream, else one JSON body.
	Stream bool
	// EndpointID is the client endpoint the request came to: a protocol of
	// several endpoints answers each its own way (openai.images).
	EndpointID string
	// Request is the client's request, as its Inbound parsed it.
	Request *Request
	// Signature carries the reply's signatures through the client
	// (SignatureCodec); nil carries none.
	Signature SignatureCodec
	// InputEstimate estimates the input tokens of Request, for a stream
	// whose protocol states them in its opening event before the upstream
	// has told its usage (Anthropic's message_start, D23). It is called at
	// most once, only then; nil or a result of 0 or less leaves 0. The
	// estimate is shown to the client only: the final usage of the reply
	// (message_delta) is the upstream's, and what the gateway bills.
	InputEstimate func() int64
}

// Reader turns the bytes of an upstream reply into IR events (Delta). It
// emits DeltaUsage as soon as usage is known and DeltaFinish only at the
// protocol's end point (CONVERT-MATRIX §3.1). One Reader reads one reply; it
// may be a LossReporter for what the IR cannot hold.
type Reader interface {
	// Feed reads the next bytes of the reply, cut anywhere. chunk is only
	// valid during the call.
	Feed(chunk []byte) ([]Delta, error)
	// Close is called once when the upstream reply ended and gives what
	// was held: of a JSON body, every event.
	Close() ([]Delta, error)
}

// Writer turns IR events into the bytes of a client reply. It writes the
// terminal event at DeltaFinish and drops later events; DeltaError is
// written as the protocol's error and ends the reply. One Writer writes one
// reply; it may be a LossReporter for what the protocol cannot hold.
type Writer interface {
	// Head is the status and content type of the reply.
	Head() WriteHead
	// Write writes the events one Feed (or Close) of the reader gave. They
	// come together: a protocol may write one chunk for them all (Gemini).
	Write(events []Delta) ([]byte, error)
	// Close ends the reply. Without a prior DeltaFinish or DeltaError that
	// is a conversion failure: the client sees a cut reply. Bytes returned
	// with an error are to be written all the same.
	Close() ([]byte, error)
}

// WriteHead is the head of a client reply.
type WriteHead struct {
	Status      int
	ContentType string
}
