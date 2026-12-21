package wiredisguise

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

type rliteFunctionTool struct {
	Type         string          `json:"type"`
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	Strict       bool            `json:"strict"`
	DeferLoading *bool           `json:"defer_loading,omitempty"`
	Parameters   json.RawMessage `json:"parameters"`
}

type rliteCustomTool struct {
	Type         string          `json:"type"`
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	DeferLoading *bool           `json:"defer_loading,omitempty"`
	Format       json.RawMessage `json:"format"`
}

type rliteToolSearchSpec struct {
	Type        string          `json:"type"`
	Execution   string          `json:"execution"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type rliteNamespace struct {
	Type        string            `json:"type"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Tools       []json.RawMessage `json:"tools"`
}

var (
	emptyObjectParams = json.RawMessage(`{"type":"object","properties":{}}`)
	defaultTextFormat = json.RawMessage(`{"type":"text","syntax":"","definition":""}`)

	schemaDictionaryKeywords = map[string]bool{
		"properties":        true,
		"patternProperties": true,
		"$defs":             true,
		"definitions":       true,
		"dependentSchemas":  true,
	}
	schemaArrayKeywords = map[string]bool{
		"prefixItems": true,
		"anyOf":       true,
		"oneOf":       true,
		"allOf":       true,
	}
	schemaObjectKeywords = map[string]bool{
		"additionalProperties":  true,
		"unevaluatedProperties": true,
		"propertyNames":         true,
		"contains":              true,
		"not":                   true,
		"if":                    true,
		"then":                  true,
		"else":                  true,
		"contentSchema":         true,
	}
)

func schemaDeclaresObjectType(typ gjson.Result) bool {
	if typ.Type == gjson.String {
		return typ.Str == "object"
	}
	if !typ.IsArray() {
		return false
	}
	found := false
	typ.ForEach(func(_, elem gjson.Result) bool {
		if elem.Type == gjson.String && elem.Str == "object" {
			found = true
			return false
		}
		return true
	})
	return found
}

func schemaHasExplicitType(typ gjson.Result) bool {
	switch {
	case !typ.Exists() || typ.Type == gjson.Null:
		return false
	case typ.Type == gjson.String:
		return strings.TrimSpace(typ.Str) != ""
	case typ.IsArray():
		return len(typ.Array()) > 0
	default:
		return true
	}
}

func schemaHasCompositionOrRef(v gjson.Result) bool {
	return v.Get("$ref").Exists() || v.Get("anyOf").Exists() || v.Get("oneOf").Exists() || v.Get("allOf").Exists()
}

// sanitizeSchemaNode strips "$schema", normalizes implicit object schemas
// (those declaring "properties", "required", or "additionalProperties" without
// an explicit "type" field, matching codex-rs/tools/src/json_schema.rs:223-269),
// ensures object schemas declare "properties": {}, and never touches data literals
// ("default", "const", "enum", "examples").
func sanitizeSchemaNode(d *jsonedit.Doc, v gjson.Result) {
	if !v.IsObject() {
		return
	}
	obj := d.Object(v)
	if v.Get("$schema").Exists() {
		obj.Delete("$schema")
	}

	typ := v.Get("type")
	isObject := schemaDeclaresObjectType(typ)
	if !isObject && !schemaHasExplicitType(typ) && !schemaHasCompositionOrRef(v) {
		if v.Get("properties").Exists() || v.Get("required").Exists() || v.Get("additionalProperties").Exists() {
			obj.Set("type", []byte(`"object"`))
			isObject = true
		}
	}
	if isObject && !v.Get("properties").Exists() {
		obj.Set("properties", []byte("{}"))
	}

	v.ForEach(func(k, child gjson.Result) bool {
		key := k.Str
		switch {
		case schemaDictionaryKeywords[key]:
			if child.IsObject() {
				child.ForEach(func(_, subSchema gjson.Result) bool {
					sanitizeSchemaNode(d, subSchema)
					return true
				})
			}
		case key == "items":
			if child.IsObject() {
				sanitizeSchemaNode(d, child)
			} else if child.IsArray() {
				jsonedit.EachElement(child, func(elem gjson.Result) {
					sanitizeSchemaNode(d, elem)
				})
			}
		case schemaArrayKeywords[key]:
			if child.IsArray() {
				jsonedit.EachElement(child, func(elem gjson.Result) {
					sanitizeSchemaNode(d, elem)
				})
			}
		case schemaObjectKeywords[key]:
			if child.IsObject() {
				sanitizeSchemaNode(d, child)
			}
		}
		return true
	})
}

func sanitizeJSONSchemaBytes(raw []byte) json.RawMessage {
	edited, err := jsonedit.Edit(raw, func(d *jsonedit.Doc) {
		sanitizeSchemaNode(d, d.Root())
	})
	if err != nil {
		return compactOrRawJSON(raw)
	}
	return compactOrRawJSON(edited)
}

func sanitizeToolParameters(p gjson.Result) json.RawMessage {
	if !p.IsObject() {
		return emptyObjectParams
	}
	return sanitizeJSONSchemaBytes([]byte(p.Raw))
}

func normalizeCustomToolFormat(f gjson.Result) json.RawMessage {
	if !f.IsObject() {
		return defaultTextFormat
	}
	raw := []byte(f.Raw)
	missingSyntax := !f.Get("syntax").Exists()
	missingDef := !f.Get("definition").Exists()
	if !missingSyntax && !missingDef {
		return compactOrRawJSON(raw)
	}
	edited, err := jsonedit.Edit(raw, func(d *jsonedit.Doc) {
		if missingSyntax {
			d.Set("syntax", []byte(`""`))
		}
		if missingDef {
			d.Set("definition", []byte(`""`))
		}
	})
	if err != nil {
		return compactOrRawJSON(raw)
	}
	return compactOrRawJSON(edited)
}

func normalizeToolSearchSpec(t gjson.Result) (json.RawMessage, bool) {
	if !isValidToolSearchSpec(t) {
		return nil, false
	}
	return marshalJSONNoEscape(rliteToolSearchSpec{
		Type:        "tool_search",
		Execution:   strings.TrimSpace(t.Get("execution").Str),
		Description: t.Get("description").Str,
		Parameters:  sanitizeToolParameters(t.Get("parameters")),
	}), true
}

func compactOrRawJSON(raw []byte) []byte {
	var buf bytes.Buffer
	if len(raw) > 0 && json.Compact(&buf, raw) == nil {
		return buf.Bytes()
	}
	return raw
}
