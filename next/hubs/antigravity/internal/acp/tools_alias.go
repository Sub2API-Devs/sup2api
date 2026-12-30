package acp

import (
	"slices"
	"strings"
)

const toolAliasPrefix = "ext_tool_"

// toolAliases renames client tools that share a name with a built-in agy tool, which the model would call natively
// instead of through the <tool_calls> bridge.
type toolAliases struct {
	toWire map[string]string
	toOrig map[string]string
}

func newToolAliases(tools []ToolDecl) toolAliases {
	a := toolAliases{toWire: make(map[string]string), toOrig: make(map[string]string)}
	taken := make(map[string]bool, len(tools))
	for _, t := range tools {
		taken[t.Name] = true
	}
	for _, t := range tools {
		if !slices.Contains(disabledNativeTools, strings.ToLower(t.Name)) || a.toWire[t.Name] != "" {
			continue
		}
		wire := toolAliasPrefix + t.Name
		for taken[wire] {
			wire += "_x"
		}
		taken[wire] = true
		a.toWire[t.Name], a.toOrig[wire] = wire, t.Name
	}
	return a
}

func (a toolAliases) wire(name string) string {
	if wire := a.toWire[name]; wire != "" {
		return wire
	}
	return name
}

func (a toolAliases) rename(tools []ToolDecl) []ToolDecl {
	out := slices.Clone(tools)
	for i := range out {
		out[i].Name = a.wire(out[i].Name)
	}
	return out
}

// restore gives parsed calls the names the client declared.
func (a toolAliases) restore(calls []ToolCall) []ToolCall {
	for i, c := range calls {
		if orig := a.toOrig[c.Name]; orig != "" {
			calls[i].Name = orig
		}
	}
	return calls
}
