package canon

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
)

// Tool names: each protocol takes its own. A name the target does not
// take is renamed for the upstream, the same way in the definitions, the
// calls of the history and the tool choice, and the reply's calls get the
// client's name back (Built.toolNames). The new name depends on the name
// alone, so a conversation converts to the same bytes on every turn.

// toolNameRule is what a protocol takes as a tool name.
type toolNameRule struct {
	max int
	// char reports a character the protocol takes at position i.
	char func(c byte, i int) bool
}

func openAINameChar(c byte, _ int) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

// Tool name rules of the built-in protocols: OpenAI ^[A-Za-z0-9_-]{1,64}$,
// Anthropic the same up to 128, Gemini a letter or an underscore first,
// then letters, digits, _ . : - up to 64.
var (
	openAIToolNames    = toolNameRule{max: 64, char: openAINameChar}
	anthropicToolNames = toolNameRule{max: 128, char: openAINameChar}
	geminiToolNames    = toolNameRule{max: 64, char: func(c byte, i int) bool {
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
		if i == 0 {
			return letter
		}
		return letter || c >= '0' && c <= '9' || c == '.' || c == ':' || c == '-'
	}}
)

func (r toolNameRule) takes(name string) bool {
	if name == "" || len(name) > r.max {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !r.char(name[i], i) {
			return false
		}
	}
	return true
}

// fit returns a name the rule takes for one it does not: each character
// it does not take becomes _, and a name too long, or one whose characters
// changed, ends with a hash of the original (two names must not meet).
func (r toolNameRule) fit(name string) string {
	b := []byte(name)
	changed := false
	for i := range b {
		if !r.char(b[i], i) {
			b[i] = '_'
			changed = true
		}
	}
	if !changed && len(b) <= r.max && len(b) > 0 {
		return string(b)
	}
	sum := sha256.Sum256([]byte(name))
	suffix := "_" + hex.EncodeToString(sum[:4])
	if len(b) > r.max-len(suffix) {
		b = b[:r.max-len(suffix)]
	}
	out := string(b) + suffix
	if !r.char(out[0], 0) {
		out = "_" + out[1:]
	}
	return out
}

// renameTools renames the tools of c the rule does not take and returns
// the client's names by upstream name (nil when nothing was renamed). A
// protocol without a rule (one without tools) renames nothing.
func renameTools(c *Request, r toolNameRule) map[string]string {
	if r.char == nil {
		return nil
	}
	var names []string
	for _, t := range c.Tools {
		if t.Kind != "web_search" {
			names = append(names, t.Name)
		}
	}
	for _, m := range c.Msgs {
		for _, p := range m.Parts {
			if p.Kind == PartToolCall {
				names = append(names, p.Call.Name)
			}
		}
	}
	if ch := c.Choice; ch != nil {
		names = append(names, ch.Name)
		names = append(names, ch.Allowed...)
	}
	to := map[string]string{}
	for _, n := range names {
		if n != "" && !r.takes(n) {
			to[n] = r.fit(n)
		}
	}
	if len(to) == 0 {
		return nil
	}
	rename := func(n string) string {
		if m, ok := to[n]; ok {
			return m
		}
		return n
	}
	c.Tools = slices.Clone(c.Tools)
	for i := range c.Tools {
		if c.Tools[i].Kind != "web_search" {
			c.Tools[i].Name = rename(c.Tools[i].Name)
		}
	}
	for i := range c.Msgs {
		m := &c.Msgs[i]
		if !slices.ContainsFunc(m.Parts, func(p Part) bool { return p.Kind == PartToolCall }) {
			continue
		}
		m.Parts = slices.Clone(m.Parts)
		for j := range m.Parts {
			if p := &m.Parts[j]; p.Kind == PartToolCall {
				call := *p.Call
				call.Name = rename(call.Name)
				p.Call = &call
			}
		}
	}
	if ch := c.Choice; ch != nil {
		nc := *ch
		nc.Name = rename(nc.Name)
		nc.Allowed = make([]string, len(ch.Allowed))
		for i, n := range ch.Allowed {
			nc.Allowed[i] = rename(n)
		}
		if ch.Allowed == nil {
			nc.Allowed = nil
		}
		c.Choice = &nc
	}
	back := make(map[string]string, len(to))
	for client, up := range to {
		back[up] = client
	}
	return back
}

// clientToolNames gives the calls of a reply the client's tool names.
func clientToolNames(ds []Delta, back map[string]string) {
	if len(back) == 0 {
		return
	}
	for i := range ds {
		d := &ds[i]
		if d.Op != DeltaBlockStart || d.Block == nil || d.Block.Kind != BlockToolCall {
			continue
		}
		if name, ok := back[d.Block.ToolName]; ok {
			b := *d.Block
			b.ToolName = name
			d.Block = &b
		}
	}
}
