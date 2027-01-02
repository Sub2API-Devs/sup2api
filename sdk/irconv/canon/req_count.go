package canon

import (
	"strings"

	"github.com/tidwall/gjson"
)

// The requests of the token counting protocols (TaskCount, CONVERT-MATRIX
// §8): a count request is the generation request of its family asking only
// how many input tokens it would take, so its sides parse and build with the
// generation protocol's and keep of the body what the count endpoint takes.

// anthropicCountMembers are the members of a generation request
// /v1/messages/count_tokens takes; the rest (max_tokens, stream, sampling)
// does not change the count and the endpoint refuses it.
var anthropicCountMembers = []string{"model", "messages", "system", "tools", "tool_choice", "thinking"}

// buildAnthropicCount builds an Anthropic count_tokens request: the
// messages request of the conversation, without the members the count
// endpoint does not take.
func buildAnthropicCount(c *Request, opt buildOpts, l *losses) (any, error) {
	countOnly(c)
	out, err := buildAnthropicRequest(c, opt, l)
	if err != nil {
		return nil, err
	}
	return keepMembers(out.(jobject), anthropicCountMembers), nil
}

// countOnly takes out of a request (the build's copy) what does not change
// how many input tokens it takes: the output limit, streaming, sampling,
// the service options, the output format and the platform members of its
// own. They are not losses: a count asks nothing of them.
func countOnly(c *Request) {
	c.Stream, c.MaxTokens, c.MaxPath = false, 0, ""
	c.Sampling, c.Service = Sampling{}, Service{}
	c.Ext, c.Format, c.ReasoningSummary = nil, nil, nil
}

// keepMembers is o with only the members named in keep.
func keepMembers(o jobject, keep []string) jobject {
	out := jobject{}
	for _, k := range keep {
		if v, ok := o[k]; ok {
			out[k] = v
		}
	}
	return out
}

// geminiCountWrappers are the members a countTokens request wraps its
// generateContentRequest in (camelCase or snake_case).
var geminiCountWrappers = []string{"generateContentRequest", "generate_content_request"}

// GeminiCountedRequest is the generation request a Gemini countTokens body
// counts: the generateContentRequest it wraps, else the body itself (its
// top-level contents).
func GeminiCountedRequest(body []byte) []byte {
	for _, k := range geminiCountWrappers {
		if inner := gjson.GetBytes(body, k); inner.IsObject() {
			return []byte(inner.Raw)
		}
	}
	return body
}

// parseGeminiCount parses a Gemini countTokens request as the generation
// request it counts.
func parseGeminiCount(req ParseInput, l *losses) (*Request, error) {
	req.Body = GeminiCountedRequest(req.Body)
	return parseGeminiRequest(req, l)
}

// geminiModelPrefix is the resource prefix of a Gemini model name.
const geminiModelPrefix = "models/"

// buildGeminiCount builds a Gemini countTokens request. It always wraps the
// generation request in generateContentRequest, which takes the system
// instruction, tools and generation config the top-level form cannot, and
// whose model is required: the upstream model (CONVERT-MATRIX §9: the
// Vertex plugin unwraps it for Vertex's countTokens).
func buildGeminiCount(c *Request, opt buildOpts, l *losses) (any, error) {
	countOnly(c)
	out, err := buildGeminiRequest(c, opt, l)
	if err != nil {
		return nil, err
	}
	inner := out.(jobject)
	model := opt.UpstreamModel
	if model == "" {
		model = c.Model
	}
	if model != "" {
		inner["model"] = geminiModelPrefix + strings.TrimPrefix(model, geminiModelPrefix)
	}
	return jobject{"generateContentRequest": inner}, nil
}
