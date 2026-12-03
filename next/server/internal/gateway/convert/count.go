package convert

import (
	"cmp"
	"encoding/json"
	"strings"
)

// Counted is what a request holds for an estimate of its input tokens
// (CONVERT-MATRIX §8): its text in order, and how much media of each kind.
// It is read off the IR, so every protocol with an inbound side has one.
type Counted struct {
	// Platform is the platform of the client protocol; what an image
	// costs depends on it.
	Platform string
	// Text is the system prompt, each message's role and content (the
	// text, a tool call's name and arguments, a tool result's text) and
	// the tool definitions (name, description, schema).
	Text []string
	// The media of the request, those the IR cannot hold included.
	Images, Files, Audio, Video int
}

// Counted returns what the request holds for a token estimate.
func (c *canonReq) Counted() Counted {
	n := Counted{Platform: c.platform}
	n.parts(c.system)
	for _, m := range c.msgs {
		n.add(m.role)
		n.parts(m.parts)
	}
	for _, mt := range c.leftMedia {
		n.media(mt)
	}
	for _, t := range c.tools {
		n.add(cmp.Or(t.name, t.kind))
		n.add(t.description)
		n.addJSON(t.schema)
		if len(t.location) > 0 {
			n.addJSON(t.location)
		}
	}
	return n
}

func (n *Counted) add(s string) {
	if s != "" {
		n.Text = append(n.Text, s)
	}
}

func (n *Counted) addJSON(v any) {
	if v == nil {
		return
	}
	if raw, err := json.Marshal(v); err == nil {
		n.add(string(raw))
	}
}

func (n *Counted) parts(parts []canonPart) {
	for _, p := range parts {
		switch p.kind {
		case partText, partRefusal, partThinking:
			n.add(p.text)
		case partImage:
			n.Images++
		case partFile:
			n.file(p)
		case partToolCall:
			n.add(p.call.name)
			n.add(callArgs(p.call.args))
		case partToolResult:
			n.parts(p.result.parts)
		}
	}
}

// file counts a file part by its media type; one with a text source is
// text.
func (n *Counted) file(p canonPart) {
	if p.text != "" {
		n.add(p.text)
		return
	}
	mt := p.declaredType
	if rest, ok := strings.CutPrefix(p.data, "data:"); ok {
		mt, _, _ = strings.Cut(rest, ";")
	}
	n.media(mt)
}

// media counts one piece of media of a type.
func (n *Counted) media(mt string) {
	switch {
	case strings.HasPrefix(mt, "image/"):
		n.Images++
	case strings.HasPrefix(mt, "audio/"):
		n.Audio++
	case strings.HasPrefix(mt, "video/"):
		n.Video++
	default:
		n.Files++
	}
}

// callArgs are a tool call's arguments as they count: JSON without
// insignificant spaces, a custom tool's input as it is.
func callArgs(args string) string {
	if json.Valid([]byte(args)) {
		return compactJSON(json.RawMessage(args))
	}
	return args
}
