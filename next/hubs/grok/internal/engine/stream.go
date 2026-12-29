package engine

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const (
	streamBuffer = 64 << 10
	// maxInspectedLine bounds what is held back to look at one line. Longer ones carry media and pass through.
	maxInspectedLine = 16 << 20
)

type streamHooks struct {
	responseID func(id string)
	// classify judges the error object of a failure event.
	classify func(errorObject []byte) *callError
	// canceled reports whether the caller hung up: the stream then ends early without anybody's fault.
	canceled func() bool
	// done is called once, when the stream ended or was closed.
	done func(failure *callError, completed bool)
}

// eventStream passes server-sent events through line by line. It watches for response IDs and the end of the stream,
// gives error events the standard codes, and ends a broken stream with an error event.
type eventStream struct {
	src   io.ReadCloser
	in    *bufio.Reader
	kind  grok.Kind
	hooks streamHooks

	line     []byte // a line longer than the buffer
	raw      bool   // inside a line too long to inspect
	held     []byte // first lines of an event whose data is still to come
	dropping bool   // inside an event the caller must not see
	seen     bool   // an event other than a failure arrived
	out      []byte // not yet delivered
	err      error
	id       string
	terminal bool
	failure  *callError
	reported bool
}

func newEventStream(src io.ReadCloser, kind grok.Kind, hooks streamHooks) *eventStream {
	return &eventStream{src: src, in: bufio.NewReaderSize(src, streamBuffer), kind: kind, hooks: hooks}
}

func (s *eventStream) Read(p []byte) (int, error) {
	for len(s.out) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		s.advance()
	}
	n := copy(p, s.out)
	s.out = s.out[n:]
	return n, nil
}

func (s *eventStream) Close() error {
	s.report()
	return s.src.Close()
}

func (s *eventStream) report() {
	if !s.reported {
		s.reported = true
		s.hooks.done(s.failure, s.terminal && s.failure == nil)
	}
}

// advance reads the next piece of the stream into out.
func (s *eventStream) advance() {
	piece, err := s.in.ReadSlice('\n')
	switch {
	case s.raw:
		s.out = piece
		s.raw = err == bufio.ErrBufferFull
	case err == bufio.ErrBufferFull:
		s.line = append(s.line, piece...)
		if len(s.line) > maxInspectedLine {
			// Its type is usually in front of the media it carries.
			data, ok := bytes.CutPrefix(s.line, []byte("data:"))
			s.seen = s.seen || ok
			s.terminal = s.terminal || ok && endsStream(gjson.GetBytes(data, "type").String())
			s.out, s.line, s.raw = s.release(s.line), nil, true
		}
	default:
		if len(s.line) > 0 {
			piece = append(s.line, piece...)
			s.line = nil
		}
		s.out = s.filter(piece)
	}
	if err != nil && err != bufio.ErrBufferFull {
		s.end(err)
	}
}

// loopCheckEvent is what xAI sends for x-grok-doom-loop-check. It is meant for the official client alone.
const loopCheckEvent = "response.doom_loop_check"

// loopCheckField is where the last event of an answer repeats the findings.
const loopCheckField = "response.doom_loop_check"

// withoutLoopCheck removes the findings from an event and leaves all other bytes alone.
func withoutLoopCheck(line []byte) []byte {
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok || !bytes.Contains(data, []byte("doom_loop_check")) || !gjson.GetBytes(data, loopCheckField).Exists() {
		return line
	}
	object := bytes.TrimSpace(data)
	cleaned, err := sjson.DeleteBytes(object, loopCheckField)
	if err != nil {
		return line
	}
	start := bytes.Index(line, object)
	return slices.Concat(line[:start], cleaned, line[start+len(object):])
}

// filter drops the events the caller did not ask for and passes the lines of all others to inspect.
func (s *eventStream) filter(line []byte) []byte {
	if s.dropping {
		s.dropping = len(bytes.TrimSpace(line)) > 0 // a blank line ends the event
		return nil
	}
	name, named := bytes.CutPrefix(line, []byte("event:"))
	data, _ := bytes.CutPrefix(line, []byte("data:"))
	switch {
	case named && string(bytes.TrimSpace(name)) == loopCheckEvent,
		bytes.Contains(data, []byte(loopCheckEvent)) && gjson.GetBytes(data, "type").String() == loopCheckEvent:
		s.held, s.dropping = nil, true
		return nil
	case named, bytes.HasPrefix(line, []byte("id:")):
		s.held = append(s.held, line...)
		return nil
	}
	if s.kind == grok.KindResponses {
		line = withoutLoopCheck(line)
	}
	return s.release(s.inspect(line))
}

