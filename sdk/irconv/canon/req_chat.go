package canon

import (
	"fmt"
	"slices"
	"strings"
)

// ---------------------------------------------------------------- parse

// chatParser reads an OpenAI chat request into a Request.
type chatParser struct {
	c *Request
	l *losses
	// legacy are the legacy function calls still waiting for their
	// function message.
	legacy []legacyCall
}

func parseChatRequest(req ParseInput, l *losses) (*Request, error) {
	in, err := decodeJObject(req.Body, "request")
	if err != nil {
		return nil, err
	}
	p := &chatParser{c: &Request{Platform: PlatformOpenAI, LastIsTurn: true}, l: l}
	for _, k := range members(in) {
		if err := p.member(k, in[k]); err != nil {
			return nil, err
		}
	}
	if p.c.Model == "" {
		return nil, cfail("model", "expected nonempty string")
	}
	if p.c.Msgs == nil {
		return nil, cfail("messages", "at least one message is required")
	}
	if err := p.maxTokens(in); err != nil {
		return nil, err
	}
	_, hasTools := in["tools"]
	if _, ok := in["functions"]; ok && !hasTools {
		p.c.Reply.LegacyFunctions = true
	}
	return p.c, nil
}

// member reads one top-level member.
func (p *chatParser) member(k string, v any) (err error) {
	c := p.c
	switch k {
	case "model":
		c.Model, err = jnonempty(v, k)
	case "messages":
		err = p.messages(v)
	case "max_tokens", "max_completion_tokens":
		// maxTokens, once both are known
	case "stream":
		c.Stream, err = jbool(v, k)
	case "stream_options":
		err = p.streamOptions(v)
	case "temperature", "top_p":
		err = c.numberParam(k, k, v)
	case "stop":
		err = c.stopParam(k, v)
	case "n":
		if i, e := jint(v, k, 1, 1); e != nil || i != 1 {
			err = cfail(k, "only one completion has an equivalent")
		}
	case "user", "safety_identifier", "service_tier", "prompt_cache_key", "prompt_cache_retention", "verbosity":
		err = c.stringParam(k, k, v)
	case "prompt_cache_options", "moderation", "metadata":
		if _, err = jobj(v, k); err == nil {
			c.param(k, k, v)
		}
	case "parallel_tool_calls":
		err = c.boolParam(k, k, v)
	case "seed", "presence_penalty", "frequency_penalty":
		// Gemini takes them; a penalty of 0 is the default.
		if !isZero(v) || k == "seed" {
			err = c.numberParam(k, k, v)
		}
	case "store":
		// Chat does not store by default.
		if b, e := jbool(v, k); e != nil || b {
			c.param(k, k, v)
		}
	case "reasoning_effort":
		c.Reasoning, err = readReasoningEffort(v, k)
	case "response_format":
		c.Format, err = p.responseFormat(v)
	case "tools":
		err = p.tools(v)
	case "functions":
		err = p.functions(v)
	case "web_search_options":
		err = p.webSearch(v)
	case "tool_choice":
		// It wins over the legacy function_call, read before it.
		if c.Choice != nil {
			p.l.add(LossTool, c.Choice.Path)
		}
		c.Choice, err = readToolChoice(v, k, p.l, true)
	case "function_call":
		err = p.functionCall(v)
	case "audio":
		err = cfail(k, "audio output cannot be converted")
	case "modalities":
		err = p.modalities(v)
	default:
		// Penalties, seed, logprobs, ... (unless neutral) and unknown
		// members: no target takes them.
		if neutral, ok := chatDropped[k]; !ok || !neutral(v) {
			p.l.add(LossOther, k)
		}
	}
	return err
}

// maxTokens reads max_completion_tokens or its deprecated alias max_tokens;
// when both differ max_completion_tokens wins.
func (p *chatParser) maxTokens(in jobject) error {
	a, hasA := in["max_completion_tokens"]
	b, hasB := in["max_tokens"]
	switch {
	case hasA:
		if hasB && fmt.Sprint(a) != fmt.Sprint(b) {
			p.l.add(LossOther, "max_tokens")
		}
		return p.c.maxTokensParam("max_completion_tokens", a)
	case hasB:
		return p.c.maxTokensParam("max_tokens", b)
	}
	return nil
}

