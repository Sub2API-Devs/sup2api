package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/converter"
)

// Protocol is the protocol the plugin converts.
const Protocol = "talk.say"

// Inbound serves the clients of talk.say: it parses their requests into
// the IR and writes replies from IR events.
type Inbound struct{}

// known are the members of a request the protocol has.
var known = map[string]bool{"model": true, "system": true, "turns": true, "stream": true, "limit": true}

func (Inbound) Parse(_ *converter.Context, body []byte) (*irv1.Request, []*irv1.Loss, error) {
	doc := gjson.ParseBytes(body)
	model, turns := doc.Get("model").String(), doc.Get("turns").Array()
	switch {
	case !gjson.ValidBytes(body) || !doc.IsObject():
		return nil, nil, &converter.Reject{Reason: "the request is not a JSON object"}
	case model == "":
		return nil, nil, &converter.Reject{Reason: "model is required"}
	case len(turns) == 0:
		return nil, nil, &converter.Reject{Reason: "turns is required"}
	}
	req := &irv1.Request{IrVersion: "1.0", Model: model, ClientModel: model, Stream: doc.Get("stream").Bool(), SrcProtocol: Protocol}
	if system := doc.Get("system").String(); system != "" {
		req.System = []*irv1.Part{textPart(system)}
	}
	for i, turn := range turns {
		role, ok := roles[turn.Get("who").String()]
		if !ok {
			return nil, nil, &converter.Reject{Reason: fmt.Sprintf("turns[%d].who is \"user\" or \"bot\"", i)}
		}
		req.Messages = append(req.Messages, &irv1.Message{Role: role, Parts: []*irv1.Part{textPart(turn.Get("say").String())}})
	}
	req.LastIsTurn = req.Messages[len(req.Messages)-1].GetRole() == irv1.Message_ROLE_USER
	if limit := doc.Get("limit"); limit.Exists() {
		n := limit.Int()
		req.Sampling = &irv1.Sampling{MaxTokens: &n}
	}
	// What the protocol does not have is said, not dropped in silence.
	var losses []*irv1.Loss
	doc.ForEach(func(key, _ gjson.Result) bool {
		if !known[key.String()] {
			losses = append(losses, &irv1.Loss{Category: irv1.Loss_CATEGORY_OTHER, Path: key.String(), Note: "not a member of a talk.say request"})
		}
		return true
	})
	return req, losses, nil
}

var roles = map[string]irv1.Message_Role{"user": irv1.Message_ROLE_USER, "bot": irv1.Message_ROLE_ASSISTANT}

func textPart(text string) *irv1.Part {
	return &irv1.Part{Kind: &irv1.Part_Text{Text: &irv1.Text{Text: text}}}
}

func (Inbound) NewWriter(_ *converter.Context, open converter.WriteOpen) (converter.Writer, error) {
	return &writer{stream: open.Stream, model: open.ClientModel, used: &irv1.Usage{}}, nil
}

// writer writes one reply: the events of a stream as they come, or one
// body when the reply ends.
type writer struct {
	stream bool
	model  string
	text   strings.Builder
	used   *irv1.Usage
	// skipped are the blocks the protocol cannot carry.
	skipped map[uint32]bool
	losses  []*irv1.Loss
}

func (w *writer) Head() converter.WriteHead {
	if w.stream {
		return converter.WriteHead{Status: http.StatusOK, ContentType: "text/event-stream"}
	}
	return converter.WriteHead{Status: http.StatusOK, ContentType: "application/json"}
}

func (w *writer) Write(events []*irv1.Event) ([]byte, error) {
	var out []byte
	for _, ev := range events {
		switch k := ev.GetKind().(type) {
		case *irv1.Event_BlockStart:
			w.start(k.BlockStart)
		case *irv1.Event_Delta:
			if text := k.Delta.GetText(); text != "" && !w.skipped[k.Delta.GetIndex()] {
				w.text.WriteString(text)
				out = w.event(out, map[string]any{"say": text})
			}
		case *irv1.Event_Usage:
			w.used = k.Usage
		case *irv1.Event_Finish:
			out = w.event(out, map[string]any{"end": ends[k.Finish.GetReason()], "used": w.usage()})
		case *irv1.Event_Error:
			if !w.stream {
				// One body under a 200 head cannot be an error: the
				// caller renders it.
				return nil, &converter.UpstreamError{Status: int(k.Error.GetStatus()), Type: k.Error.GetType(), Message: k.Error.GetMessage(), Retryable: k.Error.GetRetryable()}
			}
			out = w.event(out, map[string]any{"error": k.Error.GetMessage()})
		}
	}
	return out, nil
}

// start notes a block the protocol has no place for.
func (w *writer) start(b *irv1.BlockStart) {
	category, ok := unwritable[b.GetType()]
	if b.GetType() == irv1.BlockStart_TYPE_TEXT {
		return
	}
	if !ok {
		category = irv1.Loss_CATEGORY_OTHER
	}
	if w.skipped == nil {
		w.skipped = map[uint32]bool{}
	}
	w.skipped[b.GetIndex()] = true
	w.losses = append(w.losses, &irv1.Loss{Category: category, Path: fmt.Sprintf("response.blocks[%d]", b.GetIndex()), Note: "talk.say carries text only"})
}

var unwritable = map[irv1.BlockStart_Type]irv1.Loss_Category{
	irv1.BlockStart_TYPE_TOOL_CALL: irv1.Loss_CATEGORY_TOOL,
	irv1.BlockStart_TYPE_THINKING:  irv1.Loss_CATEGORY_REASONING,
	irv1.BlockStart_TYPE_IMAGE:     irv1.Loss_CATEGORY_IMAGE,
}

var ends = map[irv1.Finish_Reason]string{
	irv1.Finish_REASON_STOP: "stop", irv1.Finish_REASON_LENGTH: "limit", irv1.Finish_REASON_TOOL: "stop", irv1.Finish_REASON_FILTER: "blocked",
}

func (w *writer) usage() map[string]any {
	return map[string]any{"in": w.used.GetInputTokens(), "out": w.used.GetOutputTokens()}
}

// event appends one event of a stream; of a reply that is one body only the
// last event is written, as the body, with the whole text.
func (w *writer) event(out []byte, doc map[string]any) []byte {
	_, end := doc["end"]
	switch {
	case w.stream:
		b, _ := json.Marshal(doc)
		return append(append(append(out, "data: "...), b...), "\n\n"...)
	case end:
		doc["model"], doc["say"] = w.model, w.text.String()
		b, _ := json.Marshal(doc)
		return append(out, b...)
	}
	return out
}

func (w *writer) Close() ([]byte, error) { return nil, nil }

// Losses implements converter.LossReporter.
func (w *writer) Losses() []*irv1.Loss { return w.losses }
