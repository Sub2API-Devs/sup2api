package canon

import (
	"bytes"
	"cmp"
	"context"
	"slices"
	"strings"
)

// Event is one server-sent event. Name is the "event:" field ("" when the
// event had none); Data is the joined "data:" lines without the trailing
// newline.
type Event struct {
	Name string
	Data []byte
}

// LossCategory classifies a Loss for the conversion loss policies
// (CONVERT-MATRIX §2.3): safe rejects tool losses, strict rejects any.
type LossCategory string

const (
	// LossTool: the callable tool set, a forced tool choice or the tool
	// call history seen upstream differs from the client's.
	LossTool LossCategory = "tool"
	// LossReasoning: reasoning configuration ignored, reasoning history
	// dropped, or upstream signatures/encrypted reasoning not carried back.
	LossReasoning LossCategory = "reasoning"
	// LossImage: an input image (or its detail) dropped or replaced by text.
	LossImage LossCategory = "image"
	// LossOther: anything else (sampling, stop, metadata, cache marks,
	// system message position, files, audio, response_format details, ...).
	LossOther LossCategory = "other"
)

// Loss is one member of a request or response a conversion left out or
// altered while keeping the result valid (CONVERT-MATRIX §2.2 class 2).
type Loss struct {
	Category LossCategory
	// Path locates the member in the client's request ("tools[2]",
	// "messages[3].content[1]") or the upstream's response
	// ("response.content[2]").
	Path string
	// Note says what happened, for the log, when a converter has more to
	// say than the category (a plugin converter's own words: they are
	// logged, never shown to the client or judged by a loss policy).
	Note string
}

// String is the loss as logs show it: "category:path", and the note.
func (l Loss) String() string {
	s := string(l.Category) + ":" + l.Path
	if l.Note != "" {
		s += " (" + l.Note + ")"
	}
	return s
}

// losses collects the Loss entries of one conversion. The zero value is
// ready to use.
type losses struct{ list []Loss }

func (l *losses) add(category LossCategory, path string) {
	l.list = append(l.list, Loss{Category: category, Path: path})
}

// sorted returns the entries ordered by path and category, without
// duplicates.
func (l *losses) sorted() []Loss { return SortLosses(l.list) }

// SortLosses returns list ordered by path and category, without
// duplicates.
func SortLosses(list []Loss) []Loss {
	out := slices.Clone(list)
	slices.SortFunc(out, func(a, b Loss) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Category, b.Category))
	})
	return slices.Compact(out)
}

// LossReporter is implemented by a Reader or a Writer that could not carry
// all of a reply: after its Close it lists what was lost (paths starting
// with "response."), sorted, without duplicates.
type LossReporter interface {
	Losses() []Loss
}

// MediaFetcher downloads an http(s) media URL for a build that must inline
// it (to Gemini, CONVERT-MATRIX §9.2) and returns its MIME type and base64
// data.
type MediaFetcher func(ctx context.Context, url string) (mime, b64 string, err error)

// The built-in protocols.
const (
	ProtocolChat         = "openai.chat"
	ProtocolResponses    = "openai.responses"
	ProtocolAnthropic    = "anthropic.messages"
	ProtocolGemini       = "gemini.generate"
	ProtocolGeminiStream = "gemini.stream_generate"
	// The token counting protocols (TaskCount).
	ProtocolAnthropicCount = "anthropic.count_tokens"
	ProtocolGeminiCount    = "gemini.count_tokens"
)

// The platforms of the built-in protocols: the family of a request's ext
// and of the signatures and sealed reasoning its client sent back.
const (
	PlatformOpenAI    = "openai"
	PlatformAnthropic = "anthropic"
	PlatformGemini    = "gemini"
)

// PlatformOf is the platform of a protocol: the part before the first ".".
func PlatformOf(protocol string) string {
	p, _, _ := strings.Cut(protocol, ".")
	return p
}

// AppendSSE appends ev in wire format ("event: ...", one "data:" line per
// data line, blank line).
func AppendSSE(dst []byte, ev Event) []byte {
	if ev.Name != "" {
		dst = append(dst, "event: "...)
		dst = append(dst, ev.Name...)
		dst = append(dst, '\n')
	}
	data := ev.Data
	for {
		i := bytes.IndexByte(data, '\n')
		line := data
		if i >= 0 {
			line = data[:i]
		}
		dst = append(dst, "data: "...)
		dst = append(dst, line...)
		dst = append(dst, '\n')
		if i < 0 {
			break
		}
		data = data[i+1:]
	}
	return append(dst, '\n')
}
