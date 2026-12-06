package bedrock

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/awseventstream"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// maxErrorBody bounds what is read of an upstream error answer.
const maxErrorBody = 64 << 10

// exceptionStatus is the HTTP status of the exceptions a streamed
// InvokeModel answer can carry in its event stream, by their type without
// the "Exception" suffix, lower-cased (AWS API reference,
// InvokeModelWithResponseStream, ResponseStream).
var exceptionStatus = map[string]int{
	"validation":         http.StatusBadRequest,
	"modeltimeout":       http.StatusRequestTimeout,
	"modelstreamerror":   http.StatusFailedDependency,
	"throttling":         http.StatusTooManyRequests,
	"internalserver":     http.StatusInternalServerError,
	"serviceunavailable": http.StatusServiceUnavailable,
}

// Answer implements pluginsdk.Answerer: the answer of InvokeModel, or of
// Converse for a model reached through it (answerConverse), as an answer
// of the messages protocol. Of InvokeModel: A streamed answer is an AWS event
// stream of chunk events, decoded here into the model's own server-sent
// events (awseventstream.ChunkSSEReader), byte for byte what the model
// wrote; any other answer is the model's JSON as it is. A failure before
// anything was committed is classified by the rules of ClassifyError, so
// that the host moves to another account.
func (p *Plugin) Answer(ctx context.Context, in *pluginv1.ExecuteRequest, up *pluginsdk.UpstreamResponse, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
	switch {
	case up.Status/100 != 2:
		body, _ := io.ReadAll(io.LimitReader(up.Body, maxErrorBody))
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, p.failed(in, failure{status: up.Status, headers: firstValues(up.Header), body: body})
	}
	stream := in.GetMeta().GetStream() && eventStream(up.Header)
	// The request was built for the same id, so target cannot fail here.
	if _, id, err := target(in); err == nil && usesConverse(id) {
		return p.answerConverse(ctx, in, up.Body, stream, w)
	}
	if stream {
		return p.answerStream(ctx, in, awseventstream.NewChunkSSEReader(up.Body), w)
	}
	doc, err := p.readBody(ctx, in, up.Body)
	if err != nil {
		return nil, err
	}
	return answerDocument(doc, contentJSON, w)
}

// answerConverse writes the answer of Converse or ConverseStream as the
// messages answer of the SDK's writer: a stream event by event, a body
// once it is whole, in the form the client asked for.
func (p *Plugin) answerConverse(ctx context.Context, in *pluginv1.ExecuteRequest, body io.Reader, stream bool, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
	writer, err := messages.NewWriter(conversion(ctx, in), irconv.WriteOpen{Stream: in.GetMeta().GetStream(), ClientModel: pluginsdk.RequestModel(in)})
	if err != nil {
		return nil, err
	}
	if stream {
		return p.answerStream(ctx, in, newConverseSSE(body, replyID(in), writer), w)
	}
	doc, err := p.readBody(ctx, in, body)
	if err != nil {
		return nil, err
	}
	out, head, err := converseBodyAnswer(doc, replyID(in), writer)
	if err != nil {
		return nil, p.failed(in, failure{transport: "the upstream's answer is not a Converse answer: " + err.Error()})
	}
	return answerDocument(out, head.ContentType, w)
}

// eventStream reports an answer in the AWS event stream framing.
func eventStream(h http.Header) bool {
	ct, _, _ := mime.ParseMediaType(h.Get("Content-Type"))
	return ct == awseventstream.ContentType
}

// answerStream writes a streamed answer. Nothing is committed before the
// first content event (pluginsdk.HoldUntilContent): an answer that begins
// with an exception, or is cut before it, fails the attempt instead. sse
// is the answer as the events of a messages stream.
func (p *Plugin) answerStream(ctx context.Context, in *pluginv1.ExecuteRequest, sse io.Reader, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
	hold := pluginsdk.HoldUntilContent(ProtocolMessages, w)
	_, err := io.Copy(hold, sse)
	if e := hold.Err(); e != nil {
		return nil, p.failed(in, exception(e))
	}
	switch {
	case err == nil:
		return &pluginsdk.AnswerDone{}, hold.Close()
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case !w.Committed():
		return nil, p.failed(in, failure{transport: err.Error()})
	}
	// The client has part of an answer: all it can be told is the
	// protocol's error event.
	_, err = w.Write(errorEvent("upstream stream interrupted: " + err.Error()))
	return &pluginsdk.AnswerDone{}, err
}

