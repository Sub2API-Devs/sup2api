package wiredisguise

import (
	"net/url"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

type schemaDefPtr struct {
	table string
	name  string
}

var schemaDefTableKeys = [2]string{"$defs", "definitions"}

// pruneUnreachableSchemaDefinitions removes top-level $defs and definitions entries
// not transitively reachable via local $ref pointers, matching codex-rs
// tools/src/json_schema.rs:prune_unreachable_definitions.
func pruneUnreachableSchemaDefinitions(raw []byte) []byte {
	root := parseBytesReadOnly(raw)
	if !root.IsObject() || (!root.Get("$defs").Exists() && !root.Get("definitions").Exists()) {
		return raw
	}
	reachable := collectReachableSchemaDefinitions(root)
	edited, err := jsonedit.Edit(raw, func(d *jsonedit.Doc) {
		for _, table := range schemaDefTableKeys {
			pruneRootDefinitionTable(d, table, reachable)
		}
	})
	if err != nil {
		return raw
	}
	return edited
}

func pruneRootDefinitionTable(d *jsonedit.Doc, table string, reachable map[schemaDefPtr]bool) {
	tbl := d.Root().Get(gjson.Escape(table))
	if !tbl.IsObject() {
		return
	}
	var toDelete []string
	kept := 0
	tbl.ForEach(func(k, _ gjson.Result) bool {
		if reachable[schemaDefPtr{table: table, name: k.Str}] {
			kept++
		} else {
			toDelete = append(toDelete, k.Str)
		}
		return true
	})
	if kept == 0 {
		d.Delete(table)
		return
	}
	tblObj := d.Object(tbl)
	for _, k := range toDelete {
		tblObj.Delete(k)
	}
}

func collectReachableSchemaDefinitions(root gjson.Result) map[schemaDefPtr]bool {
	reachable := make(map[schemaDefPtr]bool)
	var pending []schemaDefPtr
	collectRefsOutsideDefs(root, &pending)
	for len(pending) > 0 {
		last := len(pending) - 1
		ptr := pending[last]
		pending = pending[:last]
		if reachable[ptr] {
			continue
		}
		reachable[ptr] = true
		if defNode, ok := lookupRootSchemaDefinition(root, ptr); ok {
			collectAllSchemaRefs(defNode, &pending)
		}
	}
	return reachable
}

func lookupRootSchemaDefinition(root gjson.Result, ptr schemaDefPtr) (gjson.Result, bool) {
	tbl := root.Get(ptr.table)
	if !tbl.IsObject() {
		return gjson.Result{}, false
	}
	var found gjson.Result
	ok := false
	tbl.ForEach(func(k, v gjson.Result) bool {
		if k.Str == ptr.name {
			found, ok = v, true
			return false
		}
		return true
	})
	return found, ok
}

func collectRefsOutsideDefs(v gjson.Result, refs *[]schemaDefPtr) {
	if v.IsArray() {
		v.ForEach(func(_, elem gjson.Result) bool {
			collectRefsOutsideDefs(elem, refs)
			return true
		})
		return
	}
	if !v.IsObject() {
		return
	}
	collectRefFromSchemaObject(v, refs)
	if props := v.Get("properties"); props.IsObject() {
		props.ForEach(func(_, prop gjson.Result) bool {
			collectRefsOutsideDefs(prop, refs)
			return true
		})
	}
	for _, key := range []string{"items", "anyOf", "oneOf", "allOf"} {
		if child := v.Get(key); child.Exists() {
			collectRefsOutsideDefs(child, refs)
		}
	}
	if addProps := v.Get("additionalProperties"); addProps.IsObject() {
		collectRefsOutsideDefs(addProps, refs)
	}
}

func collectAllSchemaRefs(v gjson.Result, refs *[]schemaDefPtr) {
	if v.IsArray() {
		v.ForEach(func(_, elem gjson.Result) bool {
			collectAllSchemaRefs(elem, refs)
			return true
		})
		return
	}
	if !v.IsObject() {
		return
	}
	collectRefFromSchemaObject(v, refs)
	v.ForEach(func(_, child gjson.Result) bool {
		collectAllSchemaRefs(child, refs)
		return true
	})
}

func collectRefFromSchemaObject(v gjson.Result, refs *[]schemaDefPtr) {
	refVal := v.Get("$ref")
	if refVal.Type == gjson.String {
		if ptr, ok := parseLocalDefinitionRef(refVal.Str); ok {
			*refs = append(*refs, ptr)
		}
	}
}

func parseLocalDefinitionRef(schemaRef string) (schemaDefPtr, bool) {
	frag, ok := strings.CutPrefix(schemaRef, "#")
	if !ok {
		return schemaDefPtr{}, false
	}
	decoded, err := url.PathUnescape(frag)
	if err != nil || !strings.HasPrefix(decoded, "/") {
		return schemaDefPtr{}, false
	}
	rest := decoded[1:]
	slashIdx := strings.IndexByte(rest, '/')
	if slashIdx < 0 {
		return schemaDefPtr{}, false
	}
	table := decodeJSONPointerToken(rest[:slashIdx])
	if table != "$defs" && table != "definitions" {
		return schemaDefPtr{}, false
	}
	namePart := rest[slashIdx+1:]
	if nextSlash := strings.IndexByte(namePart, '/'); nextSlash >= 0 {
		namePart = namePart[:nextSlash]
	}
	return schemaDefPtr{table: table, name: decodeJSONPointerToken(namePart)}, true
}

func decodeJSONPointerToken(tok string) string {
	if !strings.ContainsRune(tok, '~') {
		return tok
	}
	s := strings.ReplaceAll(tok, "~1", "/")
	return strings.ReplaceAll(s, "~0", "~")
}
