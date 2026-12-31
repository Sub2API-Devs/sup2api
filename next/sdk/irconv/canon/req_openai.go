package canon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// Request shapes OpenAI chat and OpenAI responses share up to nesting:
// chat nests a tool definition under "function"/"custom" and a json_schema
// format under "json_schema", responses keeps them flat. The readers take
// the object holding the fields; the writers return the flat form.

// openAIImageDetails are the image detail values OpenAI accepts.
var openAIImageDetails = map[string]bool{"auto": true, "low": true, "high": true, "original": true}

// readImageDetail reads an image detail; auto and unknown values read as
// nil (unknown ones are an image loss).
func readImageDetail(v any, path string, l *losses) *Param {
	s, _ := v.(string)
	if !openAIImageDetails[s] {
		l.add(LossImage, path)
	}
	if s == "auto" || !openAIImageDetails[s] {
		return nil
	}
	return &Param{Name: "detail", Path: path, Value: s}
}

// readSchemaFormat reads {name, description?, schema?, strict?} of a
// json_schema format.
func readSchemaFormat(o jobject, path string, l *losses, f *Format) error {
	keepOther(o, path, l, "type", "name", "description", "schema", "strict")
	var err error
	if f.Name, err = jnonempty(o["name"], path+".name"); err != nil {
		return err
	}
	if v, ok := o["description"]; ok {
		if f.Description, err = jstr(v, path+".description"); err != nil {
			return err
		}
	}
	if v, ok := o["schema"]; ok {
		if f.Schema, err = jobj(v, path+".schema"); err != nil {
			return err
		}
	}
	if v, ok := o["strict"]; ok {
		b, err := jbool(v, path+".strict")
		if err != nil {
			return err
		}
		f.Strict = &b
	}
	return nil
}

// writeSchemaFormat returns the flat json_schema format of f.
func writeSchemaFormat(f *Format) jobject {
	o := jobject{"type": "json_schema", "name": f.Name}
	if f.Description != "" {
		o["description"] = f.Description
	}
	if f.Schema != nil {
		o["schema"] = f.Schema
	}
	if f.Strict != nil {
		o["strict"] = *f.Strict
	}
	return o
}

// readFunctionTool reads {name, description?, parameters?, strict?}; extra
// lists further members of o that belong to the caller.
func readFunctionTool(o jobject, path string, l *losses, extra ...string) (Tool, error) {
	keepOther(o, path, l, append(extra, "name", "description", "parameters", "strict")...)
	t := Tool{Path: path, Kind: ToolFunction}
	var err error
	if t.Name, err = jnonempty(o["name"], path+".name"); err != nil {
		return t, err
	}
	if err = readDescription(o, path, &t); err != nil {
		return t, err
	}
	if v, ok := o["parameters"]; ok {
		if t.Schema, err = jobj(v, path+".parameters"); err != nil {
			return t, err
		}
	}
	if v, ok := o["strict"]; ok {
		b, err := jbool(v, path+".strict")
		if err != nil {
			return t, err
		}
		// strict: false is the chat default; responses builders write it.
		t.Details = append(t.Details, Param{Name: "strict", Path: path + ".strict", Value: b})
	}
	return t, nil
}

func readDescription(o jobject, path string, t *Tool) error {
	v, ok := o["description"]
	if !ok {
		return nil
	}
	var err error
	t.Description, err = jstr(v, path+".description")
	return err
}

// readCustomTool reads {name, description?, format?}. The format is kept in
// the flat responses form ({type: grammar, syntax, definition}); a chat
// format nests the grammar ({type: grammar, grammar: {syntax, definition}}).
func readCustomTool(o jobject, path string, l *losses, nested bool, extra ...string) (Tool, error) {
	keepOther(o, path, l, append(extra, "name", "description", "format")...)
	t := Tool{Path: path, Kind: ToolCustom}
	var err error
	if t.Name, err = jnonempty(o["name"], path+".name"); err != nil {
		return t, err
	}
	if err = readDescription(o, path, &t); err != nil {
		return t, err
	}
	fv, ok := o["format"]
	if !ok {
		return t, nil
	}
	fp := path + ".format"
	f, err := jobj(fv, fp)
	if err != nil {
		return t, err
	}
	switch f["type"] {
	case "text":
		return t, nil // the default
	case "grammar":
	default:
		return t, cfail(fp+".type", "expected text or grammar")
	}
	g, gp := f, fp
	if nested {
		keepOther(f, fp, l, "type", "grammar")
		gp = fp + ".grammar"
		if g, err = jobj(f["grammar"], gp); err != nil {
			return t, err
		}
	}
	syntax, err := jnonempty(g["syntax"], gp+".syntax")
	if err != nil {
		return t, err
	}
	def, err := jstr(g["definition"], gp+".definition")
	if err != nil {
		return t, err
	}
	t.Details = append(t.Details, Param{Name: "format", Path: fp,
		Value: jobject{"type": "grammar", "syntax": syntax, "definition": def}})
	return t, nil
}