// replyID is the id of the messages answer to an attempt through Converse.
func replyID(in *pluginv1.ExecuteRequest) string {
	return cmp.Or(in.GetMeta().GetRequestId(), "bedrock")
}

// readBody reads an answer that is one body to its end: until it is whole
// every failure is before the commit point.
func (p *Plugin) readBody(ctx context.Context, in *pluginv1.ExecuteRequest, body io.Reader) ([]byte, error) {
	doc, err := io.ReadAll(body)
	switch {
	case err == nil:
		return doc, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	}
	return nil, p.failed(in, failure{transport: err.Error()})
}

// answerDocument commits and writes an answer that is whole.
func answerDocument(doc []byte, contentType string, w pluginsdk.AnswerWriter) (*pluginsdk.AnswerDone, error) {
	if err := w.Commit(pluginsdk.AnswerHead{ContentType: contentType}); err != nil {
		return nil, err
	}
	_, err := w.Write(doc)
	return &pluginsdk.AnswerDone{}, err
}

// failure is an upstream failure before the commit point, as ClassifyError
// is given one: an HTTP error answer, or a transport error (status 0).
type failure struct {
	status    int
	headers   map[string]string
	body      []byte
	transport string
	// typ is the error type of the model's own error event, kept for the
	// client; empty takes the one the classification names.
	typ string
}

// exception is the failure of a streamed answer that began with an error
// event: an exception of the event stream, with the status its type has
// over HTTP, or the model's own error event.
func exception(e *pluginsdk.StreamError) failure {
	body, _ := json.Marshal(map[string]string{"message": e.Message})
	f := failure{status: e.Status, headers: map[string]string{errorTypeHeader: e.Type}, body: body, typ: e.Type}
	if status, ok := exceptionStatus[exceptionKey(e.Type)]; ok {
		f.status = status
	}
	return f
}

// failed is the attempt's end for f: its classification (policy, the rules
// of ClassifyError) and what the client gets when no other account is
// left, the error in the shape of the messages protocol.
func (p *Plugin) failed(in *pluginv1.ExecuteRequest, f failure) error {
	cls := policy.Classify(p.now(), &pluginv1.ClassifyErrorRequest{
		Meta: in.GetMeta(), Account: in.GetAccount(), Status: int32(f.status), Headers: f.headers, BodyPrefix: f.body, TransportError: f.transport,
	})
	e := &canon.UpstreamError{
		Status:  cmp.Or(int(cls.GetClientStatus()), f.status),
		Type:    cmp.Or(f.typ, cls.GetClientErrorType()),
		Message: cmp.Or(cls.GetClientMessage(), upstreamMessage(f.body), "upstream request failed"),
	}
	status, body, _ := canon.ErrorBody(ProtocolMessages, e)
	return pluginsdk.ClassifiedWithAnswer(cls, status, body)
}

// upstreamMessage is the message of an AWS error body ({"message": ...}),
// which the client is told when the classification names none.
func upstreamMessage(body []byte) string {
	var doc struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &doc)
	return doc.Message
}

// errorEvent is the error event of a messages stream.
func errorEvent(message string) []byte {
	_, body, _ := canon.ErrorBody(ProtocolMessages, &canon.UpstreamError{Status: http.StatusInternalServerError, Message: message})
	return []byte("event: error\ndata: " + string(body) + "\n\n")
}

// firstValues are the headers of an answer as ClassifyError reads them:
// lower-case names, the first value of each.
func firstValues(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for name, values := range h {
		if len(values) > 0 {
			out[strings.ToLower(name)] = values[0]
		}
	}
	return out
}
