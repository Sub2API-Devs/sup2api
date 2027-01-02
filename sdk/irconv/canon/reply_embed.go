package canon

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
)

// The replies of the embedding protocols: one JSON body, never a stream.
// A reply is one BlockEmbedding per input, in input order, and the usage
// the upstream gave (the input tokens).

var errEmbedStream = errors.New("convert: embeddings do not stream")

// embedReader reads the JSON reply of an embedding protocol with read.
type embedReader struct {
	read func(body []byte) (*Msg, error)
}

func (r embedReader) Event(Event) ([]Delta, error) { return nil, errEmbedStream }
func (r embedReader) End() ([]Delta, error)        { return nil, errEmbedStream }
func (r embedReader) JSON(body []byte) (*Msg, error) {
	m, err := r.read(body)
	if err != nil {
		return nil, err
	}
	if len(m.Blocks) == 0 {
		return nil, &UpstreamError{Message: "upstream answered no embeddings", Retryable: true}
	}
	return m, nil
}

func newOpenAIEmbedReader(respOpts) eventReader      { return embedReader{readOpenAIEmbed} }
func newGeminiBatchEmbedReader(respOpts) eventReader { return embedReader{readGeminiBatchEmbed} }

// readOpenAIEmbed reads {data: [{index, embedding}], model, usage}. An
// embedding is a list of numbers, or base64 of little-endian float32s (what
// encoding_format base64 answers).
func readOpenAIEmbed(body []byte) (*Msg, error) {
	var r struct {
		Model string `json:"model"`
		Data  []struct {
			Index     int             `json:"index"`
			Embedding json.RawMessage `json:"embedding"`
		} `json:"data"`
		Usage *struct {
			PromptTokens int64 `json:"prompt_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, cfail("response", "invalid JSON")
	}
	slices.SortStableFunc(r.Data, func(a, b struct {
		Index     int             `json:"index"`
		Embedding json.RawMessage `json:"embedding"`
	}) int {
		return a.Index - b.Index
	})
	m := &Msg{Model: r.Model}
	for i, d := range r.Data {
		v, err := decodeVector(d.Embedding)
		if err != nil {
			return nil, &UpstreamError{Message: fmt.Sprintf("upstream embedding %s: %v", jpos("data", i), err), Retryable: true}
		}
		m.Blocks = append(m.Blocks, Block{Kind: BlockEmbedding, Vector: v, Src: jpos("data", i)})
	}
	if r.Usage != nil {
		m.Usage = Usage{Set: true, Input: r.Usage.PromptTokens}
	}
	return m, nil
}

// decodeVector reads a list of numbers or base64 float32s.
func decodeVector(raw json.RawMessage) ([]float32, error) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		// Missing or null: no vector at all, not an empty one.
		return nil, errors.New("expected a list of numbers")
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil || len(b)%4 != 0 {
			return nil, errors.New("expected base64 of float32 values")
		}
		v := make([]float32, len(b)/4)
		for i := range v {
			v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
		}
		return v, nil
	}
	var v []float32
	if json.Unmarshal(raw, &v) != nil || v == nil {
		return nil, errors.New("expected a list of numbers")
	}
	return v, nil
}

// geminiEmbedding is a Gemini ContentEmbedding.
type geminiEmbedding struct {
	Values []float32 `json:"values"`
}

type geminiEmbedUsage struct {
	PromptTokenCount *int64 `json:"promptTokenCount"`
}

func (u *geminiEmbedUsage) usage() Usage {
	if u == nil || u.PromptTokenCount == nil {
		return Usage{}
	}
	return Usage{Set: true, Input: *u.PromptTokenCount}
}

// readGeminiBatchEmbed reads {embeddings: [{values}], usageMetadata?}.
func readGeminiBatchEmbed(body []byte) (*Msg, error) {
	var r struct {
		Embeddings []geminiEmbedding `json:"embeddings"`
		Usage      *geminiEmbedUsage `json:"usageMetadata"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, cfail("response", "invalid JSON")
	}
	m := &Msg{Usage: r.Usage.usage()}
	for i, e := range r.Embeddings {
		if e.Values == nil {
			return nil, &UpstreamError{Message: fmt.Sprintf("upstream embedding %s: expected a list of numbers", jpos("embeddings", i)), Retryable: true}
		}
		m.Blocks = append(m.Blocks, Block{Kind: BlockEmbedding, Vector: e.Values, Src: jpos("embeddings", i)})
	}
	return m, nil
}

// embedWriter writes the JSON reply of an embedding protocol with write.
type embedWriter struct {
	opts  respOpts
	write func(w *embedWriter, m *Msg, vectors [][]float32) ([]byte, error)
	lost  losses
}

func (w *embedWriter) Write([]Delta) ([]Event, error) { return nil, errEmbedStream }
func (w *embedWriter) End() ([]Event, error)          { return nil, errEmbedStream }
func (w *embedWriter) Losses() []Loss                 { return w.lost.sorted() }

// JSON writes the vectors of m's embedding blocks; any other block has no
// place in the reply (a loss).
func (w *embedWriter) JSON(m *Msg) ([]byte, error) {
	var vectors [][]float32
	for i, b := range m.Blocks {
		if b.Kind != BlockEmbedding {
			src := b.Src
			if src == "" {
				src = jpos("blocks", i)
			}
			w.lost.add(LossOther, "response."+src)
			continue
		}
		vectors = append(vectors, b.Vector)
	}
	if w.opts.inputs > 0 && len(vectors) != w.opts.inputs {
		// The vectors answer the inputs by position: with one missing or
		// one too many, none can be matched to its input.
		return nil, &UpstreamError{Message: fmt.Sprintf("upstream answered %d embeddings for %d inputs", len(vectors), w.opts.inputs), Retryable: true}
	}
	return w.write(w, m, vectors)
}

func newOpenAIEmbedWriter(o respOpts) eventWriter {
	return &embedWriter{opts: o, write: writeOpenAIEmbed}
}

func newGeminiEmbedWriter(o respOpts) eventWriter {
	return &embedWriter{opts: o, write: writeGeminiEmbed}
}

func newGeminiBatchEmbedWriter(o respOpts) eventWriter {
	return &embedWriter{opts: o, write: writeGeminiBatchEmbed}
}

// writeOpenAIEmbed writes {object: list, data, model, usage}: the vectors as
// numbers, or as base64 when the client asked for it. The usage is the
// upstream's input tokens, 0 when it gave none.
func writeOpenAIEmbed(w *embedWriter, m *Msg, vectors [][]float32) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(`{"object":"list","data":[`)
	for i, v := range vectors {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"object":"embedding","index":%d,"embedding":`, i)
		if w.opts.encoding == "base64" {
			b.WriteString(strconv.Quote(base64Vector(v)))
		} else {
			appendVector(&b, v)
		}
		b.WriteByte('}')
	}
	model, _ := json.Marshal(cmp.Or(m.Model, w.opts.model))
	fmt.Fprintf(&b, `],"model":%s,"usage":{"prompt_tokens":%d,"total_tokens":%d}}`, model, m.Usage.Input, m.Usage.Input)
	return b.Bytes(), nil
}

// writeGeminiEmbed writes {embedding: {values}}: the answer to one content.
func writeGeminiEmbed(_ *embedWriter, m *Msg, vectors [][]float32) ([]byte, error) {
	if len(vectors) != 1 {
		return nil, &UpstreamError{Message: fmt.Sprintf("upstream answered %d embeddings for one content", len(vectors)), Retryable: true}
	}
	var b bytes.Buffer
	b.WriteString(`{"embedding":{"values":`)
	appendVector(&b, vectors[0])
	b.WriteByte('}')
	appendGeminiUsage(&b, m.Usage)
	b.WriteByte('}')
	return b.Bytes(), nil
}

// writeGeminiBatchEmbed writes {embeddings: [{values}]}.
func writeGeminiBatchEmbed(_ *embedWriter, m *Msg, vectors [][]float32) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(`{"embeddings":[`)
	for i, v := range vectors {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"values":`)
		appendVector(&b, v)
		b.WriteByte('}')
	}
	b.WriteByte(']')
	appendGeminiUsage(&b, m.Usage)
	b.WriteByte('}')
	return b.Bytes(), nil
}

// appendGeminiUsage writes the input tokens as usageMetadata, when the
// upstream gave them.
func appendGeminiUsage(b *bytes.Buffer, u Usage) {
	if u.Set {
		fmt.Fprintf(b, `,"usageMetadata":{"promptTokenCount":%d}`, u.Input)
	}
}

// appendVector writes v as a JSON array, each value in the shortest form
// that reads back as the same float32.
func appendVector(b *bytes.Buffer, v []float32) {
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			// Not a JSON number; no upstream sends one.
			b.WriteByte('0')
			continue
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'g', -1, 32))
	}
	b.WriteByte(']')
}

// base64Vector is v as base64 of little-endian float32s.
func base64Vector(v []float32) string {
	raw := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(raw[4*i:], math.Float32bits(x))
	}
	return base64.StdEncoding.EncodeToString(raw)
}
