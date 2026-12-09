package canon

import "strings"

// What the structured outputs of OpenAI and Anthropic take of a JSON
// schema, and the output formats the builders of both write from it.

// schemaRootObject reports whether a schema describes an object at the
// root (or does not say): OpenAI and Anthropic structured outputs take
// nothing else (Gemini takes any schema).
func schemaRootObject(schema any) bool {
	s, ok := schema.(jobject)
	if !ok {
		return false
	}
	t, ok := s["type"]
	return !ok || t == "object"
}

// schemaChildren are the members of a schema holding schemas: one schema,
// a list of them, or a map of them.
var (
	schemaOne  = []string{"items", "not", "additionalItems", "contains", "if", "then", "else"}
	schemaList = []string{"anyOf", "oneOf", "allOf", "prefixItems"}
	schemaMap  = []string{"properties", "$defs", "definitions", "patternProperties"}
)

// eachSubschema calls f with every schema directly under s.
func eachSubschema(s jobject, f func(jobject)) {
	for _, k := range schemaOne {
		if o, ok := s[k].(jobject); ok {
			f(o)
		}
	}
	for _, k := range schemaList {
		list, _ := s[k].([]any)
		for _, v := range list {
			if o, ok := v.(jobject); ok {
				f(o)
			}
		}
	}
	for _, k := range schemaMap {
		m, _ := s[k].(jobject)
		for _, v := range m {
			if o, ok := v.(jobject); ok {
				f(o)
			}
		}
	}
	if o, ok := s["additionalProperties"].(jobject); ok {
		f(o)
	}
}

// isObjectSchema reports whether a schema describes an object.
func isObjectSchema(s jobject) bool {
	if s["type"] == "object" {
		return true
	}
	_, ok := s["properties"]
	return ok && s["type"] == nil
}

// fitsOpenAIStrict reports whether OpenAI's strict mode takes a schema:
// every object closed (additionalProperties false) and all its properties
// required.
func fitsOpenAIStrict(schema any) bool {
	s, ok := schema.(jobject)
	if !ok {
		return false
	}
	fits := true
	var walk func(jobject)
	walk = func(s jobject) {
		if !fits {
			return
		}
		if isObjectSchema(s) {
			if s["additionalProperties"] != false {
				fits = false
				return
			}
			props, _ := s["properties"].(jobject)
			req := map[string]bool{}
			list, _ := s["required"].([]any)
			for _, r := range list {
				if name, ok := r.(string); ok {
					req[name] = true
				}
			}
			for name := range props {
				if !req[name] {
					fits = false
					return
				}
			}
		}
		eachSubschema(s, walk)
	}
	walk(s)
	return fits
}

// closedSchema returns a copy of s with every object closed, as Anthropic
// structured outputs want them; opened reports an object that allowed
// additional properties.
func closedSchema(schema any) (out any, opened bool) {
	s, ok := schema.(jobject)
	if !ok {
		return schema, false
	}
	var walk func(jobject) jobject
	walk = func(s jobject) jobject {
		c := make(jobject, len(s)+1)
		for k, v := range s {
			c[k] = v
		}
		for _, k := range schemaOne {
			if o, ok := s[k].(jobject); ok {
				c[k] = walk(o)
			}
		}
		for _, k := range schemaList {
			if list, ok := s[k].([]any); ok {
				nl := make([]any, len(list))
				for i, v := range list {
					if o, ok := v.(jobject); ok {
						v = walk(o)
					}
					nl[i] = v
				}
				c[k] = nl
			}
		}
		for _, k := range schemaMap {
			if m, ok := s[k].(jobject); ok {
				nm := make(jobject, len(m))
				for name, v := range m {
					if o, ok := v.(jobject); ok {
						v = walk(o)
					}
					nm[name] = v
				}
				c[k] = nm
			}
		}
		if isObjectSchema(s) {
			if ap, ok := s["additionalProperties"]; ok && ap != false {
				opened = true
			}
			c["additionalProperties"] = false
		}
		return c
	}
	return walk(s), opened
}

// openAIFormat returns the output format of an OpenAI request (the flat
// responses form), nil when it has none: a schema with no object at the
// root is lost, and strict mode is asked for only when the schema fits it
// (Anthropic's schemas, always strict there, need not).
func openAIFormat(c *Request, l *losses) jobject {
	f := c.Format
	if f == nil {
		return nil
	}
	if f.Type != FormatJSONSchema {
		return jobject{"type": f.Type}
	}
	if f.Schema != nil && !schemaRootObject(f.Schema) {
		l.add(LossOther, f.Path)
		return nil
	}
	o := writeSchemaFormat(f)
	if f.Strict != nil && *f.Strict && c.Platform != PlatformOpenAI && (f.Schema == nil || !fitsOpenAIStrict(f.Schema)) {
		l.add(LossOther, f.Path+".strict")
		o["strict"] = false
	}
	return o
}

// jsonWordNote is the system message an OpenAI request with json_object
// output gets when nothing in it says "json": OpenAI refuses the request
// otherwise.
const jsonWordNote = "Respond in JSON."

// needsJSONWord reports a json_object request in which no text says json.
func needsJSONWord(c *Request) bool {
	if f := c.Format; f == nil || f.Type != FormatJSONObject {
		return false
	}
	has := func(parts []Part) bool {
		for _, p := range parts {
			if p.Kind == PartText && strings.Contains(strings.ToLower(p.Text), "json") {
				return true
			}
		}
		return false
	}
	if has(c.System) {
		return false
	}
	for _, m := range c.Msgs {
		if has(m.Parts) {
			return false
		}
	}
	return true
}
