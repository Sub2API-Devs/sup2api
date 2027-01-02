package canon

import (
	"encoding/json"
	"strings"
)

// respOpts is what a reply's event reader or writer needs to know of the
// request: the writer of the client's protocol what the client asked of
// the reply (Request.Reply), the reader of the upstream's what the build
// has to undo (Built).
type respOpts struct {
	// model is the client model, echoed when the upstream reply lacks one.
	model string
	// includeUsage: a chat client asked for stream_options.include_usage.
	includeUsage bool
	// legacyFunctions: a chat client used functions/function_call, so the
	// reply carries message.function_call instead of tool_calls.
	legacyFunctions bool
	// customTools names the client's custom (free-form) tools that went
	// upstream wrapped as functions taking {"input": string}; their calls
	// are unwrapped before the writer sees them.
	customTools map[string]bool
	// signature carries the reply's signatures through the client
	// (WriteOpen.Signature).
	signature SignatureCodec
	// encoding is how an embeddings client wants its vectors written
	// (EmbedSpec.EncodingFormat).
	encoding string
	// inputs is how many inputs an embeddings client sent: the reply has a
	// vector for each (0: not known, not checked).
	inputs int
	// inputEstimate is WriteOpen.InputEstimate.
	inputEstimate func() int64
	// endpoint is WriteOpen.EndpointID.
	endpoint string
}

// customInput returns the input of a custom tool call that went upstream
// as a function taking {"input": string}; other arguments stay as they are.
func customInput(args string) string {
	var v struct {
		Input *string `json:"input"`
	}
	if json.Unmarshal([]byte(args), &v) != nil || v.Input == nil {
		return args
	}
	return *v.Input
}

// isWrappedCustom reports whether b is a call of one of the custom tools.
func isWrappedCustom(b *Block, tools map[string]bool) bool {
	return b.Kind == BlockToolCall && b.ToolKind == ToolFunction && tools[b.ToolName]
}

// customStream turns the wrapped calls of the client's custom tools back
// into custom calls: the arguments of a wrapped call are held until its
// block stops.
type customStream struct {
	tools map[string]bool
	buf   map[int]*strings.Builder
}

func newCustomStream(tools map[string]bool) customStream {
	return customStream{tools: tools, buf: map[int]*strings.Builder{}}
}

func (c *customStream) apply(ds []Delta) []Delta {
	if len(c.tools) == 0 {
		return ds
	}
	out := make([]Delta, 0, len(ds))
	for _, d := range ds {
		sb, held := c.buf[d.Index]
		switch {
		case d.Op == DeltaBlockStart && isWrappedCustom(d.Block, c.tools):
			b := *d.Block
			b.ToolKind = ToolCustom
			d.Block = &b
			c.buf[d.Index] = &strings.Builder{}
		case d.Op == DeltaArgs && held:
			sb.WriteString(d.Text)
			continue
		case d.Op == DeltaBlockStop && held:
			delete(c.buf, d.Index)
			if in := customInput(sb.String()); in != "" {
				out = append(out, Delta{Op: DeltaArgs, Index: d.Index, Text: in})
			}
		}
		out = append(out, d)
	}
	return out
}

// legacyCall is a call of a chat request that used functions without
// tools: its function message names the function, not the call.
type legacyCall struct{ name, id string }
