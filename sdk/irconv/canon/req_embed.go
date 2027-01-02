package canon

import (
	"cmp"
	"fmt"
	"strings"
)

// The embedding protocols (CONVERT-MATRIX §9.11): OpenAI embeddings and
// Gemini embedContent / batchEmbedContents. A request is a TaskEmbed
// Request whose inputs are its user messages, one per input in order, each
// with the text parts of the input; Embed holds the options.
//
//   - openai.embeddings: input is a string or an array of strings; arrays
//     of token ids cannot be converted (RequestError). dimensions maps to
//     outputDimensionality, encoding_format is the client writer's, user
//     has no Gemini equivalent (an "other" loss).
//   - gemini.embed takes one content, gemini.batch_embed a list of
//     requests. Only text parts convert; taskType and title have no OpenAI
//     equivalent. One content of several text parts is one input: an
//     OpenAI build joins them with a newline, so inputs and vectors stay
//     one to one.
//   - An embedding request to Gemini always goes to batchEmbedContents
//     (gemini.embed has no outbound side): each of its requests names the
//     upstream model, as the API requires.

// Protocols of the embedding task.
const (
	ProtocolEmbeddings       = "openai.embeddings"
	ProtocolGeminiEmbed      = "gemini.embed"
	ProtocolGeminiBatchEmbed = "gemini.batch_embed"
)

// apiGeminiEmbed is the API of the two Gemini embedding protocols: one
// method for one content, one for a batch.
const apiGeminiEmbed = "gemini.embed"

// embedPaths are where the client gave the options of EmbedSpec, for the
// losses of a build that cannot carry one. Empty for a request a plugin
// parsed: the loss is then at the option's IR name.
type embedPaths struct {
	taskType string
	titles   []string
}

func (e *EmbedSpec) taskTypePath() string { return cmp.Or(e.paths.taskType, "embed.task_type") }

func (e *EmbedSpec) titlePath(i int) string {
	if i < len(e.paths.titles) && e.paths.titles[i] != "" {
		return e.paths.titles[i]
	}
	return jpos("embed.titles", i)
}

// keepAt is keepOther for an object whose members are at prefix ("" at
// the root of the request, else ending with a dot).
func keepAt(o jobject, prefix string, l *losses, names ...string) {
	dropUnknown(o, "", func(p string) { l.add(LossOther, prefix+strings.TrimPrefix(p, ".")) }, names...)
}

// embedInput is the user message of one input at path.
func embedInput(path string, parts []Part) Message {
	return Message{Role: RoleUser, Path: path, Parts: parts}
}

// ---------------------------------------------------------------- OpenAI

func parseOpenAIEmbed(in ParseInput, l *losses) (*Request, error) {
	o, err := decodeJObject(in.Body, "request")
	if err != nil {
		return nil, err
	}
	c := &Request{Platform: PlatformOpenAI, Task: TaskEmbed, Embed: &EmbedSpec{}}
	for _, k := range members(o) {
		v := o[k]
		switch k {
		case "model":
			c.Model, err = jnonempty(v, k)
		case "input":
			c.Msgs, err = openAIEmbedInputs(v)
		case "dimensions":
			c.Embed.Dimensions, err = jint(v, k, 1, 1<<31-1)
		case "encoding_format":
			c.Embed.EncodingFormat, err = jstr(v, k)
			if err == nil && c.Embed.EncodingFormat != "float" && c.Embed.EncodingFormat != "base64" {
				err = cfail(k, "expected float or base64")
			}
		case "user":
			err = c.stringParam(k, k, v)
		default:
			l.add(LossOther, k)
		}
		if err != nil {
			return nil, err
		}
	}
	switch {
	case c.Model == "":
		return nil, cfail("model", "expected nonempty string")
	case len(c.Msgs) == 0:
		return nil, cfail("input", "at least one input is required")
	}
	return c, nil
}