// release puts the lines held back in front of out.
func (s *eventStream) release(out []byte) []byte {
	if len(s.held) == 0 {
		return out
	}
	out = append(s.held, out...)
	s.held = nil
	return out
}

// inspect looks at a complete line and returns what to deliver.
func (s *eventStream) inspect(line []byte) []byte {
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return line
	}
	data = bytes.TrimSpace(data)
	if bytes.Equal(data, []byte("[DONE]")) {
		// The Responses API names its last event; without it the answer is incomplete.
		s.terminal = s.terminal || s.kind == grok.KindChat || s.kind == grok.KindImages
		return line
	}
	event := gjson.ParseBytes(data)
	if !event.IsObject() {
		return line
	}
	typ := event.Get("type").String()
	if endsStream(typ) {
		s.remember(event)
		s.terminal = true
		return line
	}
	switch typ {
	case "response.created", "response.in_progress":
		s.remember(event)
	case "response.failed":
		return s.fail(line, data, "response.error")
	case "error":
		if event.Get("error").IsObject() {
			return s.fail(line, data, "error")
		}
		return s.fail(line, data, "")
	case "":
		if event.Get("error").IsObject() {
			return s.fail(line, data, "error")
		}
	}
	s.seen = true
	return line
}

// endsStream reports whether an event of this type is the last one of a complete answer.
func endsStream(typ string) bool {
	switch typ {
	case "response.completed", "response.incomplete", "response.done", "image_generation.completed", "image_edit.completed":
		return true
	}
	return false
}

func (s *eventStream) remember(event gjson.Result) {
	if id := event.Get("response.id").String(); id != "" && id != s.id {
		s.id = id
		s.hooks.responseID(id)
	}
}

// fail gives the error object at path the standard code. An error that is the request's own fault keeps its bytes:
// clients know codes such as context_length_exceeded.
func (s *eventStream) fail(line, data []byte, path string) []byte {
	object := data
	if path != "" {
		object = []byte(gjson.GetBytes(data, path).Raw)
	}
	s.failure = s.hooks.classify(object)
	hub := s.failure.HubError
	if s.failure.effect == grok.EffectNone && hub.Code != hubcore.CodeContentPolicyViolation {
		return line
	}
	fields := map[string]any{"code": hub.Code, "message": hub.Message} // the message names xAI's own code
	if path == "error" {
		fields["type"] = hub.Type
	}
	if hub.Model != "" {
		fields["model"] = hub.Model
	}
	if hub.RetryAfterSec > 0 {
		fields["resets_in_seconds"] = hub.RetryAfterSec
	}
	if path != "" {
		path += "."
	}
	out := data
	for name, value := range fields {
		next, err := sjson.SetBytes(out, path+name, value)
		if err != nil {
			return line
		}
		out = next
	}
	return append(append([]byte("data: "), out...), '\n')
}

// end handles the end of the source, which without a final event is a failure even when it looks regular.
func (s *eventStream) end(err error) {
	s.err = io.EOF
	s.out = s.release(s.out)
	if s.hooks.canceled() {
		s.report()
		return
	}
	// xAI does not document how a stream of images ends.
	needsTerminal := s.kind.HasSession() || s.kind == grok.KindImages && !s.seen
	if s.failure == nil && !s.terminal && (err != io.EOF || needsTerminal) {
		hub := &hubcore.HubError{Type: hubcore.TypeUpstream, Code: hubcore.CodeUpstreamBadGateway, Message: "The stream from xAI broke off / xAI 的流式响应中断"}
		s.failure = &callError{HubError: hub, effect: grok.EffectNote, detail: "the stream ended early: " + err.Error()}
		s.out = append(bytes.Clone(s.out), s.brokenEvent(hub)...)
	} else if err == io.EOF {
		s.terminal = true
	}
	s.report()
}

func (s *eventStream) brokenEvent(hub *hubcore.HubError) []byte {
	body := hub.Envelope()
	prefix := "\n\n"
	if s.kind == grok.KindResponses {
		flat, _ := json.Marshal(map[string]any{"type": "error", "code": hub.Code, "message": hub.Message, "param": nil})
		body, prefix = flat, "\n\nevent: error\n"
	}
	return []byte(strings.Join([]string{prefix, "data: ", string(body), "\n\n"}, ""))
}
