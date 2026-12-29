package wiredisguise

import (
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

var (
	outputSchemaDictKeywords = map[string]bool{
		"properties":        true,
		"patternProperties": true,
		"$defs":             true,
		"definitions":       true,
		"dependentSchemas":  true,
	}
	outputSchemaArrayKeywords = map[string]bool{
		"prefixItems": true,
		"anyOf":       true,
		"oneOf":       true,
		"allOf":       true,
	}
	outputSchemaObjectKeywords = map[string]bool{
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

// sanitizeOutputSchemaBytes preserves full JSON Schema keywords on text.format.schema
// (matching codex-rs TextFormat.schema: serde_json::Value rather than the 15-key tool
// JsonSchema subset), while stripping "$schema" meta-URIs and normalizing bare object
// schemas for downstream SDK compatibility.
func sanitizeOutputSchemaBytes(raw []byte) []byte {
	edited, err := jsonedit.Edit(raw, func(d *jsonedit.Doc) {
		sanitizeOutputSchemaNode(d, d.Root())
	})
	if err != nil {
		return compactOrRawJSON(raw)
	}
	return compactOrRawJSON(edited)
}

func sanitizeOutputSchemaNode(d *jsonedit.Doc, v gjson.Result) {
	if !v.IsObject() {
		return
	}
	obj := d.Object(v)
	if v.Get("$schema").Exists() {
		obj.Delete("$schema")
	}
	typ := v.Get("type")
	isObject := schemaDeclaresType(typ, "object")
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
		sanitizeOutputSchemaChild(d, k.Str, child)
		return true
	})
}

func sanitizeOutputSchemaChild(d *jsonedit.Doc, key string, child gjson.Result) {
	switch {
	case outputSchemaDictKeywords[key]:
		sanitizeOutputSchemaDict(d, child)
	case key == "items":
		if child.IsObject() {
			sanitizeOutputSchemaNode(d, child)
		} else if child.IsArray() {
			sanitizeOutputSchemaArray(d, child)
		}
	case outputSchemaArrayKeywords[key]:
		sanitizeOutputSchemaArray(d, child)
	case outputSchemaObjectKeywords[key]:
		if child.IsObject() {
			sanitizeOutputSchemaNode(d, child)
		}
	}
}

func sanitizeOutputSchemaDict(d *jsonedit.Doc, child gjson.Result) {
	if !child.IsObject() {
		return
	}
	child.ForEach(func(_, subSchema gjson.Result) bool {
		sanitizeOutputSchemaNode(d, subSchema)
		return true
	})
}

func sanitizeOutputSchemaArray(d *jsonedit.Doc, child gjson.Result) {
	if !child.IsArray() {
		return
	}
	jsonedit.EachElement(child, func(elem gjson.Result) {
		sanitizeOutputSchemaNode(d, elem)
	})
}