func (p *chatParser) streamOptions(v any) error {
	o, err := jobj(v, "stream_options")
	if err != nil {
		return err
	}
	keepOther(o, "stream_options", p.l, "include_usage", "include_obfuscation")
	if x, ok := o["include_usage"]; ok {
		if p.c.Reply.IncludeUsage, err = jbool(x, "stream_options.include_usage"); err != nil {
			return err
		}
	}
	return p.c.obfuscationParam(o)
}

func (p *chatParser) modalities(v any) error {
	mods, _ := v.([]any)
	if slices.Contains(mods, any("audio")) {
		return cfail("modalities", "audio output cannot be converted")
	}
	if len(mods) != 1 || mods[0] != "text" {
		p.l.add(LossOther, "modalities")
	}
	return nil
}

func (p *chatParser) responseFormat(v any) (*Format, error) {
	const path = "response_format"
	rf, err := jobj(v, path)
	if err != nil {
		return nil, err
	}
	f := &Format{Path: path}
	switch rf["type"] {
	case "text", "json_object":
		keepOther(rf, path, p.l, "type")
		f.Type = rf["type"].(string)
		return f, nil
	case "json_schema":
		keepOther(rf, path, p.l, "type", "json_schema")
		js, err := jobj(rf["json_schema"], path+".json_schema")
		if err != nil {
			return nil, err
		}
		f.Type, f.Path = "json_schema", path+".json_schema"
		return f, readSchemaFormat(js, f.Path, p.l, f)
	}
	return nil, cfail(path+".type", "expected text, json_object or json_schema")
}

func (p *chatParser) tools(v any) error {
	tools, err := jlist(v, "tools")
	if err != nil {
		return err
	}
	for i, tv := range tools {
		path := jpos("tools", i)
		o, err := jobj(tv, path)
		if err != nil {
			return err
		}
		var t Tool
		switch o["type"] {
		case ToolFunction:
			keepOther(o, path, p.l, "type", "function")
			fn, e := jobj(o["function"], path+".function")
			if e != nil {
				return e
			}
			t, err = readFunctionTool(fn, path+".function", p.l)
		case ToolCustom:
			keepOther(o, path, p.l, "type", "custom")
			ct, e := jobj(o["custom"], path+".custom")
			if e != nil {
				return e
			}
			t, err = readCustomTool(ct, path+".custom", p.l, true)
		default:
			p.l.add(LossTool, path)
			continue
		}
		if err != nil {
			return err
		}
		t.Path = path
		p.c.Tools = append(p.c.Tools, t)
	}
	return nil
}

// functions reads the legacy function definitions.
func (p *chatParser) functions(v any) error {
	fns, err := jlist(v, "functions")
	if err != nil {
		return err
	}
	for i, fv := range fns {
		path := jpos("functions", i)
		fn, err := jobj(fv, path)
		if err != nil {
			return err
		}
		t, err := readFunctionTool(fn, path, p.l)
		if err != nil {
			return err
		}
		p.c.Tools = append(p.c.Tools, t)
	}
	return nil
}

// functionCall reads the legacy function_call choice.
func (p *chatParser) functionCall(v any) error {
	const path = "function_call"
	if s, isStr := v.(string); isStr {
		if s != "none" && s != "auto" {
			return cfail(path, "expected none, auto or a function")
		}
		p.c.Choice = &Choice{Path: path, Mode: s}
		return nil
	}
	o, err := jobj(v, path)
	if err != nil {
		return err
	}
	keepOther(o, path, p.l, "name")
	name, err := jnonempty(o["name"], path+".name")
	p.c.Choice = &Choice{Path: path, Mode: "tool", Name: name}
	return err
}

// webSearch reads web_search_options as a web search tool.
func (p *chatParser) webSearch(v any) error {
	const path = "web_search_options"
	o, err := jobj(v, path)
	if err != nil {
		return err
	}
	keepOther(o, path, p.l, "search_context_size", "user_location")
	t := Tool{Path: path, Kind: ToolWebSearch, Details: toolDetails(o, path, "search_context_size")}
	if lv, ok := o["user_location"]; ok {
		lp := path + ".user_location"
		loc, err := jobj(lv, lp)
		if err != nil {
			return err
		}
		keepOther(loc, lp, p.l, "type", "approximate")
		if a, ok := loc["approximate"]; ok {
			ao, err := jobj(a, lp+".approximate")
			if err != nil {
				return err
			}
			if t.Location, err = readLocation(ao, lp+".approximate", p.l); err != nil {
				return err
			}
		}
	}
	p.c.Tools = append(p.c.Tools, t)
	return nil
}

