package irtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
)

// Digest is what a reply says, whatever protocol carried it: the text,
// the reasoning, the tool calls with their arguments, how it ended. Two
// replies with the same digest answer the client the same; ids, usage and
// what only one protocol has are left out. A reply that comes back from a
// round trip with another digest lost something on the way.
func Digest(events []*irv1.Event) string {
	type block struct {
		kind, name string
		body       strings.Builder
	}
	var blocks []*block
	at := func(i uint32) *block {
		if int(i) < len(blocks) {
			return blocks[i]
		}
		return &block{}
	}
	end := "unfinished"
	for _, ev := range events {
		switch k := ev.GetKind().(type) {
		case *irv1.Event_BlockStart:
			blocks = append(blocks, &block{kind: blockKinds[k.BlockStart.GetType()], name: k.BlockStart.GetName()})
		case *irv1.Event_Delta:
			b := at(k.Delta.GetIndex())
			b.body.WriteString(k.Delta.GetText() + k.Delta.GetThinking() + k.Delta.GetArgs())
		case *irv1.Event_Finish:
			end = "finish " + strings.ToLower(strings.TrimPrefix(k.Finish.GetReason().String(), "REASON_"))
		case *irv1.Event_Error:
			end = "error " + k.Error.GetMessage()
		}
	}
	var out []string
	for _, b := range blocks {
		body := b.body.String()
		switch {
		case b.kind == "": // a block of one protocol only (opaque, search)
			continue
		case b.kind == "tool_call":
			body = b.name + " " + sameJSONText(body)
		case body == "":
			continue // an empty block says nothing
		}
		out = append(out, b.kind+": "+body)
	}
	return strings.Join(append(out, end), "\n")
}

var blockKinds = map[irv1.BlockStart_Type]string{
	irv1.BlockStart_TYPE_TEXT: "text", irv1.BlockStart_TYPE_THINKING: "thinking", irv1.BlockStart_TYPE_TOOL_CALL: "tool_call",
	irv1.BlockStart_TYPE_REFUSAL: "refusal", irv1.BlockStart_TYPE_IMAGE: "image",
}

// RequestDigest is what a request asks, whatever protocol carried it: the
// system prompt, the turns with their text, tool calls and tool results,
// and the tools on offer. Sampling options, ids and what only one protocol
// has are left out.
func RequestDigest(req *irv1.Request) string {
	var system, turns []string
	for _, p := range req.GetSystem() {
		system = append(system, partDigest(p))
	}
	for _, m := range req.GetMessages() {
		role := strings.ToLower(strings.TrimPrefix(m.GetRole().String(), "ROLE_"))
		for _, p := range m.GetParts() {
			d := partDigest(p)
			switch {
			case d == "":
			case role == "system" || role == "developer":
				system = append(system, d)
			case p.GetToolResult() != nil:
				turns = append(turns, "tool "+d) // a tool result is one, in a tool message or a user's
			default:
				turns = append(turns, role+" "+d)
			}
		}
	}
	var tools []string
	for _, t := range req.GetTools() {
		tools = append(tools, t.GetName())
	}
	return fmt.Sprintf("system: %s\n%s\ntools: %s", strings.Join(system, " | "), strings.Join(turns, "\n"), strings.Join(tools, ","))
}

func partDigest(p *irv1.Part) string {
	switch k := p.GetKind().(type) {
	case *irv1.Part_Text:
		return k.Text.GetText()
	case *irv1.Part_Refusal:
		return "refusal: " + k.Refusal.GetText()
	case *irv1.Part_ToolCall:
		return "call " + k.ToolCall.GetName() + " " + sameJSONText(k.ToolCall.GetArgs())
	case *irv1.Part_ToolResult:
		var parts []string
		for _, rp := range k.ToolResult.GetParts() {
			parts = append(parts, partDigest(rp))
		}
		return "result: " + strings.Join(parts, " | ")
	case *irv1.Part_Image:
		return fmt.Sprintf("image %s %s %d", k.Image.GetMediaType(), k.Image.GetUrl(), len(k.Image.GetData()))
	case *irv1.Part_File:
		return fmt.Sprintf("file %s %s %d", k.File.GetMediaType(), k.File.GetUrl(), len(k.File.GetData()))
	}
	return "" // reasoning: replayed only to the family that signed it
}

// sameJSONText is s with its JSON written one way, s itself when it is not
// JSON: arguments are compared by value.
func sameJSONText(s string) string {
	var v any
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return s
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return s
	}
	return strings.TrimSpace(out.String())
}
