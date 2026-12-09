package irtest

import (
	"google.golang.org/protobuf/proto"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
)

// Request is a request in the IR a converter is asked to build.
type Request struct {
	Name    string
	Request *irv1.Request
}

// Reply is a reply in the IR a converter is asked to write: the events of
// one reply, numbered from 1.
type Reply struct {
	Name   string
	Events []*irv1.Event
}

// Requests are the requests every outbound side is asked to build: plain
// text, a system prompt with several turns, sampling options and a tool
// call with its result. A protocol that cannot express one rejects it
// (*irconv.Reject) or reports the loss.
func Requests() []Request {
	user := func(text string) *irv1.Message {
		return &irv1.Message{Role: irv1.Message_ROLE_USER, Parts: []*irv1.Part{textPart(text)}}
	}
	assistant := func(parts ...*irv1.Part) *irv1.Message {
		return &irv1.Message{Role: irv1.Message_ROLE_ASSISTANT, Parts: parts}
	}
	weather := &irv1.Tool{
		Kind: irv1.ToolKind_TOOL_KIND_FUNCTION, Name: "get_weather", Description: "The weather of a city.",
		SchemaJson: []byte(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
	}
	call := &irv1.Part{Kind: &irv1.Part_ToolCall{ToolCall: &irv1.ToolCall{
		CallId: "call_1", Name: "get_weather", Kind: irv1.ToolKind_TOOL_KIND_FUNCTION, Args: `{"city":"Paris"}`}}}
	result := &irv1.Message{Role: irv1.Message_ROLE_TOOL, Parts: []*irv1.Part{{Kind: &irv1.Part_ToolResult{ToolResult: &irv1.ToolResult{
		CallId: "call_1", Parts: []*irv1.Part{textPart("18 degrees, clear")}}}}}}
	base := func(messages ...*irv1.Message) *irv1.Request {
		return &irv1.Request{IrVersion: "1.0", Model: "upstream-model", ClientModel: "client-model", Messages: messages, LastIsTurn: true}
	}

	text := base(user("Say hello."))
	turns := base(user("My name is Ada."), assistant(textPart("Hello Ada.")), user("What is my name?"))
	turns.System = []*irv1.Part{textPart("Answer in one sentence.")}
	sampling := base(user("Count to three."))
	sampling.Stream = true
	sampling.Sampling = &irv1.Sampling{MaxTokens: proto.Int64(64), Temperature: proto.Float64(0.5), Stop: []string{"four"}}
	tools := base(user("What is the weather in Paris?"))
	tools.Tools = []*irv1.Tool{weather}
	tools.ToolChoice = &irv1.ToolChoice{Mode: irv1.ToolChoice_MODE_AUTO}
	answered := base(user("What is the weather in Paris?"), assistant(call), result)
	answered.Tools = []*irv1.Tool{weather}
	return []Request{{"text", text}, {"system_and_turns", turns}, {"sampling", sampling}, {"tools", tools}, {"tool_result", answered}}
}

// Replies are the replies every inbound side is asked to write: text, a
// reply cut by the output limit, a tool call, reasoning before text, and an
// upstream error before and after content. Each starts with a Start naming
// its id, model and time, so a writer has nothing to make up and writes the
// same bytes every time.
func Replies() []Reply {
	usage := &irv1.Event{Kind: &irv1.Event_Usage{Usage: &irv1.Usage{InputTokens: 12, OutputTokens: 7}}}
	failed := &irv1.Event{Kind: &irv1.Event_Error{Error: &irv1.Error{
		Class: irv1.Error_CLASS_OVERLOADED, Status: 529, Type: "overloaded_error", Message: "the upstream is overloaded", Retryable: true}}}
	textBlock := func(index uint32, pieces ...string) []*irv1.Event {
		out := []*irv1.Event{{Kind: &irv1.Event_BlockStart{BlockStart: &irv1.BlockStart{Index: index, Type: irv1.BlockStart_TYPE_TEXT}}}}
		for _, p := range pieces {
			out = append(out, &irv1.Event{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: index, Content: &irv1.Delta_Text{Text: p}}}})
		}
		return append(out, &irv1.Event{Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{Index: index}}})
	}
	thinking := []*irv1.Event{
		{Kind: &irv1.Event_BlockStart{BlockStart: &irv1.BlockStart{Index: 0, Type: irv1.BlockStart_TYPE_THINKING}}},
		{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: 0, Content: &irv1.Delta_Thinking{Thinking: "The user greets me."}}}},
		{Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{Index: 0}}},
	}
	call := []*irv1.Event{
		{Kind: &irv1.Event_BlockStart{BlockStart: &irv1.BlockStart{
			Index: 0, Type: irv1.BlockStart_TYPE_TOOL_CALL, CallId: "call_1", Name: "get_weather", ToolKind: irv1.ToolKind_TOOL_KIND_FUNCTION}}},
		{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: 0, Content: &irv1.Delta_Args{Args: `{"city":`}}}},
		{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: 0, Content: &irv1.Delta_Args{Args: `"Paris"}`}}}},
		{Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{Index: 0}}},
	}
	finish := func(r irv1.Finish_Reason) *irv1.Event {
		return &irv1.Event{Kind: &irv1.Event_Finish{Finish: &irv1.Finish{Reason: r}}}
	}
	reply := func(name string, parts ...[]*irv1.Event) Reply {
		events := []*irv1.Event{{Kind: &irv1.Event_Start{Start: &irv1.Start{Id: "reply_1", Model: "upstream-model", Created: 1764547200}}}}
		for _, p := range parts {
			for _, ev := range p {
				events = append(events, proto.Clone(ev).(*irv1.Event))
			}
		}
		for i, ev := range events {
			ev.Seq = uint64(i + 1)
		}
		return Reply{Name: name, Events: events}
	}
	one := func(ev *irv1.Event) []*irv1.Event { return []*irv1.Event{ev} }
	return []Reply{
		reply("text", textBlock(0, "Hello", ", world."), one(usage), one(finish(irv1.Finish_REASON_STOP))),
		reply("length", textBlock(0, "One, two"), one(usage), one(finish(irv1.Finish_REASON_LENGTH))),
		reply("tool_call", call, one(usage), one(finish(irv1.Finish_REASON_TOOL))),
		reply("thinking", thinking, textBlock(1, "Hello."), one(usage), one(finish(irv1.Finish_REASON_STOP))),
		reply("error_first", one(failed)),
		reply("error_after_text", textBlock(0, "Hel")[:2], one(failed)),
	}
}