func (p *chatParser) messages(v any) error {
	msgs, err := jlist(v, "messages")
	if err != nil {
		return err
	}
	if len(msgs) == 0 {
		return cfail("messages", "at least one message is required")
	}
	p.c.Msgs = []Message{}
	for i, mv := range msgs {
		path := jpos("messages", i)
		msg, err := jobj(mv, path)
		if err != nil {
			return err
		}
		role, err := jnonempty(msg["role"], path+".role")
		if err != nil {
			return err
		}
		m := Message{Role: role, Path: path}
		switch role {
		case RoleSystem, RoleDeveloper, RoleUser:
			keepOther(msg, path, p.l, "role", "content")
			m.Parts, err = p.content(msg["content"], path+".content")
		case RoleAssistant:
			m.Parts, err = p.assistant(msg, path, i)
		case RoleTool:
			m.Parts, err = p.toolResult(msg, path)
		case "function":
			m.Role = RoleTool
			m.Parts, err = p.functionResult(msg, path)
		default:
			err = cfail(path+".role", "role is not converted")
		}
		if err != nil {
			return err
		}
		if m.Parts != nil {
			p.c.Msgs = append(p.c.Msgs, m)
		}
	}
	return nil
}

// content reads a message content: a string or text, image and file parts.
func (p *chatParser) content(v any, path string) ([]Part, error) {
	if v == nil {
		return []Part{}, nil
	}
	s, list, isStr, err := textOrParts(v, path)
	if err != nil || isStr {
		return []Part{textPart(s, path)}, err
	}
	parts := []Part{}
	for i, pv := range list {
		pp := jpos(path, i)
		o, err := jobj(pv, pp)
		if err != nil {
			return nil, err
		}
		part, ok, err := p.part(o, pp)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if b, ok := o["prompt_cache_breakpoint"]; ok {
			part.Cache = &Param{Name: "prompt_cache_breakpoint", Path: pp + ".prompt_cache_breakpoint", Value: b}
		}
		parts = append(parts, part)
	}
	return parts, nil
}

// part reads one content part; ok is false for a part left out.
func (p *chatParser) part(o jobject, path string) (Part, bool, error) {
	part := Part{Path: path}
	var err error
	switch o["type"] {
	case "text":
		keepOther(o, path, p.l, "type", "text", "prompt_cache_breakpoint")
		part.Text, err = jstr(o["text"], path+".text")
	case "refusal":
		keepOther(o, path, p.l, "type", "refusal")
		part.Kind = PartRefusal
		part.Text, err = jstr(o["refusal"], path+".refusal")
	case "image_url":
		keepOther(o, path, p.l, "type", "image_url", "prompt_cache_breakpoint")
		part.Kind = PartImage
		err = p.image(o["image_url"], path+".image_url", &part)
	case "file":
		keepOther(o, path, p.l, "type", "file", "prompt_cache_breakpoint")
		part.Kind = PartFile
		err = p.file(o["file"], path+".file", &part)
	case "input_audio":
		keepOther(o, path, p.l, "type", "input_audio", "prompt_cache_breakpoint")
		part.Kind = PartFile
		err = p.audio(o["input_audio"], path+".input_audio", &part)
	default:
		// part types added later
		p.l.add(LossOther, path)
		return part, false, nil
	}
	return part, true, err
}

func (p *chatParser) image(v any, path string, part *Part) error {
	img, err := jobj(v, path)
	if err != nil {
		return err
	}
	keepOther(img, path, p.l, "url", "detail")
	if part.URL, err = jnonempty(img["url"], path+".url"); err != nil {
		return err
	}
	if d, ok := img["detail"]; ok {
		part.Detail = readImageDetail(d, path+".detail", p.l)
	}
	return nil
}

// audio reads input audio as a file part holding an audio data URL.
func (p *chatParser) audio(v any, path string, part *Part) error {
	a, err := jobj(v, path)
	if err != nil {
		return err
	}
	keepOther(a, path, p.l, "data", "format")
	data, err := jnonempty(a["data"], path+".data")
	if err != nil {
		return err
	}
	format, err := jnonempty(a["format"], path+".format")
	if err != nil {
		return err
	}
	mt := "audio/" + strings.ToLower(format)
	if format == "mp3" {
		mt = "audio/mpeg"
	}
	part.Data = dataURL(mt, data)
	return nil
}

