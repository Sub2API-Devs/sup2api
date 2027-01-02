package canon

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
func (c *Request) Counted() Counted {
	n := Counted{Platform: c.Platform}
	n.parts(c.System)
	for _, m := range c.Msgs {
		n.add(m.Role)
		n.parts(m.Parts)
	}
	for _, mt := range c.leftMedia {
		n.media(mt)
	}
	for _, t := range c.Tools {
		n.add(cmp.Or(t.Name, t.Kind))
		n.add(t.Description)
		n.addJSON(t.Schema)
		if len(t.Location) > 0 {
			n.addJSON(t.Location)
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

func (n *Counted) parts(parts []Part) {
	for _, p := range parts {
		switch p.Kind {
		case PartText, PartRefusal, PartThinking:
			n.add(p.Text)
		case PartImage:
			n.Images++
		case PartFile:
			n.file(p)
		case PartToolCall:
			n.add(p.Call.Name)
			n.add(callArgs(p.Call.Args))
		case PartToolResult:
			n.parts(p.Result.Parts)
		}
	}
}

// file counts a file part by its media type; one with a text source is
// text.
func (n *Counted) file(p Part) {
	if p.Text != "" {
		n.add(p.Text)
		return
	}
	mt := p.DeclaredType
	if rest, ok := strings.CutPrefix(p.Data, "data:"); ok {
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
