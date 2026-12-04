package bedrock

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/awseventstream"
	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
)

// Events of a ConverseStream answer (the ":event-type" of a frame; AWS API
// reference, ConverseStreamOutput).
const (
	eventMessageStart = "messageStart"
	eventBlockStart   = "contentBlockStart"
	eventBlockDelta   = "contentBlockDelta"
	eventBlockStop    = "contentBlockStop"
	eventMessageStop  = "messageStop"
	eventMetadata     = "metadata"
)

// converseStop is what a stopReason of Converse ends a messages answer
// with: the IR's reason and the stop_reason the client reads.
type converseStop struct {
	reason    irv1.Finish_Reason
	anthropic string
}

// converseStops are the stopReasons of Converse. One that is not listed (a
// later one, or the model's malformed output) ends the turn. So does, for
// the client, a matched stop sequence: Converse does not say which one,
// and the protocol's writer names stop_sequence only with the sequence.
var converseStops = map[string]converseStop{
	"end_turn":                      {irv1.Finish_REASON_STOP, "end_turn"},
	"stop_sequence":                 {irv1.Finish_REASON_STOP, "stop_sequence"},
	"tool_use":                      {irv1.Finish_REASON_TOOL, "tool_use"},
	"max_tokens":                    {irv1.Finish_REASON_LENGTH, "max_tokens"},
	"model_context_window_exceeded": {irv1.Finish_REASON_LENGTH, "model_context_window_exceeded"},
	"guardrail_intervened":          {irv1.Finish_REASON_FILTER, "refusal"},
	"content_filtered":              {irv1.Finish_REASON_FILTER, "refusal"},
}

// exceptionClass is the IR's class of an exception of the event stream, by
// the key of exceptionStatus.
var exceptionClass = map[string]irv1.Error_Class{
	"validation":         irv1.Error_CLASS_INVALID_REQUEST,
	"modeltimeout":       irv1.Error_CLASS_TIMEOUT,
	"modelstreamerror":   irv1.Error_CLASS_UPSTREAM,
	"throttling":         irv1.Error_CLASS_RATE_LIMIT,
	"internalserver":     irv1.Error_CLASS_UPSTREAM,
	"serviceunavailable": irv1.Error_CLASS_OVERLOADED,
}

// exceptionKey is the key of an exception type in exceptionStatus and
// exceptionClass.
func exceptionKey(typ string) string {
	return strings.ToLower(strings.TrimSuffix(typ, "Exception"))
}