func (p *chatParser) file(v any, path string, part *Part) error {
	f, err := jobj(v, path)
	if err != nil {
		return err
	}
	keepOther(f, path, p.l, "file_id", "file_data", "filename")
	if err = optStrings(f, path, map[string]*string{"file_id": &part.FileID, "file_data": &part.Data, "filename": &part.Filename}); err != nil {
		return err
	}
	if part.FileID == "" && part.Data == "" {
		return cfail(path, "file_id or file_data is required")
	}
	return nil
}

// assistant reads an assistant message: content, refusal, tool calls and
// the legacy function_call. The reasoning chat-compatible upstreams put in
// reasoning_content or reasoning comes first, as thinking parts.
func (p *chatParser) assistant(msg jobject, path string, index int) ([]Part, error) {
	var thinking []Part
	for _, k := range []string{"reasoning_content", "reasoning"} {
		if v, ok := msg[k]; ok && !isEmpty(v) {
			text, _ := v.(string)
			thinking = append(thinking, thinkingPart(path+"."+k, text, ""))
		}
		delete(msg, k)
	}
	keepOther(msg, path, p.l, "role", "content", "refusal", "tool_calls", "function_call")
	parts, err := p.content(msg["content"], path+".content")
	if err != nil {
		return nil, err
	}
	if len(thinking) > 0 {
		parts = append(thinking, parts...)
	}
	if r, ok := msg["refusal"]; ok {
		s, err := jstr(r, path+".refusal")
		if err != nil {
			return nil, err
		}
		if s != "" {
			parts = append(parts, Part{Kind: PartRefusal, Text: s, Path: path + ".refusal"})
		}
	}
	if tc, ok := msg["tool_calls"]; ok {
		calls, err := p.toolCalls(tc, path+".tool_calls")
		if err != nil {
			return nil, err
		}
		parts = append(parts, calls...)
	}
	if fc, ok := msg["function_call"]; ok {
		call, err := p.legacyCall(fc, path+".function_call", index)
		if err != nil {
			return nil, err
		}
		parts = append(parts, call)
	}
	return parts, nil
}

func (p *chatParser) toolCalls(v any, path string) ([]Part, error) {
	calls, err := jlist(v, path)
	if err != nil {
		return nil, err
	}
	parts := make([]Part, 0, len(calls))
	for i, cv := range calls {
		cp := jpos(path, i)
		call, err := jobj(cv, cp)
		if err != nil {
			return nil, err
		}
		typ, _ := call["type"].(string)
		field := "arguments"
		switch typ {
		case ToolFunction:
		case ToolCustom:
			field = "input"
		default:
			p.l.add(LossTool, cp)
			continue
		}
		keepOther(call, cp, p.l, "id", "type", typ)
		id, err := jnonempty(call["id"], cp+".id")
		if err != nil {
			return nil, err
		}
		inner, err := jobj(call[typ], cp+"."+typ)
		if err != nil {
			return nil, err
		}
		keepOther(inner, cp+"."+typ, p.l, "name", field)
		name, err := jnonempty(inner["name"], cp+"."+typ+".name")
		if err != nil {
			return nil, err
		}
		arg, err := jstr(inner[field], cp+"."+typ+"."+field)
		if err != nil {
			return nil, err
		}
		parts = append(parts, Part{Kind: PartToolCall, Path: cp, Call: &Call{ID: id, Name: name, Kind: typ, Args: arg}})
	}
	return parts, nil
}

// legacyCall reads the function_call of the assistant message at index.
// Legacy calls have no id; the function message answering one is matched
// by name.
func (p *chatParser) legacyCall(v any, path string, index int) (Part, error) {
	fn, err := jobj(v, path)
	if err != nil {
		return Part{}, err
	}
	keepOther(fn, path, p.l, "name", "arguments")
	name, err := jnonempty(fn["name"], path+".name")
	if err != nil {
		return Part{}, err
	}
	args, err := jstr(fn["arguments"], path+".arguments")
	if err != nil {
		return Part{}, err
	}
	id := fmt.Sprintf("call_legacy_%d", index)
	p.legacy = append(p.legacy, legacyCall{name: name, id: id})
	return Part{Kind: PartToolCall, Path: path, Call: &Call{ID: id, Name: name, Kind: ToolFunction, Args: args}}, nil
}

