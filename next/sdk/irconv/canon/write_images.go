package canon

import (
	"encoding/json"
	"strings"
)

// imagesWriter writes OpenAI image API replies (CONVERT-MATRIX §9.12) for
// generations and edits: {created, data[{b64_json, revised_prompt}],
// output_format, usage}. The image blocks are the data, in order; any
// other block (text the model said alongside, reasoning, a tool call) has
// no place there and is a response loss. A reply without an image has
// empty data (CONTRACTS §121.7).
//
// The upstreams it serves send no partial images: a stream is one
// completed event per image when the reply finishes, named by the
// endpoint (image_generation.completed, image_edit.completed), the last
// with the usage, or an error event.
type imagesWriter struct {
	writerBase
	// prefix is the prefix of the stream's event names.
	prefix string
}

func newImagesWriter(o respOpts) eventWriter { return newImagesWriterOf(o, "image_generation.") }

func newImagesEditWriter(o respOpts) eventWriter { return newImagesWriterOf(o, "image_edit.") }

func newImagesWriterOf(o respOpts, prefix string) eventWriter {
	w := &imagesWriter{prefix: prefix}
	w.init(w, writerCaps{images: true}, o)
	return w
}

// mimeFormat is the output_format of an image's media type ("png" of
// image/png), "" when it is not an image type.
func mimeFormat(mime string) string {
	f, ok := strings.CutPrefix(mediaType(mime), "image/")
	if !ok {
		return ""
	}
	return f
}

// imagesUsageJSON is the usage of an image reply: the IR's tokens, the
// input and output tokens of the image API.
func imagesUsageJSON(u Usage) jmap {
	return jmap{"input_tokens": u.Input, "output_tokens": u.Output, "total_tokens": u.Input + u.Output}
}

// images lists the image blocks of m, recording every other block as a
// response loss.
func (w *imagesWriter) images(m *Msg) []*Block {
	var out []*Block
	for i := range m.Blocks {
		b := &m.Blocks[i]
		if b.Kind == BlockImage {
			out = append(out, b)
			continue
		}
		if b.Kind != BlockOpaque { // writerBase recorded it
			w.lost.add(LossOther, w.src(i, b))
		}
	}
	return out
}

func (w *imagesWriter) json(m *Msg) ([]byte, error) {
	images := w.images(m)
	out := jmap{"created": m.Created}
	data := make([]any, len(images))
	for i, b := range images {
		d := jmap{"b64_json": b.Data}
		if b.Revised != "" {
			d["revised_prompt"] = b.Revised
		}
		data[i] = d
	}
	out["data"] = data
	if len(images) > 0 {
		if f := mimeFormat(images[0].MIME); f != "" {
			out["output_format"] = f
		}
	}
	if m.Usage.Set {
		out["usage"] = imagesUsageJSON(m.Usage)
	}
	return json.Marshal(out)
}

func (w *imagesWriter) start(*Msg) []Event             { return nil }
func (w *imagesWriter) blockStart(int, *Block) []Event { return nil }
func (w *imagesWriter) content(Delta, *Block) []Event  { return nil }
func (w *imagesWriter) blockStop(int, *Block) []Event  { return nil }
func (w *imagesWriter) truncated() *UpstreamError      { return streamCut() }
func (w *imagesWriter) fail(e *UpstreamError) []Event {
	return []Event{jsonEvent("error", jmap{"type": "error", "error": openAIError(e)})}
}

// finish writes one completed event per image of the finished reply.
func (w *imagesWriter) finish(m *Msg) []Event {
	images := w.images(m)
	out := make([]Event, len(images))
	name := w.prefix + "completed"
	for i, b := range images {
		o := jmap{"type": name, "b64_json": b.Data, "created_at": m.Created}
		if f := mimeFormat(b.MIME); f != "" {
			o["output_format"] = f
		}
		if i == len(images)-1 && m.Usage.Set {
			o["usage"] = imagesUsageJSON(m.Usage)
		}
		out[i] = jsonEvent(name, o)
	}
	return out
}

// streamCut is the error of a stream that ended before the reply
// finished: retryable, as another attempt may answer.
func streamCut() *UpstreamError {
	return &UpstreamError{Message: "upstream stream ended unexpectedly", Retryable: true}
}
