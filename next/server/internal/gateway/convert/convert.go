// Package convert is the core's side of protocol conversion (ARCHITECTURE
// 6.6). A converter lets a client endpoint speaking protocol P be served by
// an account type whose upstream speaks protocol Q: the gateway converts
// the request body P→Q before the account type's plugin builds the upstream
// request, and converts the upstream response (JSON or SSE) Q→P on the way
// back.
//
// Converters never apply a policy: each client request member is mapped,
// left out as a Loss of some category, or rejected with RequestError when
// the request cannot be expressed at all; the gateway decides per account
// whether the losses are acceptable (docs/CONVERT-MATRIX.md §2).
//
// A protocol converts through its two sides: its Inbound parses a client's
// request into the IR and writes the reply from it, its Outbound builds an
// upstream's request from the IR and reads the reply into it. The IR, the
// interfaces of the sides and the built-in protocols are the SDK's
// conversion library (sdk/irconv/canon), which plugins use too. What stays
// here is what only the core has: the Registry of the sides by protocol
// (a client protocol with an inbound side converts to any upstream
// protocol with an outbound side, never through a third), the signature
// encoding that holds the deployment's key (gts1, given to the sides as a
// canon.SignatureCodec), and the transition converters of the pairs that
// do not go through the IR yet.
package convert

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

// The IR, the built-in protocols and the interfaces of a protocol's two
// sides are the SDK's (sdk/irconv/canon), which plugins build converters
// with too; the names the gateway uses are these.
type (
	// Event is one server-sent event.
	Event = canon.Event
	// Loss is one member of a request or response a conversion left out
	// or altered while keeping the result valid (CONVERT-MATRIX §2.2).
	Loss = canon.Loss
	// LossCategory classifies a Loss for the conversion loss policies
	// (CONVERT-MATRIX §2.3).
	LossCategory = canon.LossCategory
	// MediaFetcher downloads a media URL for a build that must inline it.
	MediaFetcher = canon.MediaFetcher
	// RequestError rejects a request the conversion cannot express at all.
	RequestError = canon.RequestError
	// UpstreamError is an upstream's error as the IR holds it.
	UpstreamError = canon.UpstreamError
	// RetryableError is an upstream reply that failed before any content.
	RetryableError = canon.RetryableError
	// StreamError is a stream that ended with an error event.
	StreamError = canon.StreamError

	Inbound      = canon.Inbound
	Outbound     = canon.Outbound
	Reader       = canon.Reader
	Writer       = canon.Writer
	Request      = canon.Request
	Built        = canon.Built
	ParseInput   = canon.ParseInput
	BuildOptions = canon.BuildOptions
	ReadOpen     = canon.ReadOpen
	WriteOpen    = canon.WriteOpen
	WriteHead    = canon.WriteHead
	// Delta is one event of a reply in the IR.
	Delta = canon.Delta
	// Verbatim is a Reader that keeps the reply its stream ends with.
	Verbatim = canon.Verbatim
	// Counted is what a request holds for an estimate of its tokens.
	Counted = canon.Counted
)

const (
	LossTool      = canon.LossTool
	LossReasoning = canon.LossReasoning
	LossImage     = canon.LossImage
	LossOther     = canon.LossOther

	DeltaBlockStart = canon.DeltaBlockStart
	DeltaFinish     = canon.DeltaFinish
	DeltaError      = canon.DeltaError
)

// ErrorAnswer reads the body of an upstream answer with an HTTP error
// status as the error it is.
func ErrorAnswer(status int, body []byte) *UpstreamError { return canon.ErrorAnswer(status, body) }

// AppendSSE appends ev in wire format.
func AppendSSE(dst []byte, ev Event) []byte { return canon.AppendSSE(dst, ev) }

// MediaTypeByExtension is the media type a URL path's extension names.
func MediaTypeByExtension(urlPath string) string { return canon.MediaTypeByExtension(urlPath) }

// Grade is the quality of serving a client protocol with an upstream
// protocol; lower is better. Converters report good, fair or discouraged;
// native and local only label gateway routes.
type Grade int8

const (
	GradeNative      Grade = 0 // no conversion (routes only)
	GradeGood        Grade = 1
	GradeFair        Grade = 2
	GradeDiscouraged Grade = 3 // no built-in converter reports it
	GradeLocal       Grade = 9 // count_tokens estimated by the core (routes only)
)