// CountRequests are the requests every outbound side of a token counting
// protocol (TASK_COUNT) is asked to build: those of Requests a count asks
// anything of, as count requests. (Sampling and the output limit do not
// change a count: a count side leaves them out without a loss.)
func CountRequests() []Request {
	var out []Request
	for _, r := range Requests() {
		if r.Name == "sampling" {
			continue
		}
		r.Request.Task = irv1.Task_TASK_COUNT
		out = append(out, r)
	}
	return out
}

// CountReplies are the replies every inbound side of a token counting
// protocol is asked to write: a count, and an upstream error.
func CountReplies() []Reply {
	count := []*irv1.Event{
		{Kind: &irv1.Event_Start{Start: &irv1.Start{Id: "reply_1", Model: "upstream-model", Created: 1764547200}}},
		{Kind: &irv1.Event_Usage{Usage: &irv1.Usage{InputTokens: 12, CountOnly: true}}},
		{Kind: &irv1.Event_Finish{Finish: &irv1.Finish{Reason: irv1.Finish_REASON_STOP}}},
	}
	failed := []*irv1.Event{
		{Kind: &irv1.Event_Start{Start: &irv1.Start{Id: "reply_1", Model: "upstream-model", Created: 1764547200}}},
		{Kind: &irv1.Event_Error{Error: &irv1.Error{Class: irv1.Error_CLASS_INVALID_REQUEST, Status: 400,
			Type: "invalid_request_error", Message: "the request is too large to count"}}},
	}
	out := []Reply{{Name: "count", Events: count}, {Name: "error", Events: failed}}
	for _, r := range out {
		for i, ev := range r.Events {
			ev.Seq = uint64(i + 1)
		}
	}
	return out
}

func textPart(text string) *irv1.Part {
	return &irv1.Part{Kind: &irv1.Part_Text{Text: &irv1.Text{Text: text}}}
}

// failure is the error event a reply ends with, nil for a reply that
// finishes.
func (r Reply) failure() *irv1.Error {
	if n := len(r.Events); n > 0 {
		return r.Events[n-1].GetError()
	}
	return nil
}

// clone copies the events: a writer may keep what it is given.
func (r Reply) clone() []*irv1.Event {
	out := make([]*irv1.Event, len(r.Events))
	for i, ev := range r.Events {
		out[i] = proto.Clone(ev).(*irv1.Event)
	}
	return out
}