// readLocation reads the city, country, region and timezone of a web
// search user location.
func readLocation(o jobject, path string, l *losses, extra ...string) (map[string]any, error) {
	keepOther(o, path, l, append(extra, searchLocationFields...)...)
	loc := map[string]any{}
	for _, k := range searchLocationFields {
		if v, ok := o[k]; ok {
			s, err := jstr(v, path+"."+k)
			if err != nil {
				return nil, err
			}
			loc[k] = s
		}
	}
	return loc, nil
}

// locationFields copies a canon location into dst.
func locationFields(dst jobject, loc map[string]any) jobject {
	for k, v := range loc {
		dst[k] = v
	}
	return dst
}

// readToolChoice reads none/auto/required, a named function or custom
// tool, or allowed_tools. A chat choice nests the name and the allowed
// tools ({type: function, function: {name}}).
func readToolChoice(v any, path string, l *losses, nested bool) (*Choice, error) {
	if s, isStr := v.(string); isStr {
		switch s {
		case "none", "auto", "required":
			return &Choice{Path: path, Mode: s}, nil
		}
		return nil, cfail(path, "expected none, auto, required or a tool")
	}
	o, err := jobj(v, path)
	if err != nil {
		return nil, err
	}
	switch o["type"] {
	case ToolFunction, ToolCustom:
		name, err := choiceName(o, path, l, nested)
		if err != nil {
			return nil, err
		}
		return &Choice{Path: path, Mode: "tool", Name: name}, nil
	case "allowed_tools":
		return readAllowedTools(o, path, l, nested)
	}
	// A hosted tool choice ({type: web_search}, ...): no target forces it.
	l.add(LossTool, path)
	return nil, nil
}

// choiceName returns the tool name of a named choice.
func choiceName(o jobject, path string, l *losses, nested bool) (string, error) {
	typ := o["type"].(string)
	if !nested {
		keepOther(o, path, l, "type", "name")
		return jnonempty(o["name"], path+".name")
	}
	keepOther(o, path, l, "type", typ)
	inner, err := jobj(o[typ], path+"."+typ)
	if err != nil {
		return "", err
	}
	keepOther(inner, path+"."+typ, l, "name")
	return jnonempty(inner["name"], path+"."+typ+".name")
}

func readAllowedTools(o jobject, path string, l *losses, nested bool) (*Choice, error) {
	at := o
	if nested {
		keepOther(o, path, l, "type", "allowed_tools")
		var err error
		if at, err = jobj(o["allowed_tools"], path+".allowed_tools"); err != nil {
			return nil, err
		}
		path += ".allowed_tools"
	}
	keepOther(at, path, l, "type", "mode", "tools")
	ch := &Choice{Path: path, Mode: "allowed"}
	var err error
	if ch.AllowedMode, err = jnonempty(at["mode"], path+".mode"); err != nil {
		return nil, err
	}
	list, err := jlist(at["tools"], path+".tools")
	if err != nil {
		return nil, err
	}
	for i, t := range list {
		tp := jpos(path+".tools", i)
		to, err := jobj(t, tp)
		if err != nil {
			return nil, err
		}
		if to["type"] != ToolFunction && to["type"] != ToolCustom {
			l.add(LossTool, tp)
			continue
		}
		name, err := choiceName(to, tp, l, nested)
		if err != nil {
			return nil, err
		}
		ch.Allowed = append(ch.Allowed, name)
	}
	return ch, nil
}