// String returns native, good, fair, discouraged or local.
func (g Grade) String() string {
	switch g {
	case GradeNative:
		return "native"
	case GradeGood:
		return "good"
	case GradeFair:
		return "fair"
	case GradeDiscouraged:
		return "discouraged"
	case GradeLocal:
		return "local"
	}
	return fmt.Sprintf("grade(%d)", int8(g))
}

// converted reports whether a converter may report g.
func (g Grade) converted() bool { return g >= GradeGood && g <= GradeDiscouraged }

// losses collects the Loss entries of a transition converter. The zero
// value is ready to use.
type losses struct{ list []Loss }

func (l *losses) add(category LossCategory, path string) {
	l.list = append(l.list, Loss{Category: category, Path: path})
}

// sorted returns the entries ordered by path and category, without
// duplicates.
func (l *losses) sorted() []Loss { return canon.SortLosses(l.list) }

// Options are the request facts a conversion needs beyond the body.
type Options struct {
	Ctx context.Context
	// Model is the client model (from the body, or the path for Gemini).
	Model string
	// UpstreamModel is the model the request goes upstream with: Model after
	// the account's model mapping (CONTRACTS §18). Builders whose output
	// depends on the upstream model's generation (Gemini thinkingConfig,
	// media in function responses) read it; empty means Model.
	UpstreamModel string
	// Headers are the client's request headers, and ClientEndpoint and
	// UpstreamEndpoint the ids of the endpoint the request came to and of
	// the one it goes to: what a plugin's converter is told (it sees the
	// headers its manifest lists, passHeaders).
	Headers                          http.Header
	ClientEndpoint, UpstreamEndpoint string
	// ConversionOptions are the options the account type sets for the
	// client's protocol (manifest conversionOptions), for a plugin's
	// outbound side.
	ConversionOptions map[string]string
	// Fetch downloads media URLs; with nil, media that needs a download is
	// left out (a loss).
	Fetch MediaFetcher
	// ClaudeDefaultMaxTokens gives max_tokens for a request converted to
	// Anthropic without an output limit (the gateway's claude_max_tokens
	// rule, CONVERT-MATRIX §9.4); 0 or nil uses the converter's fallback.
	ClaudeDefaultMaxTokens func(model string) int
	// AdaptModel is the model the account type names for the conversion of
	// the client protocol (manifest.AccountType.ConversionOptions, option
	// "model"): the chat model an image request is generated with
	// (CONTRACTS §121.3).
	AdaptModel string
	// SignatureBinding is the gts1 binding (package gts1) of the Gemini
	// account the request goes to, empty for any other upstream
	// (CONVERT-MATRIX §9.10). An Anthropic client's reply carries the
	// account's thought signatures under it, and its request replays the
	// signatures issued under it.
	SignatureBinding string
	// NoSignatureReplay replays no signature: the retry after Gemini
	// rejected one. Replies still carry the new ones.
	NoSignatureReplay bool
	// SessionKey is the session value the matched sticky rule took from the
	// client's request, as it was taken; empty when no rule took one. It
	// becomes the request's cache key unless the client gave one
	// (canon.Request.SetSessionCacheKey).
	SessionKey string
	// InputEstimate estimates the input tokens of the parsed request, for
	// a converted stream that states them before the upstream has told its
	// usage (WriteOpen.InputEstimate, D23); 0 when it cannot. nil
	// estimates nothing. It is never billed.
	InputEstimate func(ctx context.Context, req *Request) int64
}

// Converter converts between a client protocol (From) and an upstream
// protocol (To). It is what the gateway drives: the two sides of a pair as
// one (pairConverter), or a transition converter that does not go through
// the IR (Unit.Legacy). Registry entries are stateless and safe for
// concurrent use;
// Prepare returns a converter bound to one request, and per-stream state
// lives in the StreamConverter returned by NewStream.
type Converter interface {
	// From is the client endpoint protocol, e.g. "anthropic.messages".
	From() string
	// To is the upstream protocol, e.g. "openai.chat".
	To() string
	// Grade is GradeGood, GradeFair or GradeDiscouraged.
	Grade() Grade
	// Prepare converts a client request body (From) to an upstream request
	// body (To) and returns a converter bound to this request (the response
	// format may depend on it). The bound converter has the same From and
	// To; it is unusable when err is non-nil.
	Prepare(body []byte, opt Options) (Converter, []byte, error)
	// Response converts a complete non-stream upstream response body (To)
	// to the client format (From). Called on a bound converter only.
	Response(body []byte) ([]byte, error)
	// NewStream starts converting one upstream event stream, with state
	// independent of other calls. Called on a bound converter only.
	NewStream() StreamConverter
}