func (p *chatParser) toolResult(msg jobject, path string) ([]Part, error) {
	keepOther(msg, path, p.l, "role", "content", "tool_call_id")
	id, err := jnonempty(msg["tool_call_id"], path+".tool_call_id")
	if err != nil {
		return nil, err
	}
	parts, err := p.content(msg["content"], path+".content")
	if err != nil {
		return nil, err
	}
	return []Part{{Kind: PartToolResult, Path: path, Result: &Result{ID: id, Parts: parts}}}, nil
}

// functionResult reads a legacy function message as the result of the
// latest earlier function_call with its name still unanswered; without one
// the result is a tool loss.
func (p *chatParser) functionResult(msg jobject, path string) ([]Part, error) {
	keepOther(msg, path, p.l, "role", "content", "name")
	name, err := jnonempty(msg["name"], path+".name")
	if err != nil {
		return nil, err
	}
	j := len(p.legacy) - 1
	for j >= 0 && p.legacy[j].name != name {
		j--
	}
	if j < 0 {
		p.l.add(LossTool, path)
		return nil, nil
	}
	id := p.legacy[j].id
	p.legacy = slices.Delete(p.legacy, j, j+1)
	parts, err := p.content(msg["content"], path+".content")
	if err != nil {
		return nil, err
	}
	return []Part{{Kind: PartToolResult, Path: path, Result: &Result{ID: id, Parts: parts}}}, nil
}

// ---------------------------------------------------------------- build

// chatStopLimit is the most stop sequences chat accepts.
const chatStopLimit = 4

// chatBuilder writes a Request as an OpenAI chat request.
type chatBuilder struct {
	c    *Request
	l    *losses
	opt  buildOpts
	msgs []any
	// moved are tool result parts chat tool messages cannot hold (images,
	// files), waiting for the user message after the tool messages.
	moved []any
}

// buildChatRequest writes a chat request. The output limit goes under
// max_completion_tokens whoever the client is: OpenAI's reasoning models
// refuse max_tokens.
func buildChatRequest(c *Request, opt buildOpts, l *losses) (any, error) {
	b := &chatBuilder{c: c, l: l, opt: opt}
	out := jobject{"model": c.Model}
	if c.MaxTokens > 0 {
		out["max_completion_tokens"] = c.MaxTokens
	}
	obfuscation, hasObfuscation := c.take("include_obfuscation")
	if c.Stream {
		// Billing needs the usage of a stream (CONVERT-MATRIX §9.1).
		out["stream"] = true
		so := jobject{"include_usage": true}
		if hasObfuscation {
			so["include_obfuscation"] = obfuscation.Value
		}
		out["stream_options"] = so
	}
	b.params(out)
	b.tools(out)
	b.messages()
	out["messages"] = b.msgs
	return out, nil
}

func (b *chatBuilder) params(out jobject) {
	c := b.c
	takeOpenAIParams(c, out, append(openAIShared, "verbosity", "seed", "presence_penalty", "frequency_penalty")...)
	if p, ok := c.take("top_logprobs"); ok {
		out["logprobs"] = true
		out["top_logprobs"] = p.Value
	}
	if p, ok := c.take("stop"); ok {
		stops := p.Value.([]any)
		if len(stops) > chatStopLimit {
			b.l.add(LossOther, p.Path)
			stops = stops[:chatStopLimit]
		}
		out["stop"] = stops
	}
	if c.Reasoning != nil {
		out["reasoning_effort"] = c.Reasoning.Effort
	}
	if f := openAIFormat(c, b.l); f != nil {
		rf := jobject{"type": f["type"]}
		if f["type"] == FormatJSONSchema {
			delete(f, "type")
			rf["json_schema"] = f
		}
		out["response_format"] = rf
	}
}

