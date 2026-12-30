package gateway

import (
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// hookFields builds the granted field values: raw JSON for body paths and
// plain text for prompt_text.
func (c *call) hookFields(hb core.HookBinding) map[string]string {
	fields := make(map[string]string, len(hb.GrantedFields))
	for _, f := range hb.GrantedFields {
		if f == fieldPromptText {
			limit := hb.Hook.MaxPromptBytes
			if limit <= 0 {
				limit = defaultMaxPromptBytes
			}
			fields[f] = c.promptText(limit)
			continue
		}
		if raw, ok := c.hookField(f); ok {
			fields[f] = raw
		}
	}
	return fields
}

// hookFieldValue is one body field as hooks are given it.
type hookFieldValue struct {
	raw    string
	exists bool
}

// hookField reads (once per body version) the raw JSON at path. A field may
// be most of a large body and is asked for by every hook of the request and
// of each attempt; they all share one copy,
// dropped before the answer is relayed (deliver, wsSession.begin).
func (c *call) hookField(path string) (string, bool) {
	if v, ok := c.hookFieldCache[path]; ok {
		return v.raw, v.exists
	}
	r := gjson.GetBytes(c.jsonBody(), path)
	if c.hookFieldCache == nil {
		c.hookFieldCache = map[string]hookFieldValue{}
	}
	c.hookFieldCache[path] = hookFieldValue{raw: r.Raw, exists: r.Exists()}
	return r.Raw, r.Exists()
}

// promptText extracts (once per body version and limit) the prompt text.
func (c *call) promptText(limit int) string {
	if c.promptCache == nil {
		c.promptCache = map[int]string{}
	}
	if s, ok := c.promptCache[limit]; ok {
		return s
	}
	s := extractPromptText(c.jsonBody(), c.ep.Request.PromptTextPaths, limit)
	c.promptCache[limit] = s
	return s
}