// StreamConverter converts one upstream SSE stream event by event. It may
// emit zero or more client events per upstream event and hold state between
// events (e.g. to synthesize start/stop events).
type StreamConverter interface {
	// Event converts one upstream event. ev.Data is only valid during the
	// call; copy it to keep it.
	Event(ev Event) ([]Event, error)
	// Flush is called once when the upstream stream ended (normally or
	// not) and returns any trailing client events.
	Flush() ([]Event, error)
}

// Replier is implemented by a bound converter that goes through the IR:
// Reply starts the Reader of the upstream's protocol and the Writer of the
// client's for one reply, for the gateway to drive (the reply pipeline,
// ARCHITECTURE 6.6). ctx is the context of the upstream exchange the reply
// is of, not the client's: a plugin's side works under it, so a reply read
// on after the client left is still converted, and what the two hold is
// released when it ends. nil is the context of the request. status is the
// HTTP status of an upstream error answer, else 0 (ReadOpen.Status). A
// transition converter is none: its replies go through Response and
// NewStream.
type Replier interface {
	Reply(ctx context.Context, stream bool, status int) (Reader, Writer, error)
}

// LossReporter is implemented by a bound converter. After Prepare it lists
// the request losses; after Response or a stream's Flush it also lists the
// response losses (paths starting with "response."). Sorted, without
// duplicates.
type LossReporter interface {
	Losses() []Loss
}

// OptionRequirer is implemented by a converter that cannot work without
// some conversion options of the account type
// (manifest.ConversionOptionNames): Requires names them. An account type
// that does not set them for the client protocol is not served through the
// converter (core.BestConvertTarget).
type OptionRequirer interface {
	Requires() []string
}

// ModelLocator is implemented by a converter whose upstream request carries
// the client's model elsewhere than the upstream endpoint's model path:
// ModelPath is its body path, where the gateway writes the account's
// mapping (CONTRACTS §121.4).
type ModelLocator interface {
	ModelPath() string
}

// ResponseModelLocator is implemented by a converter whose upstream
// response names the model that served the client's model elsewhere than
// the upstream endpoint's usage rules read it: the paths in a JSON
// response and in an SSE event, which replace the rules' model paths
// (the upstream model recorded, never a price; CONTRACTS §121.4).
type ResponseModelLocator interface {
	ResponseModelPaths() (json, sse string)
}

// Losses returns the losses of a bound converter, a Reader or a Writer, nil
// when it reports none.
func Losses(c any) []Loss {
	if r, ok := c.(LossReporter); ok {
		return r.Losses()
	}
	return nil
}

// WriteAll writes the last events of a reply and ends it: what the Write
// gave, then what the Close gave. A writer of one body may give it at
// either step (a plugin's writes it with the finish), so neither is
// dropped. Bytes Close returns with an error are kept, as Close asks.
func WriteAll(w Writer, ds []Delta) ([]byte, error) {
	out, err := w.Write(ds)
	if err != nil {
		return nil, err
	}
	end, err := w.Close()
	return append(out, end...), err
}

// CountReply is the reply of a count_tokens request in the IR: n input
// tokens, counted only (Usage.CountOnly).
func CountReply(n int64) []Delta {
	return []Delta{
		{Op: canon.DeltaStart, Start: &canon.Msg{}},
		{Op: canon.DeltaUsage, Usage: &canon.Usage{Set: true, Input: n, CountOnly: true}},
		{Op: canon.DeltaFinish, Finish: &canon.Finish{Reason: canon.FinishStop}},
	}
}

// Hops returns the protocols a converter passes through, client first:
// its two, a conversion has no protocol in between.
func Hops(c Converter) []string { return []string{c.From(), c.To()} }

// The protocols the transition converters convert between.
const (
	protocolChat      = canon.ProtocolChat
	protocolResponses = canon.ProtocolResponses
)