// openAIEmbedInputs reads input: a string, or an array of strings.
func openAIEmbedInputs(v any) ([]Message, error) {
	if s, ok := v.(string); ok {
		return []Message{embedInput("input", []Part{textPart(s, "input")})}, nil
	}
	list, err := jlist(v, "input")
	if err != nil {
		return nil, cfail("input", "expected string or string array")
	}
	out := make([]Message, 0, len(list))
	for i, x := range list {
		path := jpos("input", i)
		s, ok := x.(string)
		if !ok {
			// An array of token ids (or of arrays of them): no other
			// protocol embeds tokens.
			return nil, cfail(path, "token arrays cannot be converted")
		}
		out = append(out, embedInput(path, []Part{textPart(s, path)}))
	}
	return out, nil
}

func buildOpenAIEmbed(c *Request, _ buildOpts, l *losses) (any, error) {
	inputs, err := embedTexts(c, l, "\n")
	if err != nil {
		return nil, err
	}
	out := jobject{"model": c.Model, "input": inputs}
	if e := c.Embed; e != nil {
		if e.Dimensions > 0 {
			out["dimensions"] = e.Dimensions
		}
		if e.TaskType != "" {
			l.add(LossOther, e.taskTypePath())
		}
		for i, t := range e.Titles {
			if t != "" {
				l.add(LossOther, e.titlePath(i))
			}
		}
	}
	if p, ok := c.take("user"); ok {
		out["user"] = p.Value
	}
	return out, nil
}

// embedTexts returns the text of each input, its parts joined by sep; a
// part that is not text is left out (an "other" loss).
func embedTexts(c *Request, l *losses, sep string) ([]any, error) {
	if len(c.Msgs) == 0 {
		return nil, cfail("input", "at least one input is required")
	}
	out := make([]any, 0, len(c.Msgs))
	for _, m := range c.Msgs {
		var texts []string
		for _, p := range m.Parts {
			if p.Kind != PartText {
				l.add(LossOther, p.Path)
				continue
			}
			texts = append(texts, p.Text)
		}
		out = append(out, strings.Join(texts, sep))
	}
	return out, nil
}

// ---------------------------------------------------------------- Gemini

// parseGeminiEmbed reads an embedContent request: one content.
func parseGeminiEmbed(in ParseInput, l *losses) (*Request, error) {
	o, err := decodeJObject(in.Body, "request")
	if err != nil {
		return nil, err
	}
	c := &Request{Platform: PlatformGemini, Task: TaskEmbed, Embed: &EmbedSpec{}}
	r := geminiEmbedReq{c: c, l: l, model: in.PathParams[ParamModel]}
	if err := r.read(o, ""); err != nil {
		return nil, err
	}
	return c, nil
}