// writeToolChoice writes ch for chat (nested) or responses.
func writeToolChoice(c *Request, ch *Choice, nested bool) any {
	named := func(name string) jobject {
		kind := c.toolKind(name)
		if nested {
			return jobject{"type": kind, kind: jobject{"name": name}}
		}
		return jobject{"type": kind, "name": name}
	}
	switch ch.Mode {
	case "tool":
		return named(ch.Name)
	case "allowed":
		tools := make([]any, len(ch.Allowed))
		for i, name := range ch.Allowed {
			tools[i] = named(name)
		}
		at := jobject{"mode": ch.AllowedMode, "tools": tools}
		if nested {
			return jobject{"type": "allowed_tools", "allowed_tools": at}
		}
		at["type"] = "allowed_tools"
		return at
	}
	return ch.Mode
}

// readReasoningEffort reads an OpenAI reasoning effort at path.
func readReasoningEffort(v any, path string) (*Reasoning, error) {
	effort, err := jnonempty(v, path)
	if err != nil {
		return nil, err
	}
	return &Reasoning{Path: path, Effort: effort}, nil
}

// takeOpenAIParams moves the params OpenAI chat and responses both carry
// under the same name into out. When an Anthropic messages request carries no
// cache key (c.Service.CacheKey is unset or empty), its non-empty
// metadata.user_id becomes prompt_cache_key.
func takeOpenAIParams(c *Request, out jobject, names ...string) {
	for _, name := range names {
		if p, ok := c.take(name); ok {
			out[name] = p.Value
		}
	}
	if c.Protocol == ProtocolAnthropic || (c.Protocol == "" && c.Platform == PlatformAnthropic) {
		if ck, _ := out[ParamCacheKey].(string); strings.TrimSpace(ck) == "" {
			delete(out, ParamCacheKey)
			if u, _ := out["user"].(string); strings.TrimSpace(u) != "" {
				out[ParamCacheKey] = strings.TrimSpace(u)
			}
		}
	}
	if k, ok := out[ParamCacheKey].(string); ok && len(k) > maxOpenAICacheKey {
		sum := sha256.Sum256([]byte(k))
		out[ParamCacheKey] = hex.EncodeToString(sum[:])
	}
}

// maxOpenAICacheKey is the longest prompt_cache_key OpenAI takes. A longer
// key (a session value of the gateway, SetSessionCacheKey, or Anthropic
// metadata.user_id) goes as its SHA-256 in hex, 64 characters: the same key
// for the same value.
const maxOpenAICacheKey = 64

// openAIShared are the params with the same name and meaning in OpenAI chat
// and responses.
var openAIShared = []string{"temperature", "top_p", "parallel_tool_calls", "service_tier", "user",
	"safety_identifier", "prompt_cache_key", "prompt_cache_retention", "prompt_cache_options", "moderation", "metadata"}

// openAIArgs returns the arguments of a function call as an OpenAI
// upstream takes them, a JSON text: empty arguments are {}, invalid ones
// {} with a tool loss (as for Anthropic and Gemini).
func openAIArgs(args, path string, l *losses) string {
	switch {
	case strings.TrimSpace(args) == "":
		return "{}"
	case !json.Valid([]byte(args)):
		l.add(LossTool, path+".arguments")
		return "{}"
	}
	return args
}

// obfuscationParam reads stream_options.include_obfuscation of an OpenAI
// request: false is kept for an OpenAI upstream (the true default needs
// nothing).
func (c *Request) obfuscationParam(o jobject) error {
	x, ok := o["include_obfuscation"]
	if !ok {
		return nil
	}
	b, err := jbool(x, "stream_options.include_obfuscation")
	if err == nil && !b {
		c.param("include_obfuscation", "stream_options.include_obfuscation", false)
	}
	return err
}

// openAIImageTypes are the image media types OpenAI accepts.
var openAIImageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true}

// openAIImage reports an image URL OpenAI can take: an http(s) URL (the
// upstream checks what it downloads) or a data URL of an accepted type.
func openAIImage(url string) bool {
	if mime, _, ok := parseDataURL(url); ok {
		return openAIImageTypes[strings.ToLower(mime)]
	}
	return true
}

// audioFile reports a file part holding audio (chat input_audio, Gemini
// inline audio).
func audioFile(p Part) bool {
	mt, _, ok := parseDataURL(p.Data)
	return p.Kind == PartFile && ok && strings.HasPrefix(mediaType(mt), "audio/")
}