func (b *chatBuilder) tools(out jobject) {
	var tools []any
	for _, t := range b.c.Tools {
		switch t.Kind {
		case "web_search":
			// Only the search models take web_search_options; any other
			// refuses the request.
			if !b.searchModel() {
				b.l.add(LossTool, t.Path)
				continue
			}
			out["web_search_options"] = b.webSearch(t)
		case ToolCustom:
			ct := jobject{"name": t.Name}
			b.toolFields(t, ct, func(d Param) bool {
				if d.Name != "format" {
					return false
				}
				f := d.Value.(jobject)
				ct["format"] = jobject{"type": "grammar", "grammar": jobject{"syntax": f["syntax"], "definition": f["definition"]}}
				return true
			})
			tools = append(tools, jobject{"type": ToolCustom, ToolCustom: ct})
		default:
			fn := jobject{"name": t.Name}
			if t.Schema != nil {
				fn["parameters"] = t.Schema
			}
			b.toolFields(t, fn, func(d Param) bool {
				if d.Name == "strict" {
					fn["strict"] = d.Value
				}
				return d.Name == "strict"
			})
			tools = append(tools, jobject{"type": ToolFunction, ToolFunction: fn})
		}
	}
	if len(tools) > 0 {
		out["tools"] = tools
	}
	switch ch := b.c.Choice; {
	case ch == nil:
	case len(tools) > 0:
		out["tool_choice"] = writeToolChoice(b.c, ch, true)
	case ch.Mode == ChoiceNone || ch.Mode == ChoiceAuto:
		// Chat refuses a tool_choice without tools; with none there is
		// nothing to choose from either way.
	default:
		b.l.add(LossTool, ch.Path)
	}
}

// searchModel reports whether the request goes upstream to one of
// OpenAI's search models (gpt-4o-search-preview, ...).
func (b *chatBuilder) searchModel() bool {
	model := b.opt.UpstreamModel
	if model == "" {
		model = b.c.Model
	}
	return strings.Contains(strings.ToLower(model), "search")
}

// toolFields writes the description of t into o and offers each detail to
// take; a detail it does not take is lost.
func (b *chatBuilder) toolFields(t Tool, o jobject, take func(Param) bool) {
	if t.Description != "" {
		o["description"] = t.Description
	}
	for _, d := range t.Details {
		if !take(d) {
			b.l.add(LossOther, d.Path)
		}
	}
}

func (b *chatBuilder) webSearch(t Tool) jobject {
	ws := jobject{}
	b.toolFields(t, jobject{}, func(d Param) bool {
		if d.Name == "search_context_size" {
			ws[d.Name] = d.Value
		}
		return d.Name == "search_context_size"
	})
	if len(t.Location) > 0 {
		ws["user_location"] = jobject{"type": "approximate", "approximate": locationFields(jobject{}, t.Location)}
	}
	return ws
}

func (b *chatBuilder) messages() {
	for _, p := range b.c.System {
		if p.Cache != nil {
			b.l.add(LossOther, p.Cache.Path)
		}
	}
	if sys := texts(b.c.System, "\n\n"); sys != "" {
		b.emit(jobject{"role": RoleSystem, "content": sys})
	}
	if needsJSONWord(b.c) {
		b.emit(jobject{"role": RoleSystem, "content": jsonWordNote})
	}
	for _, m := range b.c.Msgs {
		switch m.Role {
		case RoleTool:
			b.toolMessage(m.Parts[0])
		case RoleAssistant:
			b.assistant(m)
		default:
			b.emit(jobject{"role": m.Role, "content": b.content(m.Parts)})
		}
	}
	b.flushMoved()
}

// emit appends a message other than a tool message, after the user message
// carrying what earlier tool messages could not.
func (b *chatBuilder) emit(msg jobject) {
	b.flushMoved()
	b.msgs = append(b.msgs, msg)
}

func (b *chatBuilder) flushMoved() {
	if len(b.moved) == 0 {
		return
	}
	note := jobject{"type": "text", "text": "Content returned by the tool calls above:"}
	b.msgs = append(b.msgs, jobject{"role": RoleUser, "content": append([]any{note}, b.moved...)})
	b.moved = nil
}

// content returns a string for one plain text part, parts otherwise.
func (b *chatBuilder) content(parts []Part) any {
	if len(parts) == 1 && onlyText(parts) {
		return parts[0].Text
	}
	out := []any{}
	for _, p := range parts {
		if o := b.part(p); o != nil {
			out = append(out, o)
		}
	}
	return out
}

