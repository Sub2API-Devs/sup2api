package canon

// LossCategory classifies a Loss for the conversion loss policies: safe
// rejects tool losses, strict rejects any.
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
// altered while keeping the result valid.
type Loss struct {
	Category LossCategory
	// Path locates the member in this hop's input protocol: "tools[2]",
	// "messages[3].content[1]" for a request, "response.content[2]" for a
	// response.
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