// parseGeminiBatchEmbed reads a batchEmbedContents request: its requests,
// one input each. The options of IR v1 are one for all inputs: taskType is
// the first request's that gives one (a later other value is lost); every
// request must ask for the same outputDimensionality.
func parseGeminiBatchEmbed(in ParseInput, l *losses) (*Request, error) {
	o, err := decodeJObject(in.Body, "request")
	if err != nil {
		return nil, err
	}
	keepAt(o, "", l, "requests")
	list, err := jlist(o["requests"], "requests")
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, cfail("requests", "at least one request is required")
	}
	c := &Request{Platform: PlatformGemini, Task: TaskEmbed, Embed: &EmbedSpec{}}
	r := geminiEmbedReq{c: c, l: l, model: in.PathParams[ParamModel]}
	for i, x := range list {
		path := jpos("requests", i)
		ro, err := jobj(x, path)
		if err != nil {
			return nil, err
		}
		if err := r.read(ro, path+"."); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// geminiEmbedReq reads the requests of one embedding request.
type geminiEmbedReq struct {
	c     *Request
	l     *losses
	model string // the path's
}

// read reads one {model?, content, taskType?, title?,
// outputDimensionality?} whose members are at prefix.
func (r *geminiEmbedReq) read(o jobject, prefix string) error {
	e := r.c.Embed
	keepAt(o, prefix, r.l, "model", "content", "taskType", "title", "outputDimensionality")
	if v, ok := o["model"]; ok {
		m, err := jstr(v, prefix+"model")
		if err != nil {
			return err
		}
		if r.model != "" && strings.TrimPrefix(m, "models/") != r.model {
			// The upstream model is the path's; another one here is not
			// carried.
			r.l.add(LossOther, prefix+"model")
		}
	}
	cv, ok := o["content"]
	if !ok {
		return cfail(prefix+"content", "expected object")
	}
	parts, err := r.content(cv, prefix+"content")
	if err != nil {
		return err
	}
	r.c.Msgs = append(r.c.Msgs, embedInput(prefix+"content", parts))
	n := len(r.c.Msgs) - 1
	if v, ok := o["taskType"]; ok {
		s, err := jstr(v, prefix+"taskType")
		if err != nil {
			return err
		}
		switch {
		case e.TaskType == "":
			e.TaskType, e.paths.taskType = s, prefix+"taskType"
		case s != e.TaskType:
			r.l.add(LossOther, prefix+"taskType")
		}
	}
	var d int64
	if v, ok := o["outputDimensionality"]; ok {
		if d, err = jint(v, prefix+"outputDimensionality", 1, 1<<31-1); err != nil {
			return err
		}
	}
	switch {
	case n == 0:
		e.Dimensions = d
	case d != e.Dimensions:
		// One request of the other protocols has one dimensions: vectors of
		// different sizes (or of the default size beside a given one)
		// cannot be asked for at once.
		return cfail(prefix+"outputDimensionality", "every request must ask for the same outputDimensionality")
	}
	if v, ok := o["title"]; ok {
		s, err := jstr(v, prefix+"title")
		if err != nil {
			return err
		}
		if s != "" {
			for len(e.Titles) < n {
				e.Titles, e.paths.titles = append(e.Titles, ""), append(e.paths.titles, "")
			}
			e.Titles, e.paths.titles = append(e.Titles, s), append(e.paths.titles, prefix+"title")
		}
	}
	return nil
}

// content reads {parts: [{text}], role?}: text parts only.
func (r *geminiEmbedReq) content(v any, path string) ([]Part, error) {
	o, err := jobj(v, path)
	if err != nil {
		return nil, err
	}
	keepOther(o, path, r.l, "parts", "role")
	list, err := jlist(o["parts"], path+".parts")
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, cfail(path+".parts", "at least one part is required")
	}
	parts := make([]Part, 0, len(list))
	for i, x := range list {
		pp := jpos(path+".parts", i)
		po, err := jobj(x, pp)
		if err != nil {
			return nil, err
		}
		tv, ok := po["text"]
		if !ok {
			return nil, cfail(pp, "only text parts can be converted")
		}
		keepOther(po, pp, r.l, "text")
		s, err := jstr(tv, pp+".text")
		if err != nil {
			return nil, err
		}
		parts = append(parts, textPart(s, pp))
	}
	return parts, nil
}

// buildGeminiBatchEmbed writes a batchEmbedContents request: one request
// per input, each naming the upstream model.
func buildGeminiBatchEmbed(c *Request, opt buildOpts, l *losses) (any, error) {
	if len(c.Msgs) == 0 {
		return nil, cfail("input", "at least one input is required")
	}
	model := "models/" + cmp.Or(opt.UpstreamModel, c.Model)
	e := c.Embed
	if e == nil {
		e = &EmbedSpec{}
	}
	reqs := make([]any, 0, len(c.Msgs))
	for i, m := range c.Msgs {
		var parts []any
		for _, p := range m.Parts {
			if p.Kind != PartText {
				l.add(LossOther, p.Path)
				continue
			}
			parts = append(parts, jobject{"text": p.Text})
		}
		if len(parts) == 0 {
			return nil, cfail(m.Path, fmt.Sprintf("input %d has no text", i))
		}
		r := jobject{"model": model, "content": jobject{"parts": parts}}
		if e.TaskType != "" {
			r["taskType"] = e.TaskType
		}
		if i < len(e.Titles) && e.Titles[i] != "" {
			r["title"] = e.Titles[i]
		}
		if e.Dimensions > 0 {
			r["outputDimensionality"] = e.Dimensions
		}
		reqs = append(reqs, r)
	}
	return jobject{"requests": reqs}, nil
}