// part writes one user content part, nil when it is left out.
func (b *chatBuilder) part(p Part) jobject {
	var o jobject
	switch p.Kind {
	case PartText, PartRefusal:
		o = jobject{"type": "text", "text": p.Text}
	case PartImage:
		if p.URL == "" || !openAIImage(p.URL) {
			b.l.add(LossImage, p.Path)
			return nil
		}
		img := jobject{"url": p.URL}
		if p.Detail != nil {
			img["detail"] = p.Detail.Value
		}
		o = jobject{"type": "image_url", "image_url": img}
	case PartFile:
		if mt, data, ok := parseDataURL(p.Data); ok && strings.HasPrefix(mediaType(mt), "audio/") {
			return b.audio(p, mediaType(mt), data)
		}
		if p.Data == "" && p.FileID == "" {
			b.l.add(LossOther, p.Path) // a file URL
			return nil
		}
		f := jobject{}
		setNonEmpty(f, map[string]string{"file_data": p.Data, "file_id": p.FileID, "filename": p.Filename})
		o = jobject{"type": "file", "file": f}
	default:
		b.l.add(partLossCategory(p), p.Path)
		return nil
	}
	b.cache(p, o)
	return o
}

// chatAudioFormats are the input_audio formats of chat, by media type.
var chatAudioFormats = map[string]string{"audio/wav": "wav", "audio/x-wav": "wav", "audio/wave": "wav",
	"audio/mpeg": "mp3", "audio/mp3": "mp3"}

// audio writes audio data as input_audio; chat takes wav and mp3 only.
func (b *chatBuilder) audio(p Part, mt, data string) jobject {
	format, ok := chatAudioFormats[mt]
	if !ok {
		b.l.add(LossOther, p.Path)
		return nil
	}
	o := jobject{"type": "input_audio", "input_audio": jobject{"data": data, "format": format}}
	b.cache(p, o)
	return o
}

// cache carries a cache mark onto a chat part: prompt_cache_breakpoint on
// any part, an Anthropic cache_control on text (CONVERT-MATRIX D7).
func (b *chatBuilder) cache(p Part, o jobject) {
	switch {
	case p.Cache == nil:
	case p.Cache.Name == "prompt_cache_breakpoint" || o["type"] == "text":
		o[p.Cache.Name] = p.Cache.Value
	default:
		b.l.add(LossOther, p.Cache.Path)
	}
}

// assistant writes an assistant message.
func (b *chatBuilder) assistant(m Message) {
	var content, refusal []Part
	var calls []any
	for _, p := range m.Parts {
		switch p.Kind {
		case PartText:
			content = append(content, p)
		case PartRefusal:
			refusal = append(refusal, p)
		case PartToolCall:
			calls = append(calls, b.toolCall(p))
		default:
			b.l.add(partLossCategory(p), p.Path)
		}
	}
	msg := jobject{"role": RoleAssistant, "content": nil}
	if len(content) > 0 {
		msg["content"] = b.content(content)
	}
	if len(refusal) > 0 {
		msg["refusal"] = texts(refusal, "")
	}
	if len(calls) > 0 {
		msg["tool_calls"] = calls
	}
	b.emit(msg)
}

func (b *chatBuilder) toolCall(p Part) jobject {
	call := p.Call
	if call.Kind == ToolCustom {
		return jobject{"id": call.ID, "type": ToolCustom, ToolCustom: jobject{"name": call.Name, "input": call.Args}}
	}
	return jobject{"id": call.ID, "type": ToolFunction, ToolFunction: jobject{"name": call.Name, "arguments": openAIArgs(call.Args, p.Path, b.l)}}
}

// toolMessage writes a tool result. Chat tool messages hold text only:
// images and files move to a user message after the tool messages (an
// "other" loss, the position changes) and is_error is lost.
func (b *chatBuilder) toolMessage(p Part) {
	r := p.Result
	if r.IsError && r.ErrorPath != "" {
		// (a result the normalize rules made up has no path: no loss)
		b.l.add(LossOther, r.ErrorPath)
	}
	var text []Part
	for _, part := range r.Parts {
		if part.Kind == PartText || part.Kind == PartRefusal {
			text = append(text, part)
			continue
		}
		if o := b.part(part); o != nil {
			b.l.add(LossOther, part.Path)
			b.moved = append(b.moved, o)
		}
	}
	var content any = ""
	if len(text) > 0 {
		content = b.content(text)
	}
	b.msgs = append(b.msgs, jobject{"role": RoleTool, "tool_call_id": r.ID, "content": content})
}