// converseContent is a content block of a Converse answer, whole
// (output.message.content[]) or as the delta of a stream: the members an
// answer can have.
type converseContent struct {
	Text    *string `json:"text"`
	ToolUse *struct {
		ToolUseID string          `json:"toolUseId"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
	} `json:"toolUse"`
	Reasoning *struct {
		// A whole block nests the text; a delta has it beside the
		// signature.
		ReasoningText *converseReasoningText `json:"reasoningText"`
		Text          string                 `json:"text"`
		Signature     string                 `json:"signature"`
	} `json:"reasoningContent"`
}

// converseEvent is the payload of any event of a ConverseStream answer.
type converseEvent struct {
	Index int             `json:"contentBlockIndex"`
	Start converseContent `json:"start"`
	Delta converseContent `json:"delta"`
	// messageStop and metadata.
	StopReason string         `json:"stopReason"`
	Usage      *converseUsage `json:"usage"`
}

// converseAnswer is the answer of Converse.
type converseAnswer struct {
	Output struct {
		Message struct {
			Content []converseContent `json:"content"`
		} `json:"message"`
	} `json:"output"`
	StopReason string         `json:"stopReason"`
	Usage      *converseUsage `json:"usage"`
}

// converseReply turns one Converse answer into the IR events of a reply:
// numbered from 1, one block open at a time, ended by one finish or error.
type converseReply struct {
	// id names the reply. Converse gives an answer no id, and the same
	// answer must read the same however it arrives, so it is the
	// request's.
	id      string
	seq     uint64
	started bool
	// open is the block being written: its number in the reply, its type
	// and the content block of Converse it is.
	open struct {
		on     bool
		index  uint32
		typ    irv1.BlockStart_Type
		source int
	}
	blocks uint32
	// stop is the stopReason of messageStop. The usage comes after it
	// (metadata), so the finish waits for that or for the end.
	stop  *string
	ended bool
	out   []*irv1.Event
}

func (r *converseReply) emit(ev *irv1.Event) {
	r.seq++
	ev.Seq = r.seq
	r.out = append(r.out, ev)
}

// take returns the events since the last take.
func (r *converseReply) take() []*irv1.Event {
	out := r.out
	r.out = nil
	return out
}

func (r *converseReply) start() {
	if r.started {
		return
	}
	r.started = true
	r.emit(&irv1.Event{Kind: &irv1.Event_Start{Start: &irv1.Start{Id: r.id}}})
}

// closeBlock ends the open block, if any.
func (r *converseReply) closeBlock() {
	if !r.open.on {
		return
	}
	r.open.on = false
	r.emit(&irv1.Event{Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{Index: r.open.index}}})
}

// block makes the content block source of Converse, as a block of typ,
// the open one and returns its number. Converse starts only tool calls
// itself: a text or reasoning block starts with its first delta. start is
// the head of a block that starts now.
func (r *converseReply) block(source int, typ irv1.BlockStart_Type, start *irv1.BlockStart) uint32 {
	if r.open.on && r.open.source == source && r.open.typ == typ && start == nil {
		return r.open.index
	}
	r.start()
	r.closeBlock()
	if start == nil {
		start = &irv1.BlockStart{}
	}
	start.Index, start.Type = r.blocks, typ
	r.open.on, r.open.index, r.open.typ, r.open.source = true, r.blocks, typ, source
	r.blocks++
	r.emit(&irv1.Event{Kind: &irv1.Event_BlockStart{BlockStart: start}})
	return start.Index
}

// content appends c, a delta or a whole block, to content block source.
func (r *converseReply) content(source int, c converseContent) {
	switch {
	case c.ToolUse != nil && c.ToolUse.ToolUseID != "":
		index := r.block(source, irv1.BlockStart_TYPE_TOOL_CALL, &irv1.BlockStart{
			CallId: c.ToolUse.ToolUseID, Name: c.ToolUse.Name, ToolKind: irv1.ToolKind_TOOL_KIND_FUNCTION,
		})
		r.args(index, c.ToolUse.Input)
	case c.ToolUse != nil:
		r.args(r.block(source, irv1.BlockStart_TYPE_TOOL_CALL, nil), c.ToolUse.Input)
	case c.Reasoning != nil:
		text, signature := c.Reasoning.Text, c.Reasoning.Signature
		if whole := c.Reasoning.ReasoningText; whole != nil {
			text, signature = whole.Text, whole.Signature
		}
		index := r.block(source, irv1.BlockStart_TYPE_THINKING, nil)
		if text != "" {
			r.emit(&irv1.Event{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: index, Content: &irv1.Delta_Thinking{Thinking: text}}}})
		}
		if signature != "" {
			r.emit(&irv1.Event{Kind: &irv1.Event_Signature{Signature: &irv1.Signature{Index: index, Value: []byte(signature)}}})
		}
	case c.Text != nil:
		index := r.block(source, irv1.BlockStart_TYPE_TEXT, nil)
		if *c.Text != "" {
			r.emit(&irv1.Event{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: index, Content: &irv1.Delta_Text{Text: *c.Text}}}})
		}
	}
}

// args appends the input of a tool call: a piece of its JSON text in a
// stream (a JSON string), the whole object in an answer that is one body.
func (r *converseReply) args(index uint32, input json.RawMessage) {
	args := string(input)
	if v := gjson.ParseBytes(input); v.Type == gjson.String {
		args = v.Str
	}
	if args == "" || args == "null" {
		return
	}
	r.emit(&irv1.Event{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: index, Content: &irv1.Delta_Args{Args: args}}}})
}

// usage reports the usage in the IR's terms, where the input includes the
// cached tokens: Converse counts them apart (converseUsage). The tokens
// written to the cache are the 5 minute cache's but for those cacheDetails
// gives the 1 hour one.
func (r *converseReply) usage(u *converseUsage) {
	if u == nil {
		return
	}
	var hour int64
	for _, d := range u.CacheDetails {
		if d.TTL == "1h" {
			hour += d.InputTokens
		}
	}
	hour = min(hour, u.CacheWriteInputTokens)
	r.emit(&irv1.Event{Kind: &irv1.Event_Usage{Usage: &irv1.Usage{
		InputTokens:     u.InputTokens + u.CacheReadInputTokens + u.CacheWriteInputTokens,
		CacheReadTokens: u.CacheReadInputTokens, CacheWrite_5MTokens: u.CacheWriteInputTokens - hour, CacheWrite_1HTokens: hour,
		OutputTokens: u.OutputTokens,
	}}})
}

// finish ends the reply the model completed, once its stopReason is known.
func (r *converseReply) finish() {
	if r.ended || r.stop == nil {
		return
	}
	r.ended = true
	r.start()
	r.closeBlock()
	stop, ok := converseStops[*r.stop]
	if !ok {
		stop = converseStops["end_turn"]
	}
	r.emit(&irv1.Event{Kind: &irv1.Event_Finish{Finish: &irv1.Finish{Reason: stop.reason, Anthropic: stop.anthropic, Raw: *r.stop}}})
}

// fail ends the reply with an exception of the event stream, by its class
// and status: the protocol's writer names the error in the protocol's own
// words (rate_limit_error, overloaded_error, ...).
func (r *converseReply) fail(typ, message string) {
	if r.ended {
		return
	}
	r.ended = true
	key := exceptionKey(typ)
	class, ok := exceptionClass[key]
	if !ok {
		class = irv1.Error_CLASS_UPSTREAM
	}
	if typ == "" {
		typ = "upstream_error"
	}
	if message == "" {
		message = typ
	}
	r.emit(&irv1.Event{Kind: &irv1.Event_Error{Error: &irv1.Error{
		Class: class, Status: int32(exceptionStatus[key]), Type: typ, Message: message,
	}}})
}

// frame reads one message of a ConverseStream answer.
func (r *converseReply) frame(msg awseventstream.Message) {
	switch msg.Header(awseventstream.HeaderMessageType) {
	case awseventstream.MessageTypeException:
		r.fail(msg.Header(awseventstream.HeaderExceptionType), upstreamMessage(msg.Payload))
		return
	case awseventstream.MessageTypeError:
		r.fail(msg.Header(awseventstream.HeaderErrorCode), msg.Header(awseventstream.HeaderErrorMessage))
		return
	case awseventstream.MessageTypeEvent:
	default:
		return
	}
	event := msg.Header(awseventstream.HeaderEventType)
	payload := msg.Payload
	// The payload is the event's own structure; one wrapped in the
	// event's name, as the AWS SDKs present it, reads the same.
	if inner := gjson.GetBytes(payload, event); inner.IsObject() {
		payload = []byte(inner.Raw)
	}
	var ev converseEvent
	if json.Unmarshal(payload, &ev) != nil || r.ended {
		return
	}
	switch event {
	case eventMessageStart:
		r.start()
	case eventBlockStart:
		r.content(ev.Index, ev.Start)
	case eventBlockDelta:
		r.content(ev.Index, ev.Delta)
	case eventBlockStop:
		if r.open.on && r.open.source == ev.Index {
			r.closeBlock()
		}
	case eventMessageStop:
		r.stop = &ev.StopReason
	case eventMetadata:
		r.usage(ev.Usage)
		r.finish()
	}
}

// whole reads an answer that is one body.
func (r *converseReply) whole(a *converseAnswer) {
	r.start()
	for i, c := range a.Output.Message.Content {
		r.content(i, c)
	}
	r.usage(a.Usage)
	r.stop = &a.StopReason
	r.finish()
}

// converseSSE presents a ConverseStream answer as the server-sent events
// of a messages answer, as awseventstream.ChunkSSEReader presents an
// InvokeModel one: each Read returns the events of one message, an
// exception becomes the terminal error event, and an answer cut before it
// ended fails the read (io.ErrUnexpectedEOF).
type converseSSE struct {
	dec     *awseventstream.Decoder
	reply   converseReply
	w       irconv.Writer
	pending []byte
	err     error
}

func newConverseSSE(body io.Reader, id string, w irconv.Writer) *converseSSE {
	return &converseSSE{dec: awseventstream.NewDecoder(body), reply: converseReply{id: id}, w: w}
}

// Read implements io.Reader.
func (s *converseSSE) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(s.pending) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		s.next()
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

// next decodes one message into pending, or records why there is none.
func (s *converseSSE) next() {
	msg, err := s.dec.Decode()
	switch {
	case err == nil:
		s.reply.frame(msg)
	case err == io.EOF:
		// An answer without metadata still ends with its messageStop.
		s.reply.finish()
		if !s.reply.ended {
			s.err = io.ErrUnexpectedEOF
			return
		}
	default:
		s.err = err
		return
	}
	s.pending, s.err = s.w.Write(s.reply.take())
	if s.err != nil || !s.reply.ended {
		return
	}
	tail, err := s.w.Close()
	s.pending = append(s.pending, tail...)
	s.err = err
	if err == nil {
		s.err = io.EOF
	}
}

// converseBodyAnswer writes the answer of Converse, one JSON body, as the
// messages answer w writes, with its head.
func converseBodyAnswer(doc []byte, id string, w irconv.Writer) ([]byte, irconv.WriteHead, error) {
	var a converseAnswer
	if err := json.Unmarshal(doc, &a); err != nil {
		return nil, irconv.WriteHead{}, err
	}
	reply := converseReply{id: id}
	reply.whole(&a)
	out, err := w.Write(reply.take())
	if err != nil {
		return nil, irconv.WriteHead{}, err
	}
	tail, err := w.Close()
	head := w.Head()
	if head.Status == 0 {
		head.Status = http.StatusOK
	}
	return append(out, tail...), head, err
}
